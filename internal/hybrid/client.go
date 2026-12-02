package hybrid

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/oscompat"
	"github.com/AVP-Dev/akes/internal/security"
)

// ConfirmFunc is called locally before executing writes, terminal commands, or sensitive client operations.
// Implementations MUST present clear details of req and return (true, nil) ONLY upon explicit local user approval.
type ConfirmFunc func(ctx context.Context, req CapabilityRequest) (bool, error)

// AgentConfig configures a zero-trust Hybrid Mode client bridge agent.
// Zero values disable all local capabilities and expose no filesystem roots or commands.
type AgentConfig struct {
	ServerURL       string
	BridgeToken     string
	ClientName      string
	Capabilities    CapabilitySet     // All false by default
	Roots           map[string]string // alias -> host root directory
	AllowedCommands []string          // Explicit bare binary allowlist
	ConfirmReads    bool              // Optional confirmation for reads too
	ConfirmFunc     ConfirmFunc       // Required for fs.write and cli.exec (fail-closed if nil)
	TLSConfig       *tls.Config
}

// BridgeAgent connects outbound to a remote AKES server and enforces strict client-side authorization,
// os.Root filesystem confinement, sensitive-path blocks, command inspection, and local Confirmation Gate.
type BridgeAgent struct {
	cfg         AgentConfig
	mu          sync.RWMutex
	caps        CapabilitySet
	roots       map[string]string
	allowedCmds map[string]bool
	confirmFn   ConfirmFunc
}

var blockedShellInterpreters = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ash": true, "ksh": true,
	"cmd": true, "cmd.exe": true, "powershell": true, "powershell.exe": true, "pwsh": true, "pwsh.exe": true,
}

// NewBridgeAgent validates and constructs a zero-trust local BridgeAgent.
func NewBridgeAgent(cfg AgentConfig) (*BridgeAgent, error) {
	if strings.TrimSpace(cfg.ServerURL) == "" {
		return nil, errors.New("server URL is required")
	}
	if strings.TrimSpace(cfg.BridgeToken) == "" {
		return nil, errors.New("bridge token is required")
	}
	clientName := strings.TrimSpace(cfg.ClientName)
	if clientName == "" {
		if hn, err := os.Hostname(); err == nil && hn != "" {
			clientName = hn
		} else {
			clientName = "akes-client"
		}
	}
	cfg.ClientName = clientName

	cleanRoots := make(map[string]string, len(cfg.Roots))
	for alias, dir := range cfg.Roots {
		alias = strings.TrimSpace(alias)
		dir = strings.TrimSpace(dir)
		if alias == "" || dir == "" {
			continue
		}
		absDir, err := filepath.Abs(dir)
		if err != nil {
			return nil, fmt.Errorf("resolve root %q: %w", alias, err)
		}
		if realDir, err := filepath.EvalSymlinks(absDir); err == nil {
			absDir = realDir
		}
		info, err := os.Stat(absDir)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("root %q (%s) must be an existing directory", alias, absDir)
		}
		if IsLocalSensitivePath(absDir, "") {
			return nil, fmt.Errorf("%w: cannot expose sensitive directory %s as bridge root", ErrPathDenied, absDir)
		}
		cleanRoots[alias] = absDir
	}

	allowedCmds := make(map[string]bool, len(cfg.AllowedCommands))
	for _, cmd := range cfg.AllowedCommands {
		clean := strings.TrimSpace(cmd)
		if clean == "" {
			continue
		}
		base := strings.ToLower(filepath.Base(clean))
		if strings.ContainsAny(clean, `/\`) || blockedShellInterpreters[base] {
			return nil, fmt.Errorf("%w: allowed_commands entry %q must be a bare non-shell executable name", ErrCommandDenied, cmd)
		}
		allowedCmds[clean] = true
	}

	return &BridgeAgent{
		cfg:         cfg,
		caps:        cfg.Capabilities,
		roots:       cleanRoots,
		allowedCmds: allowedCmds,
		confirmFn:   cfg.ConfirmFunc,
	}, nil
}

// SetCapabilities dynamically updates local capability toggles (e.g. from Desktop profile settings).
// Disabling a capability takes effect immediately against any incoming server requests.
func (a *BridgeAgent) SetCapabilities(c CapabilitySet) {
	a.mu.Lock()
	a.caps = c
	a.mu.Unlock()
}

// Run connects to the server WebSocket endpoint and serves capability requests until ctx is cancelled or the bridge is revoked.
func (a *BridgeAgent) Run(ctx context.Context) error {
	wsURL, err := serverToBridgeWSURL(a.cfg.ServerURL)
	if err != nil {
		return err
	}
	headers := http.Header{
		"Authorization": []string{"Bearer " + a.cfg.BridgeToken},
	}
	conn, err := DialWebSocket(ctx, wsURL, headers, a.cfg.TLSConfig)
	if err != nil {
		return err
	}
	defer conn.Close()

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	a.mu.RLock()
	caps := a.caps
	rootAliases := make([]string, 0, len(a.roots))
	for k := range a.roots {
		rootAliases = append(rootAliases, k)
	}
	sort.Strings(rootAliases)
	cmds := make([]string, 0, len(a.allowedCmds))
	for c := range a.allowedCmds {
		cmds = append(cmds, c)
	}
	sort.Strings(cmds)
	a.mu.RUnlock()

	helloBytes, _ := json.Marshal(ClientHello{
		ClientName:      a.cfg.ClientName,
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		Capabilities:    caps,
		Roots:           rootAliases,
		AllowedCommands: cmds,
	})
	if err := conn.WriteEnvelope(BridgeEnvelope{Type: "hello", Payload: helloBytes}); err != nil {
		return err
	}

	pingCtx, pingCancel := context.WithCancel(ctx)
	defer pingCancel()
	go func() {
		ticker := time.NewTicker(DefaultProtocolPing * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-pingCtx.Done():
				return
			case <-ticker.C:
				_ = conn.WriteEnvelope(BridgeEnvelope{Type: "ping"})
			}
		}
	}()

	for {
		env, err := conn.ReadEnvelope(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		switch env.Type {
		case "revoke":
			return ErrBridgeRevoked
		case "ping":
			_ = conn.WriteEnvelope(BridgeEnvelope{Type: "pong", RequestID: env.RequestID})
		case "cap_request":
			var req CapabilityRequest
			if err := json.Unmarshal(env.Payload, &req); err != nil {
				_ = sendCapResponse(conn, env.RequestID, CapabilityResponse{OK: false, Error: "invalid capability request"})
				continue
			}
			resp := a.ExecuteRequest(ctx, req)
			_ = sendCapResponse(conn, env.RequestID, resp)
		}
	}
}

// ExecuteRequest enforces all zero-trust client policies independently of the remote server.
func (a *BridgeAgent) ExecuteRequest(ctx context.Context, req CapabilityRequest) CapabilityResponse {
	switch req.Operation {
	case "fs.list":
		return a.handleFSList(ctx, req)
	case "fs.read":
		return a.handleFSRead(ctx, req)
	case "fs.write":
		return a.handleFSWrite(ctx, req)
	case "cli.exec":
		return a.handleCLIExec(ctx, req)
	default:
		return CapabilityResponse{OK: false, Error: "unsupported client operation"}
	}
}

func (a *BridgeAgent) currentCaps() CapabilitySet {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.caps
}

func (a *BridgeAgent) resolveConfinedPath(alias, relPath string, allowRootSelf bool) (rootDir string, cleanRel string, joined string, err error) {
	a.mu.RLock()
	rootDir, ok := a.roots[strings.TrimSpace(alias)]
	a.mu.RUnlock()
	if !ok {
		return "", "", "", fmt.Errorf("%w: unknown root alias %q", ErrPathDenied, alias)
	}

	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" || trimmed == "." {
		if !allowRootSelf {
			return "", "", "", fmt.Errorf("%w: relative file path is required", ErrPathDenied)
		}
		return rootDir, ".", rootDir, nil
	}
	if strings.ContainsRune(trimmed, '\x00') || filepath.VolumeName(trimmed) != "" || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return "", "", "", fmt.Errorf("%w: invalid relative path %q", ErrPathDenied, relPath)
	}
	slashClean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(trimmed)))
	if slashClean == ".." || strings.HasPrefix(slashClean, "../") {
		return "", "", "", fmt.Errorf("%w: path traversal rejected", ErrPathDenied)
	}

	joined, err = security.SafeJoin(rootDir, filepath.FromSlash(slashClean))
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrPathDenied, err)
	}
	if IsLocalSensitivePath(joined, slashClean) {
		return "", "", "", fmt.Errorf("%w: access to sensitive path %q is blocked", ErrPathDenied, slashClean)
	}
	return rootDir, slashClean, joined, nil
}

func (a *BridgeAgent) requireConfirmation(ctx context.Context, req CapabilityRequest) error {
	if a.confirmFn == nil {
		return ErrApprovalRequired
	}
	approved, err := a.confirmFn(ctx, req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrApprovalDenied, err)
	}
	if !approved {
		return ErrApprovalDenied
	}
	return nil
}

func (a *BridgeAgent) handleFSList(ctx context.Context, req CapabilityRequest) CapabilityResponse {
	if !a.currentCaps().FSRead {
		return CapabilityResponse{OK: false, Error: ErrCapabilityDisabled.Error()}
	}
	rootDir, cleanRel, joined, err := a.resolveConfinedPath(req.RootAlias, req.RelPath, true)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error(), DeniedReason: err.Error()}
	}
	if a.cfg.ConfirmReads {
		if err := a.requireConfirmation(ctx, req); err != nil {
			return CapabilityResponse{OK: false, RequiresApproval: true, Error: err.Error(), DeniedReason: err.Error()}
		}
	}

	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error()}
	}
	defer root.Close()

	targetRel := "."
	if cleanRel != "." {
		targetRel = filepath.FromSlash(cleanRel)
		info, stErr := root.Lstat(targetRel)
		if stErr != nil {
			return CapabilityResponse{OK: false, Error: stErr.Error()}
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return CapabilityResponse{OK: false, Error: "target must be a real directory inside root"}
		}
	}

	dirFile, err := root.Open(targetRel)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error()}
	}
	defer dirFile.Close()

	entries, err := dirFile.ReadDir(MaxListEntries)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error()}
	}
	type item struct {
		Name  string `json:"name"`
		IsDir bool   `json:"is_dir"`
		Size  int64  `json:"size,omitempty"`
	}
	var out []item
	for _, ent := range entries {
		name := ent.Name()
		childRel := name
		if cleanRel != "." {
			childRel = cleanRel + "/" + name
		}
		if IsLocalSensitivePath(filepath.Join(joined, name), childRel) {
			continue
		}
		var sz int64
		if info, iErr := ent.Info(); iErr == nil && !ent.IsDir() {
			sz = info.Size()
		}
		out = append(out, item{Name: name, IsDir: ent.IsDir(), Size: sz})
		if len(out) >= MaxListEntries {
			break
		}
	}
	return CapabilityResponse{OK: true, Output: map[string]any{"root_alias": req.RootAlias, "path": cleanRel, "entries": out}}
}

func (a *BridgeAgent) handleFSRead(ctx context.Context, req CapabilityRequest) CapabilityResponse {
	if !a.currentCaps().FSRead {
		return CapabilityResponse{OK: false, Error: ErrCapabilityDisabled.Error()}
	}
	rootDir, cleanRel, _, err := a.resolveConfinedPath(req.RootAlias, req.RelPath, false)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error(), DeniedReason: err.Error()}
	}
	if a.cfg.ConfirmReads {
		if err := a.requireConfirmation(ctx, req); err != nil {
			return CapabilityResponse{OK: false, RequiresApproval: true, Error: err.Error(), DeniedReason: err.Error()}
		}
	}

	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error()}
	}
	defer root.Close()

	osRel := filepath.FromSlash(cleanRel)
	info, err := root.Lstat(osRel)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error()}
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return CapabilityResponse{OK: false, Error: "path must be a non-symlink regular file"}
	}
	f, err := root.Open(osRel)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error()}
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, MaxReadBytes+1))
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error()}
	}
	truncated := len(data) > MaxReadBytes
	if truncated {
		data = data[:MaxReadBytes]
	}
	return CapabilityResponse{
		OK: true,
		Output: map[string]any{
			"root_alias": req.RootAlias,
			"path":       cleanRel,
			"content":    string(data),
			"truncated":  truncated,
		},
	}
}

func (a *BridgeAgent) handleFSWrite(ctx context.Context, req CapabilityRequest) CapabilityResponse {
	if !a.currentCaps().FSWrite {
		return CapabilityResponse{OK: false, Error: ErrCapabilityDisabled.Error()}
	}
	rootDir, cleanRel, _, err := a.resolveConfinedPath(req.RootAlias, req.RelPath, false)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error(), DeniedReason: err.Error()}
	}
	if len(req.Content) > MaxWriteBytes {
		return CapabilityResponse{OK: false, Error: fmt.Sprintf("write exceeds %d bytes", MaxWriteBytes)}
	}
	if err := a.requireConfirmation(ctx, req); err != nil {
		return CapabilityResponse{
			OK:               false,
			RequiresApproval: errors.Is(err, ErrApprovalRequired),
			Error:            err.Error(),
			DeniedReason:     err.Error(),
		}
	}

	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error()}
	}
	defer root.Close()

	osRel := filepath.FromSlash(cleanRel)
	// Reject existing symlinks inside root before creating directories or opening for write.
	if info, stErr := root.Lstat(osRel); stErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return CapabilityResponse{OK: false, Error: "refusing to write through symlink", DeniedReason: "target is a symlink"}
	}

	// Create any missing parent directories strictly inside os.Root (verifying no segment is a symlink).
	parts := strings.Split(cleanRel, "/")
	if len(parts) > 1 {
		cur := ""
		for _, p := range parts[:len(parts)-1] {
			if cur == "" {
				cur = p
			} else {
				cur += "/" + p
			}
			curOS := filepath.FromSlash(cur)
			if pInfo, pErr := root.Lstat(curOS); pErr == nil {
				if pInfo.Mode()&os.ModeSymlink != 0 || !pInfo.IsDir() {
					return CapabilityResponse{OK: false, Error: "parent path contains non-directory or symlink", DeniedReason: "parent symlink rejected"}
				}
			} else {
				_ = root.Mkdir(curOS, 0o750)
			}
		}
	}

	f, err := root.OpenFile(osRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error()}
	}
	_, wErr := f.WriteString(req.Content)
	cErr := f.Close()
	if wErr != nil || cErr != nil {
		return CapabilityResponse{OK: false, Error: "failed writing local file"}
	}
	return CapabilityResponse{
		OK: true,
		Output: map[string]any{
			"root_alias":    req.RootAlias,
			"path":          cleanRel,
			"bytes_written": len(req.Content),
		},
	}
}

func (a *BridgeAgent) handleCLIExec(ctx context.Context, req CapabilityRequest) CapabilityResponse {
	if !a.currentCaps().CLIExec {
		return CapabilityResponse{OK: false, Error: ErrCapabilityDisabled.Error()}
	}
	cmdName := strings.TrimSpace(req.Command)
	if cmdName == "" || strings.ContainsAny(cmdName, `/\`) {
		return CapabilityResponse{OK: false, Error: ErrCommandDenied.Error(), DeniedReason: "command must be a bare executable name"}
	}
	a.mu.RLock()
	allowed := a.allowedCmds[cmdName]
	a.mu.RUnlock()
	if !allowed {
		return CapabilityResponse{OK: false, Error: ErrCommandDenied.Error(), DeniedReason: fmt.Sprintf("command %q is not in client allowed_commands", cmdName)}
	}
	if inspectErr := security.InspectExecCommand(cmdName, req.Args); inspectErr != nil {
		return CapabilityResponse{OK: false, Error: inspectErr.Error(), DeniedReason: inspectErr.Error()}
	}
	for _, arg := range req.Args {
		if strings.Contains(arg, "..") || IsLocalSensitivePath(arg, arg) {
			return CapabilityResponse{OK: false, Error: ErrPathDenied.Error(), DeniedReason: "command argument references blocked or traversal path"}
		}
	}

	cwdAlias := strings.TrimSpace(req.CwdAlias)
	if cwdAlias == "" {
		cwdAlias = strings.TrimSpace(req.RootAlias)
	}
	_, _, cwdPath, err := a.resolveConfinedPath(cwdAlias, ".", true)
	if err != nil {
		return CapabilityResponse{OK: false, Error: err.Error(), DeniedReason: err.Error()}
	}

	if err := a.requireConfirmation(ctx, req); err != nil {
		return CapabilityResponse{
			OK:               false,
			RequiresApproval: errors.Is(err, ErrApprovalRequired),
			Error:            err.Error(),
			DeniedReason:     err.Error(),
		}
	}

	binPath, err := exec.LookPath(cmdName)
	if err != nil {
		return CapabilityResponse{OK: false, Error: fmt.Sprintf("executable %q not found: %v", cmdName, err)}
	}

	timeout := req.TimeoutSec
	if timeout <= 0 {
		timeout = DefaultCmdTimeout
	}
	if timeout > MaxCmdTimeout {
		timeout = MaxCmdTimeout
	}
	execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(execCtx, binPath, req.Args...)
	cmd.Dir = cwdPath
	cmd.Env = security.BuildCleanEnv(nil, nil)
	oscompat.ConfigureProcessGroup(cmd)

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &limitedWriter{buf: &outBuf, max: MaxReadBytes}
	cmd.Stderr = &limitedWriter{buf: &errBuf, max: MaxReadBytes}

	if err := cmd.Start(); err != nil {
		return CapabilityResponse{OK: false, Error: err.Error()}
	}
	tree := oscompat.AttachProcessTree(cmd)
	defer tree.Release()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-execCtx.Done():
		_ = tree.Kill()
		waitErr = <-waitCh
	}

	exitCode := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return CapabilityResponse{
		OK: waitErr == nil,
		Output: map[string]any{
			"command":   cmdName,
			"cwd_alias": cwdAlias,
			"exit_code": exitCode,
			"stdout":    outBuf.String(),
			"stderr":    errBuf.String(),
		},
		Error: func() string {
			if waitErr != nil {
				return waitErr.Error()
			}
			return ""
		}(),
	}
}

type limitedWriter struct {
	buf *bytes.Buffer
	max int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}

func sendCapResponse(conn *WSConn, requestID string, resp CapabilityResponse) error {
	payload, _ := json.Marshal(resp)
	return conn.WriteEnvelope(BridgeEnvelope{
		Type:      "cap_response",
		RequestID: requestID,
		Payload:   payload,
	})
}

func serverToBridgeWSURL(serverURL string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	switch {
	case strings.HasPrefix(s, "https://"):
		return "wss://" + strings.TrimPrefix(s, "https://") + "/api/client/bridge", nil
	case strings.HasPrefix(s, "http://"):
		return "ws://" + strings.TrimPrefix(s, "http://") + "/api/client/bridge", nil
	case strings.HasPrefix(s, "wss://"), strings.HasPrefix(s, "ws://"):
		if strings.HasSuffix(s, "/api/client/bridge") {
			return s, nil
		}
		return s + "/api/client/bridge", nil
	default:
		return "", fmt.Errorf("unsupported server URL scheme: %s", serverURL)
	}
}
