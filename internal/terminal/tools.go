package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/policy"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

const maxOutput = 64 * 1024

type process struct {
	mu                          sync.Mutex
	id, command, status, output string
	owner                       string
	truncated                   bool
	pid, exitCode               int
	started, ended              time.Time
	cancel                      context.CancelFunc
}

var processes = struct {
	sync.RWMutex
	m map[string]*process
}{m: map[string]*process{}}

// RegisterTools adds host diagnostics. Read-only commands are exact argv allowlist entries.
type PolicyResolver func() *policy.Service

// RegisterTools adds host diagnostics. Read-only commands are exact argv allowlist entries.
func RegisterTools(reg *tools.Registry, workDir, mode string, policyFn ...PolicyResolver) error {
	var getPolicy PolicyResolver
	if len(policyFn) > 0 {
		getPolicy = policyFn[0]
	}
	if mode == "" {
		mode = "read-only"
	}
	if mode != "disabled" && mode != "read-only" && mode != "full-access" {
		return fmt.Errorf("invalid terminal access mode %q", mode)
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return err
	}
	if err := reg.Register(tools.Tool{
		Name: "terminal_exec", Description: "Run a host diagnostic or read-only inspection command without project_id. Read-only allowlist: ls [-l|-a|-h|-la|-lh|-lah] [<path>]; find <path> [-maxdepth N] [-name ...]; stat <path>; file <path>; df [-h|-k|-hT] [<path>]; uptime; uname -a; docker ps [-a|-q]; macOS: diskutil list, vm_stat, top -l 1 -n 10, ps -axo pid,comm,%cpu,%mem, du -sh|-h -d 1 <path>; Linux: lsblk [-f], findmnt [-rn], free -h|-m, ps -eo pid,comm,%cpu,%mem, du -sh|-h --max-depth=1 <path>, systemctl status <unit> --no-pager. If args is non-empty, command must be the bare executable name and args contains argv exactly once. Or pass the full command line in command and omit args. Never duplicate arguments; no shell composition. Prefer typed file tools for ordinary file work.", AccessLevel: domain.AccessRead, Timeout: 5 * time.Minute,
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string", "description": "Bare executable name when args is supplied; alternatively one full command line with args omitted."}, "args": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Arguments exactly once; do not repeat them in command."}, "timeout_seconds": map[string]any{"type": "integer"}}, "required": []string{"command"}, "additionalProperties": false},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			cmdName, _ := args["command"].(string)
			cmdName = strings.TrimSpace(cmdName)
			argv := stringArgs(args["args"])
			if len(argv) == 0 && strings.Contains(cmdName, " ") {
				parts := strings.Fields(cmdName)
				if len(parts) > 1 {
					cmdName = parts[0]
					argv = parts[1:]
				}
			}
			if mode == "disabled" {
				return nil, errors.New("terminal execution is disabled")
			}
			if err := security.InspectExecCommand(cmdName, argv); err != nil {
				return nil, err
			}
			var pol *policy.Service
			if getPolicy != nil {
				pol = getPolicy()
			}
			impact, _ := policy.ClassifyShellCommand(cmdName, argv)
			// Policy-driven path checks (best-effort extraction). For commands with explicit path args,
			// evaluate each path against trusted/denied roots and one-shot grants.
			if pol != nil {
				paths := policy.ExtractShellPaths(cmdName, argv, workDir)
				resolvedPaths := make([]string, 0, len(paths))
				for _, p := range paths {
					rp := p
					if !filepath.IsAbs(rp) && !strings.HasPrefix(rp, "~") {
						rp = filepath.Join(workDir, rp)
					}
					resolvedPaths = append(resolvedPaths, rp)
					dec := pol.EvaluatePath(ctx, policy.Request{
						Impact:         impact,
						Operation:      filepath.Base(cmdName),
						Path:           rp,
						PathKind:       policy.PathMayCreate,
						WorkspaceRoots: []string{workDir},
						UserID:         domain.UserIDFromContext(ctx),
						ConversationID: domain.ConversationID(ctx),
						ExecutionScope: domain.ExecutionScopeID(ctx),
						TaskID:         domain.TaskID(ctx),
					})
					if !dec.Allowed {
						return nil, policy.DeniedError(dec)
					}
				}
				if len(resolvedPaths) == 0 {
					// No explicit path args: evaluate against workdir as operation context.
					dec := pol.EvaluatePath(ctx, policy.Request{
						Impact:         impact,
						Operation:      filepath.Base(cmdName),
						Path:           workDir,
						PathKind:       policy.PathAny,
						WorkspaceRoots: []string{workDir},
						UserID:         domain.UserIDFromContext(ctx),
						ConversationID: domain.ConversationID(ctx),
						ExecutionScope: domain.ExecutionScopeID(ctx),
						TaskID:         domain.TaskID(ctx),
					})
					if !dec.Allowed {
						return nil, policy.DeniedError(dec)
					}
					resolvedPaths = append(resolvedPaths, workDir)
				}
				// In autonomous/unrestricted mode, allow safe inspect/additive/modify commands that passed path policy
				// without legacy read-only allowlist blocking, except hard-blocked by InspectExecCommand.
				if mode == "read-only" && !allowed(cmdName, argv) {
					if impact == policy.ImpactInspect {
						// allow read-only inspection commands beyond the old allowlist unless InspectExecCommand blocked them.
					} else if pol.Evaluator().Mode() == policy.ModeSafe {
						return nil, fmt.Errorf("ACCESS_DENIED: %q is not permitted in safe/read-only mode. mode=%s impact=%s rule=mode.safe.command. What to do: switch to autonomous mode for additive/modify operations inside trusted roots, or request explicit approval/grant.", cmdName, pol.Evaluator().Mode(), impact)
					} else if impact == policy.ImpactDestructive {
						return nil, fmt.Errorf("ACCESS_DENIED: destructive command %q requires explicit approval. mode=%s impact=%s rule=impact.destructive.command. What to do: request terminal_request approval or a one-shot grant for the exact target paths after listing candidates.", cmdName, pol.Evaluator().Mode(), impact)
					}
					// additive/modify: allowed by mode; path policy already enforced above.
				}
			} else if mode == "read-only" && !allowed(cmdName, argv) {
				return nil, fmt.Errorf("ACCESS_DENIED: command %q with args %v is not permitted in read-only mode. mode=legacy impact=%s rule=terminal.read_only_allowlist. What to do: use a read-only diagnostic command, or request explicit approval via terminal_request after explaining the risk.", cmdName, argv, impact)
			}
			bin, err := exec.LookPath(cmdName)
			if err != nil {
				return nil, fmt.Errorf("command unavailable: %w", err)
			}
			seconds := 120
			if n, ok := args["timeout_seconds"].(float64); ok && n >= 1 && n <= 300 {
				seconds = int(n)
			}
			pctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
			id := domain.NewID("proc")
			p := &process{id: id, owner: domain.UserIDFromContext(ctx), command: filepath.Base(bin) + " " + strings.Join(argv, " "), status: "running", started: time.Now().UTC(), exitCode: -1, cancel: cancel}
			cmd := exec.CommandContext(pctx, bin, argv...)
			cmd.Dir = workDir
			configureProcess(cmd)
			cmd.Env = terminalEnv()
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				cancel()
				return nil, err
			}
			stderr, err := cmd.StderrPipe()
			if err != nil {
				cancel()
				return nil, err
			}
			if err = cmd.Start(); err != nil {
				cancel()
				return nil, err
			}
			p.pid = cmd.Process.Pid
			processes.Lock()
			processes.m[id] = p
			processes.Unlock()
			tools.EmitProgress(ctx, fmt.Sprintf("started pid=%d at=%s command=%s\n", p.pid, p.started.Format(time.RFC3339Nano), p.command))
			var wg sync.WaitGroup
			wg.Add(2)
			copyOutput := func(r io.Reader, stream string) {
				defer wg.Done()
				buf := make([]byte, 2048)
				for {
					n, e := r.Read(buf)
					if n > 0 {
						chunk := stream + string(buf[:n])
						p.mu.Lock()
						remain := maxOutput - len(p.output)
						if remain > 0 {
							if len(chunk) > remain {
								chunk = chunk[:remain]
								p.truncated = true
							}
							p.output += chunk
						} else {
							p.truncated = true
							chunk = ""
						}
						p.mu.Unlock()
						if chunk != "" {
							tools.EmitProgress(ctx, chunk)
						}
					}
					if e != nil {
						return
					}
				}
			}
			go copyOutput(stdout, "stdout: ")
			go copyOutput(stderr, "stderr: ")
			wg.Wait()
			err = cmd.Wait()
			timedOut := errors.Is(pctx.Err(), context.DeadlineExceeded)
			wasCanceled := errors.Is(pctx.Err(), context.Canceled)
			cancel()
			p.mu.Lock()
			p.ended = time.Now().UTC()
			p.status = "completed"
			if timedOut {
				p.status = "timed_out"
			} else if wasCanceled {
				p.status = "stopped"
			}
			if err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					p.exitCode = ee.ExitCode()
				} else if p.status == "completed" {
					p.status = "error"
				}
			} else {
				p.exitCode = 0
			}
			out := p.output
			status := p.status
			pid := p.pid
			exit := p.exitCode
			started := p.started
			duration := p.ended.Sub(started).Milliseconds()
			p.mu.Unlock()
			p.mu.Lock()
			truncated := p.truncated
			p.mu.Unlock()
			return map[string]any{"process_id": id, "command": p.command, "status": status, "pid": pid, "exit_code": exit, "started_at": started.Format(time.RFC3339Nano), "duration_ms": duration, "output": out, "truncated": truncated, "os": runtime.GOOS}, nil
		},
	}); err != nil {
		return err
	}
	if err := reg.Register(tools.Tool{Name: "terminal_status", Description: "Get status and bounded original output of a host process started by terminal_exec.", AccessLevel: domain.AccessRead, Timeout: 3 * time.Second, Parameters: map[string]any{"type": "object", "properties": map[string]any{"process_id": map[string]any{"type": "string"}}, "required": []string{"process_id"}}, Handler: func(ctx context.Context, a map[string]any) (any, error) {
		return getStatus(ctx, fmt.Sprint(a["process_id"]))
	}}); err != nil {
		return err
	}
	return reg.Register(tools.Tool{Name: "terminal_stop", Description: "Stop a running host process started by terminal_exec.", AccessLevel: domain.AccessRead, Timeout: 3 * time.Second, Parameters: map[string]any{"type": "object", "properties": map[string]any{"process_id": map[string]any{"type": "string"}}, "required": []string{"process_id"}}, Handler: func(ctx context.Context, a map[string]any) (any, error) {
		processes.RLock()
		p := processes.m[fmt.Sprint(a["process_id"])]
		processes.RUnlock()
		if p == nil {
			return nil, errors.New("unknown process_id")
		}
		if p.owner != domain.UserIDFromContext(ctx) {
			return nil, errors.New("unknown process_id")
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.status != "running" {
			return nil, fmt.Errorf("process is %s", p.status)
		}
		p.status = "stopping"
		p.cancel()
		return map[string]any{"process_id": p.id, "status": "stopping", "pid": p.pid}, nil
	}})
}

func terminalEnv() []string {
	path := os.Getenv("PATH")
	out := []string{}
	if path != "" {
		out = append(out, "PATH="+path)
	}
	out = append(out, "LANG=C", "LC_ALL=C")
	return out
}
func stringArgs(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		s, ok := x.(string)
		if !ok {
			return []string{"\x00invalid"}
		}
		out = append(out, s)
	}
	return out
}
func allowed(cmd string, args []string) bool {
	if strings.ContainsAny(cmd, "/\\") {
		return false
	}
	for _, a := range args {
		if strings.ContainsAny(a, "|&;<>$`()\n\r") {
			return false
		}
	}
	joined := strings.Join(args, " ")
	switch cmd {
	case "df":
		return isAllowedDF(args)
	case "uptime", "uname":
		return len(args) == 0 || (cmd == "uname" && joined == "-a") || (cmd == "uptime" && (joined == "-p" || joined == "-s"))
	case "ps":
		return (runtime.GOOS == "darwin" && (joined == "-axo pid,comm,%cpu,%mem" || joined == "aux")) || (runtime.GOOS != "darwin" && (joined == "-eo pid,comm,%cpu,%mem" || joined == "aux" || joined == "-ef"))
	case "diskutil":
		return runtime.GOOS == "darwin" && joined == "list"
	case "vm_stat":
		return runtime.GOOS == "darwin" && len(args) == 0
	case "top":
		return runtime.GOOS == "darwin" && joined == "-l 1 -n 10"
	case "lsblk":
		return runtime.GOOS != "darwin" && (len(args) == 0 || joined == "-f")
	case "findmnt":
		return runtime.GOOS != "darwin" && (len(args) == 0 || joined == "-rn")
	case "free":
		return runtime.GOOS != "darwin" && (len(args) == 0 || joined == "-h" || joined == "-m" || joined == "-k" || joined == "-b")
	case "docker":
		return isAllowedDocker(args)
	case "du":
		return isAllowedDU(args)
	case "ls":
		return isAllowedLS(args)
	case "stat", "file":
		return len(args) == 1 && isCleanDiagPath(args[0])
	case "find":
		return isAllowedFind(args)
	case "systemctl":
		return runtime.GOOS != "darwin" && isAllowedSystemctl(args)
	default:
		return false
	}
}

func isAllowedDF(args []string) bool {
	isDFPath := func(p string) bool {
		clean := filepath.Clean(strings.TrimSpace(p))
		return isCleanDiagPath(p) && clean != "/etc" && !strings.HasPrefix(clean, "/etc/")
	}
	if len(args) == 0 {
		return true
	}
	if len(args) == 1 {
		return args[0] == "-h" || args[0] == "-k" || args[0] == "-hT" || isDFPath(args[0])
	}
	if len(args) == 2 && (args[0] == "-h" || args[0] == "-k" || args[0] == "-hT") {
		return isDFPath(args[1])
	}
	return false
}

func isAllowedLS(args []string) bool {
	paths := 0
	for _, a := range args {
		a = strings.TrimSpace(a)
		if a == "" {
			return false
		}
		if strings.HasPrefix(a, "-") {
			if !isSafeLSFlag(a) {
				return false
			}
			continue
		}
		if !isCleanDiagPath(a) {
			return false
		}
		paths++
		if paths > 1 {
			return false
		}
	}
	return true
}

func isSafeLSFlag(flag string) bool {
	if len(flag) < 2 || flag[0] != '-' || strings.HasPrefix(flag, "--") {
		return false
	}
	for _, r := range flag[1:] {
		switch r {
		case 'l', 'a', 'A', 'h', '1', 'S', 't', 'r', 'd':
		default:
			return false
		}
	}
	return true
}

func isAllowedFind(args []string) bool {
	if len(args) < 1 || !isCleanDiagPath(args[0]) {
		return false
	}
	for _, a := range args[1:] {
		la := strings.ToLower(strings.TrimSpace(a))
		if la == "-exec" || la == "-execdir" || la == "-ok" || la == "-okdir" || la == "-delete" {
			return false
		}
	}
	return true
}

func isAllowedDU(args []string) bool {
	if len(args) == 2 && args[0] == "-sh" {
		return isCleanDiagPath(args[1])
	}
	if runtime.GOOS == "darwin" && len(args) == 4 && args[0] == "-h" && args[1] == "-d" && args[2] == "1" {
		return isCleanDiagPath(args[3])
	}
	if runtime.GOOS != "darwin" && len(args) == 3 && args[0] == "-h" && args[1] == "--max-depth=1" {
		return isCleanDiagPath(args[2])
	}
	return false
}

func isCleanDiagPath(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" || strings.HasPrefix(p, "-") || strings.Contains(p, "..") || security.IsSensitivePath(p) {
		return false
	}
	return true
}

func isAllowedSystemctl(args []string) bool {
	joined := strings.Join(args, " ")
	if joined == "list-units --state=failed --no-pager" || joined == "--user list-units --no-pager" {
		return true
	}
	if len(args) == 3 && args[0] == "status" && args[2] == "--no-pager" {
		u := strings.TrimSpace(args[1])
		return u != "" && !strings.HasPrefix(u, "-")
	}
	return false
}

func isAllowedDocker(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		if strings.ContainsAny(a, "|&;<>$`()\n\r*?~=") {
			return false
		}
	}
	sub := args[0]
	switch sub {
	case "ps":
		for _, a := range args[1:] {
			if !isSafeDockerFlag(a, []string{"-a", "--all", "-q", "--quiet", "-s", "--size", "-l", "--latest", "--no-trunc"}) {
				return false
			}
		}
		return true
	case "images":
		for _, a := range args[1:] {
			if !isSafeDockerFlag(a, []string{"-a", "--all", "-q", "--quiet", "--digests", "--no-trunc"}) {
				return false
			}
		}
		return true
	case "container":
		if len(args) < 2 {
			return false
		}
		op := args[1]
		if op == "ls" || op == "list" || op == "ps" {
			for _, a := range args[2:] {
				if !isSafeDockerFlag(a, []string{"-a", "--all", "-q", "--quiet", "-s", "--size", "-l", "--latest", "--no-trunc"}) {
					return false
				}
			}
			return true
		}
		return false
	case "image":
		if len(args) < 2 {
			return false
		}
		op := args[1]
		if op == "ls" || op == "list" {
			for _, a := range args[2:] {
				if !isSafeDockerFlag(a, []string{"-a", "--all", "-q", "--quiet", "--digests", "--no-trunc"}) {
					return false
				}
			}
			return true
		}
		return false
	case "stats":
		hasNoStream := false
		for _, a := range args[1:] {
			if a == "--no-stream" {
				hasNoStream = true
			} else if !isSafeDockerFlag(a, []string{"--no-stream", "-a", "--all"}) {
				return false
			}
		}
		return hasNoStream
	case "version", "info":
		return len(args) == 1
	default:
		return false
	}
}

func isSafeDockerFlag(f string, allowed []string) bool {
	for _, a := range allowed {
		if f == a {
			return true
		}
	}
	return false
}

func getStatus(ctx context.Context, id string) (any, error) {
	processes.RLock()
	p := processes.m[id]
	processes.RUnlock()
	if p == nil {
		return nil, errors.New("unknown process_id")
	}
	if p.owner != domain.UserIDFromContext(ctx) {
		return nil, errors.New("unknown process_id")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	duration := time.Since(p.started)
	if !p.ended.IsZero() {
		duration = p.ended.Sub(p.started)
	}
	return map[string]any{"process_id": p.id, "command": p.command, "status": p.status, "pid": p.pid, "exit_code": p.exitCode, "started_at": p.started.Format(time.RFC3339Nano), "duration_ms": duration.Milliseconds(), "output": p.output, "truncated": p.truncated}, nil
}
