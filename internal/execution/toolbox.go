package execution

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/oscompat"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tasks"
	"github.com/AVP-Dev/akes/internal/tools"
)

const (
	// MaxWorkspaceWriteBytes limits individual file write/create payloads produced by Native Writer.
	MaxWorkspaceWriteBytes = 512 * 1024

	// MaxWorkspaceReadBytes limits single fs.read line output payload.
	MaxWorkspaceReadBytes = 256 * 1024
)

var (
	ErrOutOfAllowedScope = errors.New("path is outside task allowed_scope")
	ErrGitMetadataAccess = errors.New("modifying or reading .git internals directly is forbidden")
	ErrHashMismatch      = errors.New("file content hash does not match expected_sha256")
)

// AllowedExecTools governs commands executable by Native Writer via exec.run inside the sandbox.
// Interpreters with arbitrary inline scripts (sh, bash, zsh) and raw network tools (curl, wget) are excluded.
var AllowedExecTools = map[string]bool{
	"go":      true,
	"cargo":   true,
	"npm":     true,
	"pnpm":    true,
	"bun":     true,
	"yarn":    true,
	"npx":     true,
	"node":    true,
	"python3": true,
	"pytest":  true,
	"ruff":    true,
	"make":    true,
	"cmake":   true,
	"ctest":   true,
	"mvn":     true,
	"gradle":  true,
	"dotnet":  true,
	"ls":      true,
	"pwd":     true,
	"true":    true,
	"false":   true,
	"echo":    true,
}

// TaskPermissionPolicy enforces server-side execution boundaries for Native Writer tools:
// READ + EXECUTE are permitted ONLY while valid EXECUTE approval bound to SpecHash exists;
// PUBLISH and DESTRUCTIVE remain blocked from inside the Writer loop.
type TaskPermissionPolicy struct {
	approvals *approvals.Service
	task      tasks.Task
}

func (p TaskPermissionPolicy) AuthorizeTool(ctx context.Context, toolName string, level domain.AccessLevel, _ map[string]any) error {
	switch level {
	case domain.AccessRead:
		return nil
	case domain.AccessExecute:
		if p.approvals == nil {
			return fmt.Errorf("%w: approvals service unavailable for %s", tools.ErrPermissionDenied, toolName)
		}
		if _, err := p.approvals.Verify(ctx, p.task.ID, p.task.SpecHash, domain.AccessExecute); err != nil {
			return fmt.Errorf("%w: %v", tools.ErrPermissionDenied, err)
		}
		return nil
	default:
		return fmt.Errorf("%w: access level %s not allowed inside Native Writer for tool %s", tools.ErrPermissionDenied, level, toolName)
	}
}

type execProcess struct {
	ID         string   `json:"exec_id"`
	Tool       string   `json:"tool"`
	Args       []string `json:"args,omitempty"`
	Sandbox    string   `json:"sandbox"`
	Status     string   `json:"status"` // running, exited, failed, cancelled, timed_out
	PID        int      `json:"pid,omitempty"`
	ExitCode   *int     `json:"exit_code,omitempty"`
	Output     string   `json:"output,omitempty"`
	Error      string   `json:"error,omitempty"`
	StartedAt  string   `json:"started_at"`
	FinishedAt string   `json:"finished_at,omitempty"`
	cancel     context.CancelFunc
	pid        int
	tree       *oscompat.ProcessTree
	mu         sync.Mutex
}

// WorkspaceExecManager tracks sandboxed commands spawned by exec.run for a single task run.
type WorkspaceExecManager struct {
	cfg      *config.Config
	cfgPath  string
	wsDir    string
	task     tasks.Task
	redactor *security.Redactor

	mu    sync.Mutex
	procs map[string]*execProcess
}

func newWorkspaceExecManager(cfg *config.Config, cfgPath, wsDir string, t tasks.Task, redactor *security.Redactor) *WorkspaceExecManager {
	if redactor == nil {
		redactor = security.NewRedactor()
	}
	return &WorkspaceExecManager{
		cfg:      cfg,
		cfgPath:  cfgPath,
		wsDir:    wsDir,
		task:     t,
		redactor: redactor,
		procs:    make(map[string]*execProcess),
	}
}

// KillAll terminates any remaining background processes started via exec.run.
func (m *WorkspaceExecManager) KillAll() {
	m.mu.Lock()
	list := make([]*execProcess, 0, len(m.procs))
	for _, p := range m.procs {
		list = append(list, p)
	}
	m.mu.Unlock()
	for _, p := range list {
		p.mu.Lock()
		c := p.cancel
		pid := p.pid
		tree := p.tree
		p.mu.Unlock()
		if c != nil {
			c()
		}
		if tree != nil {
			_ = tree.Kill()
		} else if pid > 0 {
			_ = oscompat.KillProcessGroup(pid)
		}
	}
}

func (m *WorkspaceExecManager) run(ctx context.Context, toolName string, args []string, workingDir string, timeoutSec int, background bool) (map[string]any, error) {
	toolName = strings.TrimSpace(toolName)
	if toolName == "" || strings.ContainsAny(toolName, `/\`) {
		return nil, errors.New("tool must be a bare allowlisted command name")
	}
	if !AllowedExecTools[toolName] {
		return nil, fmt.Errorf("tool %q is not permitted in workspace exec allowlist", toolName)
	}
	if err := security.InspectExecCommand(toolName, args); err != nil {
		return nil, err
	}

	workDir := m.wsDir
	if wd := strings.TrimSpace(workingDir); wd != "" && wd != "." {
		resolved, err := validateWorkspaceRelPath(m.wsDir, wd, nil, false)
		if err != nil {
			return nil, fmt.Errorf("invalid working_dir: %w", err)
		}
		workDir = filepath.Join(m.wsDir, filepath.FromSlash(resolved))
	}

	if timeoutSec <= 0 {
		timeoutSec = 60
	} else if timeoutSec > 300 {
		timeoutSec = 300
	}

	sbRes, err := security.WrapCommand(security.SandboxSpec{
		Mode:              m.cfg.Execution.SandboxMode,
		AllowUnisolated:   m.cfg.Execution.AllowUnisolated,
		ExplicitTaskAllow: m.task.AllowUnisolated,
		WorkspaceDir:      m.wsDir,
		WorkingDir:        workDir,
		DataDir:           m.cfg.Storage.DataDir,
		ConfigPath:        m.cfgPath,
		ExecID:            domain.NewID("wex"),
		AllowNetwork:      m.cfg.Execution.AllowNetworkInSandbox,
		DockerImage:       m.cfg.Execution.DockerSandboxImage,
		MaxMemoryMB:       m.cfg.Execution.MaxMemoryMB,
		AllowedEnvVars:    m.cfg.Execution.AllowedEnvVars,
	}, toolName, args)
	if err != nil {
		return nil, fmt.Errorf("sandbox blocked exec.run: %w", err)
	}

	execID := domain.NewID("cmd")
	procCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	proc := &execProcess{
		ID:        execID,
		Tool:      toolName,
		Args:      args,
		Sandbox:   string(sbRes.Kind),
		Status:    "running",
		StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
		cancel:    cancel,
	}

	cmd := exec.CommandContext(procCtx, sbRes.Binary, sbRes.Args...)
	cmd.Dir = workDir
	cmd.Env = sbRes.Env
	oscompat.ConfigureProcessGroupCancel(cmd)
	cmd.WaitDelay = 2 * time.Second

	stdoutPipe, sErr := cmd.StdoutPipe()
	stderrPipe, eErr := cmd.StderrPipe()
	if sErr != nil || eErr != nil {
		sbRes.Cleanup()
		cancel()
		return nil, errors.New("failed to attach output pipes")
	}

	if err := cmd.Start(); err != nil {
		sbRes.Cleanup()
		cancel()
		return nil, fmt.Errorf("start %s: %w", toolName, err)
	}
	tree := oscompat.AttachProcessTree(cmd)
	proc.mu.Lock()
	proc.pid = cmd.Process.Pid
	proc.PID = cmd.Process.Pid
	proc.tree = tree
	proc.mu.Unlock()

	m.mu.Lock()
	m.procs[execID] = proc
	m.mu.Unlock()

	var outBuf bytes.Buffer
	var outMu sync.Mutex
	var wg sync.WaitGroup
	readPipe := func(r io.Reader) {
		defer wg.Done()
		tmp := make([]byte, 4096)
		for {
			n, rErr := r.Read(tmp)
			if n > 0 {
				outMu.Lock()
				if outBuf.Len() < 64*1024 {
					rem := 64*1024 - outBuf.Len()
					if n > rem {
						outBuf.Write(tmp[:rem])
					} else {
						outBuf.Write(tmp[:n])
					}
				}
				outMu.Unlock()
			}
			if rErr != nil {
				break
			}
		}
	}
	wg.Add(2)
	go readPipe(stdoutPipe)
	go readPipe(stderrPipe)

	waitAndFinish := func() {
		defer sbRes.Cleanup()
		defer cancel()
		defer tree.Release()
		wg.Wait()
		waitErr := cmd.Wait()
		exitCode := 0
		if waitErr != nil {
			var ee *exec.ExitError
			if errors.As(waitErr, &ee) {
				exitCode = ee.ExitCode()
			} else {
				exitCode = -1
			}
		}
		outMu.Lock()
		outStr := m.redactor.Redact(outBuf.String())
		outMu.Unlock()

		proc.mu.Lock()
		proc.ExitCode = &exitCode
		proc.Output = outStr
		proc.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		switch {
		case errors.Is(procCtx.Err(), context.DeadlineExceeded):
			proc.Status = "timed_out"
			proc.Error = "command timed out"
		case errors.Is(procCtx.Err(), context.Canceled):
			proc.Status = "cancelled"
			proc.Error = "command cancelled"
		case waitErr != nil:
			proc.Status = "failed"
			proc.Error = m.redactor.Redact(waitErr.Error())
		default:
			proc.Status = "exited"
		}
		proc.mu.Unlock()
	}

	if background {
		go waitAndFinish()
		return map[string]any{
			"exec_id":    execID,
			"status":     "running",
			"pid":        proc.PID,
			"sandbox":    proc.Sandbox,
			"background": true,
		}, nil
	}

	waitAndFinish()
	return m.status(execID)
}

func (m *WorkspaceExecManager) status(execID string) (map[string]any, error) {
	m.mu.Lock()
	proc, ok := m.procs[execID]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("exec_id %q not found", execID)
	}
	proc.mu.Lock()
	defer proc.mu.Unlock()
	return map[string]any{
		"exec_id":     proc.ID,
		"tool":        proc.Tool,
		"sandbox":     proc.Sandbox,
		"status":      proc.Status,
		"pid":         proc.PID,
		"exit_code":   proc.ExitCode,
		"output":      proc.Output,
		"error":       proc.Error,
		"started_at":  proc.StartedAt,
		"finished_at": proc.FinishedAt,
	}, nil
}

func (m *WorkspaceExecManager) cancel(execID string) (map[string]any, error) {
	m.mu.Lock()
	proc, ok := m.procs[execID]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("exec_id %q not found", execID)
	}
	proc.mu.Lock()
	c := proc.cancel
	pid := proc.pid
	tree := proc.tree
	proc.mu.Unlock()
	if c != nil {
		c()
	}
	if tree != nil {
		_ = tree.Kill()
	} else if pid > 0 {
		_ = oscompat.KillProcessGroup(pid)
	}
	time.Sleep(50 * time.Millisecond)
	return m.status(execID)
}

// WorkspaceToolbox holds an isolated Tool Registry and ExecManager scoped to a single task worktree.
type WorkspaceToolbox struct {
	Registry *tools.Registry
	ExecMgr  *WorkspaceExecManager
}

// NewWorkspaceToolbox constructs a task-isolated Tool Registry with read, write, patch, and sandboxed exec tools.
// Every path operation is confined strictly to wsDir via os.OpenRoot, AllowedScope, and IsSensitivePath.
func NewWorkspaceToolbox(
	cfg *config.Config,
	cfgPath string,
	store *storage.Store,
	aprSvc *approvals.Service,
	gitCli *git.Client,
	redactor *security.Redactor,
	t tasks.Task,
	wsDir string,
) (*WorkspaceToolbox, error) {
	if redactor == nil {
		redactor = security.NewRedactor()
	}
	realWS, err := filepath.EvalSymlinks(wsDir)
	if err != nil {
		realWS, err = filepath.Abs(wsDir)
		if err != nil {
			return nil, err
		}
	}
	policy := TaskPermissionPolicy{approvals: aprSvc, task: t}
	reg := tools.NewRegistry(cfg.Storage.MaxToolOutputBytes, policy, redactor, store)
	execMgr := newWorkspaceExecManager(cfg, cfgPath, realWS, t, redactor)

	toStrings := func(v any) []string {
		arr, ok := v.([]any)
		if !ok {
			return nil
		}
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}

	toolDefs := []tools.Tool{
		// ---- Read & Research (Workspace-scoped) ----
		{
			Name:        "fs.list",
			Description: "List files and directories inside the task workspace.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"subpath":   map[string]any{"type": "string"},
					"max_depth": map[string]any{"type": "integer"},
				},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				sub, _ := args["subpath"].(string)
				target := realWS
				if sub != "" && sub != "." {
					norm, pErr := validateWorkspaceRelPath(realWS, sub, nil, false)
					if pErr != nil {
						return nil, pErr
					}
					target = filepath.Join(realWS, filepath.FromSlash(norm))
				}
				maxDepth := 3
				if md, ok := args["max_depth"].(float64); ok && md > 0 && md <= 6 {
					maxDepth = int(md)
				}
				var entries []string
				_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, walkErr error) error {
					if walkErr != nil {
						return nil
					}
					rel, _ := filepath.Rel(realWS, p)
					if rel == "." {
						return nil
					}
					if isGitPath(rel) || security.IsSensitivePath(rel) || d.Name() == "node_modules" {
						if d.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					relFromTarget, _ := filepath.Rel(target, p)
					depth := strings.Count(filepath.ToSlash(relFromTarget), "/") + 1
					if depth > maxDepth {
						if d.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					if d.IsDir() {
						entries = append(entries, filepath.ToSlash(rel)+"/")
					} else {
						entries = append(entries, filepath.ToSlash(rel))
					}
					if len(entries) >= 300 {
						return fs.SkipAll
					}
					return nil
				})
				sort.Strings(entries)
				return entries, nil
			},
		},
		{
			Name:        "fs.read",
			Description: "Read a file inside the task workspace with line numbers and sha256 hash.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":       map[string]any{"type": "string"},
					"start_line": map[string]any{"type": "integer"},
					"end_line":   map[string]any{"type": "integer"},
				},
				"required": []string{"path"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				norm, err := validateWorkspaceRelPath(realWS, args["path"].(string), nil, false)
				if err != nil {
					return nil, err
				}
				rootFS, err := os.OpenRoot(realWS)
				if err != nil {
					return nil, err
				}
				defer rootFS.Close()
				data, err := rootFS.ReadFile(filepath.FromSlash(norm))
				if err != nil {
					return nil, err
				}
				sum := sha256.Sum256(data)
				hashHex := hex.EncodeToString(sum[:])

				lines := strings.Split(string(data), "\n")
				start := 1
				if sl, ok := args["start_line"].(float64); ok && sl >= 1 {
					start = int(sl)
				}
				end := start + 250
				if el, ok := args["end_line"].(float64); ok && el >= float64(start) {
					end = int(el)
				}
				if end > len(lines) {
					end = len(lines)
				}
				var sb strings.Builder
				for i := start; i <= end && i <= len(lines); i++ {
					fmt.Fprintf(&sb, "%d: %s\n", i, lines[i-1])
					if sb.Len() > MaxWorkspaceReadBytes {
						sb.WriteString("...[truncated]")
						break
					}
				}
				return map[string]any{
					"path":        norm,
					"sha256":      hashHex,
					"total_lines": len(lines),
					"start_line":  start,
					"end_line":    end,
					"content":     sb.String(),
				}, nil
			},
		},
		{
			Name:        "fs.search",
			Description: "Search text inside task workspace files (case-insensitive substring).",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":   map[string]any{"type": "string"},
					"subpath": map[string]any{"type": "string"},
				},
				"required": []string{"query"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				q := strings.ToLower(strings.TrimSpace(args["query"].(string)))
				if q == "" {
					return nil, errors.New("query is required")
				}
				target := realWS
				if sub, _ := args["subpath"].(string); sub != "" && sub != "." {
					norm, pErr := validateWorkspaceRelPath(realWS, sub, nil, false)
					if pErr != nil {
						return nil, pErr
					}
					target = filepath.Join(realWS, filepath.FromSlash(norm))
				}
				type hit struct {
					Path string `json:"path"`
					Line int    `json:"line"`
					Text string `json:"text"`
				}
				var hits []hit
				_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, walkErr error) error {
					if walkErr != nil {
						return nil
					}
					rel, _ := filepath.Rel(realWS, p)
					if isGitPath(rel) || security.IsSensitivePath(rel) || d.Name() == "node_modules" {
						if d.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					if d.IsDir() {
						return nil
					}
					info, iErr := d.Info()
					if iErr != nil || info.Size() > MaxWorkspaceWriteBytes {
						return nil
					}
					f, fErr := os.Open(p)
					if fErr != nil {
						return nil
					}
					sc := bufio.NewScanner(f)
					lineNum := 0
					for sc.Scan() {
						lineNum++
						txt := sc.Text()
						if strings.Contains(strings.ToLower(txt), q) {
							if len(txt) > 220 {
								txt = txt[:220] + "..."
							}
							hits = append(hits, hit{Path: filepath.ToSlash(rel), Line: lineNum, Text: txt})
							if len(hits) >= 80 {
								_ = f.Close()
								return fs.SkipAll
							}
						}
					}
					_ = f.Close()
					return nil
				})
				return hits, nil
			},
		},
		{
			Name:        "fs.metadata",
			Description: "Inspect file size, permissions, and sha256 inside the task workspace.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"path": map[string]any{"type": "string"}},
				"required":   []string{"path"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				norm, err := validateWorkspaceRelPath(realWS, args["path"].(string), nil, false)
				if err != nil {
					return nil, err
				}
				rootFS, err := os.OpenRoot(realWS)
				if err != nil {
					return nil, err
				}
				defer rootFS.Close()
				info, err := rootFS.Lstat(filepath.FromSlash(norm))
				if err != nil {
					return nil, err
				}
				out := map[string]any{
					"path":     norm,
					"is_dir":   info.IsDir(),
					"size":     info.Size(),
					"modified": info.ModTime().UTC().Format(time.RFC3339),
				}
				if !info.IsDir() && info.Size() <= MaxWorkspaceWriteBytes {
					if data, rErr := rootFS.ReadFile(filepath.FromSlash(norm)); rErr == nil {
						sum := sha256.Sum256(data)
						out["sha256"] = hex.EncodeToString(sum[:])
					}
				}
				return out, nil
			},
		},
		{
			Name:        "git.status",
			Description: "Inspect Git status in the task workspace.",
			AccessLevel: domain.AccessRead,
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				return gitCli.Status(ctx, realWS)
			},
		},
		{
			Name:        "git.diff",
			Description: "Inspect Git diff against base commit SHA in the task workspace.",
			AccessLevel: domain.AccessRead,
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				return gitCli.WorktreeDiff(ctx, realWS, t.BaseCommitSHA)
			},
		},
		{
			Name:        "git.log",
			Description: "Inspect recent Git commits in the task workspace.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"limit": map[string]any{"type": "integer"}},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				lim := 10
				if l, ok := args["limit"].(float64); ok && l > 0 {
					lim = int(l)
				}
				return gitCli.Log(ctx, realWS, "", lim)
			},
		},
		{
			Name:        "git.show",
			Description: "Show commit details at a specific Git ref.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"rev": map[string]any{"type": "string"}},
				"required":   []string{"rev"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return gitCli.Show(ctx, realWS, args["rev"].(string))
			},
		},

		// ---- Workspace Write & Patch Tools (AccessExecute, Strictly Confined) ----
		{
			Name:        "fs.create",
			Description: "Create a new file inside allowed_scope (fails if file already exists).",
			AccessLevel: domain.AccessExecute,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string"},
					"content": map[string]any{"type": "string"},
				},
				"required": []string{"path", "content"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				norm, err := validateWorkspaceRelPath(realWS, args["path"].(string), t.AllowedScope, true)
				if err != nil {
					return nil, err
				}
				content := args["content"].(string)
				if len(content) > MaxWorkspaceWriteBytes {
					return nil, fmt.Errorf("content size %d exceeds max %d bytes", len(content), MaxWorkspaceWriteBytes)
				}
				rootFS, err := os.OpenRoot(realWS)
				if err != nil {
					return nil, err
				}
				defer rootFS.Close()
				relOS := filepath.FromSlash(norm)
				if dir := filepath.Dir(relOS); dir != "." {
					if err := rootFS.MkdirAll(dir, 0o750); err != nil {
						return nil, err
					}
				}
				f, err := rootFS.OpenFile(relOS, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
				if err != nil {
					return nil, err
				}
				_, wErr := f.Write([]byte(content))
				cErr := f.Close()
				if wErr != nil {
					return nil, wErr
				}
				if cErr != nil {
					return nil, cErr
				}
				sum := sha256.Sum256([]byte(content))
				return map[string]any{"path": norm, "bytes": len(content), "sha256": hex.EncodeToString(sum[:])}, nil
			},
		},
		{
			Name:        "fs.write",
			Description: "Write a file inside allowed_scope. Requires expected_sha256 when overwriting an existing file to avoid stale overwrites.",
			AccessLevel: domain.AccessExecute,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":            map[string]any{"type": "string"},
					"content":         map[string]any{"type": "string"},
					"expected_sha256": map[string]any{"type": "string"},
				},
				"required": []string{"path", "content"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				norm, err := validateWorkspaceRelPath(realWS, args["path"].(string), t.AllowedScope, true)
				if err != nil {
					return nil, err
				}
				content := args["content"].(string)
				if len(content) > MaxWorkspaceWriteBytes {
					return nil, fmt.Errorf("content size %d exceeds max %d bytes", len(content), MaxWorkspaceWriteBytes)
				}
				rootFS, err := os.OpenRoot(realWS)
				if err != nil {
					return nil, err
				}
				defer rootFS.Close()
				relOS := filepath.FromSlash(norm)
				expected, _ := args["expected_sha256"].(string)
				if existing, rErr := rootFS.ReadFile(relOS); rErr == nil {
					curSum := sha256.Sum256(existing)
					curHex := hex.EncodeToString(curSum[:])
					if expected == "" {
						return nil, fmt.Errorf("%w: overwriting existing file requires expected_sha256 (current=%s)", ErrHashMismatch, curHex)
					}
					if !strings.EqualFold(strings.TrimSpace(expected), curHex) {
						return nil, fmt.Errorf("%w: expected %s got %s", ErrHashMismatch, expected, curHex)
					}
				} else if expected != "" {
					return nil, fmt.Errorf("%w: file does not exist for expected_sha256 %s", ErrHashMismatch, expected)
				}
				if dir := filepath.Dir(relOS); dir != "." {
					if err := rootFS.MkdirAll(dir, 0o750); err != nil {
						return nil, err
					}
				}
				if err := rootFS.WriteFile(relOS, []byte(content), 0o644); err != nil {
					return nil, err
				}
				sum := sha256.Sum256([]byte(content))
				return map[string]any{"path": norm, "bytes": len(content), "sha256": hex.EncodeToString(sum[:])}, nil
			},
		},
		{
			Name:        "fs.apply_patch",
			Description: "Apply targeted search/replace edits to an existing file inside allowed_scope (preferred over full rewrites).",
			AccessLevel: domain.AccessExecute,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":            map[string]any{"type": "string"},
					"expected_sha256": map[string]any{"type": "string"},
					"edits":           map[string]any{"type": "array"},
				},
				"required": []string{"path", "edits"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				norm, err := validateWorkspaceRelPath(realWS, args["path"].(string), t.AllowedScope, true)
				if err != nil {
					return nil, err
				}
				rawEdits, ok := args["edits"].([]any)
				if !ok || len(rawEdits) == 0 {
					return nil, errors.New("non-empty edits array is required")
				}
				rootFS, err := os.OpenRoot(realWS)
				if err != nil {
					return nil, err
				}
				defer rootFS.Close()
				relOS := filepath.FromSlash(norm)
				raw, err := rootFS.ReadFile(relOS)
				if err != nil {
					return nil, err
				}
				curSum := sha256.Sum256(raw)
				curHex := hex.EncodeToString(curSum[:])
				if exp, _ := args["expected_sha256"].(string); exp != "" && !strings.EqualFold(strings.TrimSpace(exp), curHex) {
					return nil, fmt.Errorf("%w: expected %s got %s", ErrHashMismatch, exp, curHex)
				}

				updated := string(raw)
				for idx, item := range rawEdits {
					m, ok := item.(map[string]any)
					if !ok {
						return nil, fmt.Errorf("edit[%d]: must be an object", idx)
					}
					oldText, _ := m["old_text"].(string)
					newText, _ := m["new_text"].(string)
					replaceAll, _ := m["replace_all"].(bool)
					if oldText == "" {
						return nil, fmt.Errorf("edit[%d]: old_text is required", idx)
					}
					count := strings.Count(updated, oldText)
					if count == 0 {
						return nil, fmt.Errorf("edit[%d]: old_text not found in %s", idx, norm)
					}
					if count > 1 && !replaceAll {
						return nil, fmt.Errorf("edit[%d]: old_text matched %d times in %s (set replace_all=true or provide more context)", idx, count, norm)
					}
					if replaceAll {
						updated = strings.ReplaceAll(updated, oldText, newText)
					} else {
						updated = strings.Replace(updated, oldText, newText, 1)
					}
				}
				if len(updated) > MaxWorkspaceWriteBytes {
					return nil, fmt.Errorf("patched file size %d exceeds max %d bytes", len(updated), MaxWorkspaceWriteBytes)
				}
				if err := rootFS.WriteFile(relOS, []byte(updated), 0o644); err != nil {
					return nil, err
				}
				newSum := sha256.Sum256([]byte(updated))
				return map[string]any{"path": norm, "edits_applied": len(rawEdits), "sha256": hex.EncodeToString(newSum[:])}, nil
			},
		},
		{
			Name:        "fs.mkdir",
			Description: "Create a directory inside allowed_scope.",
			AccessLevel: domain.AccessExecute,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"path": map[string]any{"type": "string"}},
				"required":   []string{"path"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				norm, err := validateWorkspaceRelPath(realWS, args["path"].(string), t.AllowedScope, true)
				if err != nil {
					return nil, err
				}
				rootFS, err := os.OpenRoot(realWS)
				if err != nil {
					return nil, err
				}
				defer rootFS.Close()
				if err := rootFS.MkdirAll(filepath.FromSlash(norm), 0o750); err != nil {
					return nil, err
				}
				return map[string]any{"path": norm, "created": true}, nil
			},
		},
		{
			Name:        "fs.move",
			Description: "Move/rename a file inside allowed_scope.",
			AccessLevel: domain.AccessExecute,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"from_path": map[string]any{"type": "string"},
					"to_path":   map[string]any{"type": "string"},
				},
				"required": []string{"from_path", "to_path"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				fromNorm, err := validateWorkspaceRelPath(realWS, args["from_path"].(string), t.AllowedScope, true)
				if err != nil {
					return nil, err
				}
				toNorm, err := validateWorkspaceRelPath(realWS, args["to_path"].(string), t.AllowedScope, true)
				if err != nil {
					return nil, err
				}
				rootFS, err := os.OpenRoot(realWS)
				if err != nil {
					return nil, err
				}
				defer rootFS.Close()
				if dir := filepath.Dir(filepath.FromSlash(toNorm)); dir != "." {
					if err := rootFS.MkdirAll(dir, 0o750); err != nil {
						return nil, err
					}
				}
				if err := rootFS.Rename(filepath.FromSlash(fromNorm), filepath.FromSlash(toNorm)); err != nil {
					return nil, err
				}
				return map[string]any{"from_path": fromNorm, "to_path": toNorm, "moved": true}, nil
			},
		},
		{
			Name:        "fs.delete",
			Description: "Delete a single regular file inside allowed_scope.",
			AccessLevel: domain.AccessExecute,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":            map[string]any{"type": "string"},
					"expected_sha256": map[string]any{"type": "string"},
				},
				"required": []string{"path"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				norm, err := validateWorkspaceRelPath(realWS, args["path"].(string), t.AllowedScope, true)
				if err != nil {
					return nil, err
				}
				rootFS, err := os.OpenRoot(realWS)
				if err != nil {
					return nil, err
				}
				defer rootFS.Close()
				relOS := filepath.FromSlash(norm)
				info, err := rootFS.Lstat(relOS)
				if err != nil {
					return nil, err
				}
				if info.IsDir() {
					return nil, errors.New("fs.delete only deletes regular files, not directories")
				}
				if exp, _ := args["expected_sha256"].(string); exp != "" {
					raw, rErr := rootFS.ReadFile(relOS)
					if rErr != nil {
						return nil, rErr
					}
					sum := sha256.Sum256(raw)
					curHex := hex.EncodeToString(sum[:])
					if !strings.EqualFold(strings.TrimSpace(exp), curHex) {
						return nil, fmt.Errorf("%w: expected %s got %s", ErrHashMismatch, exp, curHex)
					}
				}
				if err := rootFS.Remove(relOS); err != nil {
					return nil, err
				}
				return map[string]any{"path": norm, "deleted": true}, nil
			},
		},

		// ---- Sandboxed Command Execution ----
		{
			Name:        "exec.run",
			Description: "Run an allowlisted build/test tool (go, cargo, npm, pytest, make, etc.) inside the task sandbox.",
			AccessLevel: domain.AccessExecute,
			Timeout:     310 * time.Second,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"tool":            map[string]any{"type": "string"},
					"args":            map[string]any{"type": "array"},
					"working_dir":     map[string]any{"type": "string"},
					"timeout_seconds": map[string]any{"type": "integer"},
					"background":      map[string]any{"type": "boolean"},
				},
				"required": []string{"tool"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				wd, _ := args["working_dir"].(string)
				var timeoutSec int
				if ts, ok := args["timeout_seconds"].(float64); ok {
					timeoutSec = int(ts)
				}
				bg, _ := args["background"].(bool)
				return execMgr.run(ctx, args["tool"].(string), toStrings(args["args"]), wd, timeoutSec, bg)
			},
		},
		{
			Name:        "exec.status",
			Description: "Check status and output of a command launched via exec.run.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"exec_id": map[string]any{"type": "string"}},
				"required":   []string{"exec_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return execMgr.status(args["exec_id"].(string))
			},
		},
		{
			Name:        "exec.cancel",
			Description: "Cancel a running background command started via exec.run.",
			AccessLevel: domain.AccessExecute,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"exec_id": map[string]any{"type": "string"}},
				"required":   []string{"exec_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return execMgr.cancel(args["exec_id"].(string))
			},
		},
	}

	// Keep unused import projects check cleanly avoided if needed; ValidateCheckDefs is in projects.
	_ = projects.AllowedCheckTools

	for _, td := range toolDefs {
		if err := reg.Register(td); err != nil {
			return nil, err
		}
	}
	return &WorkspaceToolbox{
		Registry: reg,
		ExecMgr:  execMgr,
	}, nil
}

func isGitPath(rel string) bool {
	s := filepath.ToSlash(filepath.Clean(rel))
	return s == ".git" || strings.HasPrefix(s, ".git/")
}

func validateWorkspaceRelPath(realWS, raw string, allowedScope []string, checkScope bool) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" || p == "." {
		return "", security.ErrPathTraversal
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return "", security.ErrPathTraversal
	}
	norm := filepath.ToSlash(filepath.Clean(p))
	if norm == "." || norm == ".." || strings.HasPrefix(norm, "../") {
		return "", security.ErrPathTraversal
	}
	if isGitPath(norm) {
		return "", ErrGitMetadataAccess
	}
	if security.IsSensitivePath(norm) {
		return "", security.ErrSensitiveFile
	}
	if checkScope && len(allowedScope) > 0 && !matchesScope(norm, allowedScope) {
		return "", fmt.Errorf("%w: %s not in %v", ErrOutOfAllowedScope, norm, allowedScope)
	}
	// Resolve any existing symlink target inside workspace path and block escapes or symlinked .git/sensitive targets.
	full, err := security.SafeJoin(realWS, norm)
	if err != nil {
		return "", err
	}
	if realTarget, err := filepath.EvalSymlinks(full); err == nil {
		realRel, relErr := filepath.Rel(realWS, realTarget)
		if relErr != nil || realRel == ".." || strings.HasPrefix(filepath.ToSlash(realRel), "../") {
			return "", security.ErrPathTraversal
		}
		if isGitPath(realRel) {
			return "", ErrGitMetadataAccess
		}
		if security.IsSensitivePath(realRel) {
			return "", security.ErrSensitiveFile
		}
	}
	return norm, nil
}
