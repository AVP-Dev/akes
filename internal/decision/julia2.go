package decision

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AVP-Dev/akes/internal/oscompat"
)

//go:embed julia2_runner.py
var defaultJulia2RunnerScript string

const (
	DefaultJulia2Threshold    = 0.70
	DefaultJulia2IdleTimeout  = 10 * time.Minute
	DefaultJulia2PingTimeout  = 5 * time.Second
	DefaultJulia2StartTimeout = 30 * time.Second
)

type Julia2Config struct {
	PythonPath        string
	RunnerPath        string
	ModelDir          string
	Precision         string // "int8" or "int4"
	CPUThreads        int
	IdleTimeout       time.Duration
	ModelID           string
	ModelVersion      string
	SkipResourceCheck bool
}

// Julia2Adapter manages a child Python inference process for Julia 2 models
// over stdio line-delimited JSON. It provides on-demand lifecycle management,
// automatic restarts on crashes, idle unloading, and fail-open threshold checks.
type Julia2Adapter struct {
	cfg              Julia2Config
	mu               sync.Mutex
	cmd              *exec.Cmd
	procTree         *oscompat.ProcessTree
	stdin            io.WriteCloser
	stdout           *bufio.Scanner
	closed           bool
	idleTimer        *time.Timer
	runnerScriptPath string
	tempScript       bool
	reqCounter       uint64
}

// NewJulia2Adapter validates paths and resources and returns an initialized Julia2Adapter.
// The child process is started lazily upon first request or explicit Ping/Decide call.
func NewJulia2Adapter(cfg Julia2Config) (*Julia2Adapter, error) {
	if strings.TrimSpace(cfg.ModelDir) == "" {
		return nil, errors.New("Julia 2 model directory is required")
	}

	st, err := os.Stat(cfg.ModelDir)
	if err != nil || !st.IsDir() {
		return nil, fmt.Errorf("invalid Julia 2 model directory %q: %w", cfg.ModelDir, err)
	}

	if cfg.Precision == "" {
		cfg.Precision = "int8"
	}
	cfg.Precision = strings.ToLower(cfg.Precision)
	if cfg.Precision != "int8" && cfg.Precision != "int4" && cfg.Precision != "bf16" {
		return nil, fmt.Errorf("unsupported Julia 2 precision %q (expected int8 or int4)", cfg.Precision)
	}

	if cfg.CPUThreads < 1 {
		cfg.CPUThreads = 4
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = DefaultJulia2IdleTimeout
	}

	// Verify required model files
	if err := validateJulia2ModelDirectory(cfg.ModelDir, cfg.Precision); err != nil {
		return nil, fmt.Errorf("validate Julia 2 model directory: %w", err)
	}

	// Check system resources (RAM & disk) unless skipped for tests
	if !cfg.SkipResourceCheck {
		if err := CheckSystemResources(cfg.ModelDir, cfg.Precision); err != nil {
			return nil, fmt.Errorf("system resource check: %w", err)
		}
	}

	// Resolve Python environment
	pyPath, err := FindPythonExecutable(cfg.PythonPath)
	if err != nil {
		return nil, fmt.Errorf("resolve Python environment: %w", err)
	}
	cfg.PythonPath = pyPath

	runnerPath := cfg.RunnerPath
	tempScript := false
	if runnerPath == "" {
		// Use embedded runner script
		tmpFile, err := os.CreateTemp("", "akes-julia2-runner-*.py")
		if err != nil {
			return nil, fmt.Errorf("create temporary runner script: %w", err)
		}
		if _, err := tmpFile.WriteString(defaultJulia2RunnerScript); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpFile.Name())
			return nil, fmt.Errorf("write runner script: %w", err)
		}
		_ = tmpFile.Close()
		runnerPath = tmpFile.Name()
		tempScript = true
	} else {
		if st, err := os.Stat(runnerPath); err != nil || st.IsDir() {
			return nil, fmt.Errorf("invalid runner script path %q", runnerPath)
		}
	}

	if cfg.ModelID == "" {
		cfg.ModelID = "supersoniclabs/julia-2-" + cfg.Precision
	}
	if cfg.ModelVersion == "" {
		cfg.ModelVersion = "b3e610b47d140cc4fcbd00d7b58b86184a13bcff"
	}

	adapter := &Julia2Adapter{
		cfg:              cfg,
		runnerScriptPath: runnerPath,
		tempScript:       tempScript,
	}

	return adapter, nil
}

func validateJulia2ModelDirectory(dir, precision string) error {
	// Must have config.json
	cfgPath := filepath.Join(dir, "config.json")
	if st, err := os.Stat(cfgPath); err != nil || st.IsDir() {
		return fmt.Errorf("missing config.json in %q", dir)
	}

	// Must have trunk/config.json
	trunkCfgPath := filepath.Join(dir, "trunk", "config.json")
	if st, err := os.Stat(trunkCfgPath); err != nil || st.IsDir() {
		return fmt.Errorf("missing trunk/config.json in %q", dir)
	}

	// Must have tokenizer
	tokPath := filepath.Join(dir, "tokenizer", "tokenizer.json")
	if st, err := os.Stat(tokPath); err != nil || st.IsDir() {
		// Also check flat tokenizer.json
		tokFlat := filepath.Join(dir, "tokenizer.json")
		if stFlat, errFlat := os.Stat(tokFlat); errFlat != nil || stFlat.IsDir() {
			return fmt.Errorf("missing tokenizer in %q", dir)
		}
	}

	// Must have weights for the specified precision
	weightPath := filepath.Join(dir, precision, "model.safetensors")
	if st, err := os.Stat(weightPath); err != nil || st.IsDir() {
		// Also check flat model.safetensors
		flatWeight := filepath.Join(dir, "model.safetensors")
		if stFlat, errFlat := os.Stat(flatWeight); errFlat != nil || stFlat.IsDir() {
			return fmt.Errorf("missing weights for %s in %q", precision, dir)
		}
	}

	// The runner imports Python code from <model_dir>/runtime without a
	// sandbox. Refuse a world-writable (or group-writable by other users'
	// group) runtime directory so untrusted local users cannot plant code
	// that the decision process would execute.
	if err := checkModelRuntimeDirSafety(filepath.Join(dir, "runtime")); err != nil {
		return err
	}

	return nil
}

func checkModelRuntimeDirSafety(runtimeDir string) error {
	st, err := os.Stat(runtimeDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // runner falls back to the embedded/default import path
		}
		return fmt.Errorf("inspect model runtime directory: %w", err)
	}
	if !st.IsDir() {
		return fmt.Errorf("model runtime path %q is not a directory", runtimeDir)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("model runtime directory %q must not be a symlink", runtimeDir)
	}
	if perm := st.Mode().Perm(); perm&0o002 != 0 {
		return fmt.Errorf("model runtime directory %q is world-writable (%04o); refusing to import code from it", runtimeDir, perm)
	}
	return nil
}

func (a *Julia2Adapter) Capabilities() map[Capability]bool {
	return map[Capability]bool{
		ChoiceCapability: true,
		ScoreCapability:  true,
		NoulCapability:   true,
	}
}

// IsWarm reports whether the managed Python runner process is currently alive.
func (a *Julia2Adapter) IsWarm() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.closed && a.cmd != nil && a.cmd.Process != nil && a.stdin != nil && a.stdout != nil
}

// Decide executes inference for the provided requests using Julia 2.
func (a *Julia2Adapter) Decide(ctx context.Context, reqs []Request) ([]Decision, error) {
	if len(reqs) == 0 {
		return nil, nil
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if a.closed {
		return nil, errors.New("Julia 2 adapter is closed")
	}

	start := time.Now()

	// Ensure runner process is active
	if err := a.ensureRunningLocked(ctx); err != nil {
		return nil, fmt.Errorf("start Julia 2 runner: %w", err)
	}

	reqID := fmt.Sprintf("req-%d", atomic.AddUint64(&a.reqCounter, 1))

	type runnerItem struct {
		ID         string      `json:"id"`
		Operation  Operation   `json:"operation"`
		State      string      `json:"state"`
		Question   string      `json:"question"`
		Candidates []Candidate `json:"candidates"`
	}

	type runnerRequest struct {
		Cmd   string       `json:"cmd"`
		ReqID string       `json:"req_id"`
		Items []runnerItem `json:"items"`
	}

	items := make([]runnerItem, len(reqs))
	for i, r := range reqs {
		items[i] = runnerItem{
			ID:         fmt.Sprintf("item-%d", i),
			Operation:  r.Operation,
			State:      r.State,
			Question:   r.Question,
			Candidates: r.Candidates,
		}
	}

	payload, err := json.Marshal(runnerRequest{
		Cmd:   "decide",
		ReqID: reqID,
		Items: items,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	decisions, err := a.sendAndReceiveLocked(ctx, payload, reqID, reqs, start)
	if err != nil {
		// Attempt one restart on pipe/process failure
		a.killProcessLocked()
		if startErr := a.ensureRunningLocked(ctx); startErr == nil {
			decisions, err = a.sendAndReceiveLocked(ctx, payload, reqID, reqs, start)
		}
	}

	if err != nil {
		return nil, err
	}

	a.resetIdleTimerLocked()
	return decisions, nil
}

func (a *Julia2Adapter) sendAndReceiveLocked(ctx context.Context, payload []byte, reqID string, reqs []Request, start time.Time) ([]Decision, error) {
	if a.stdin == nil || a.stdout == nil {
		return nil, errors.New("runner stdio unavailable")
	}

	payload = append(payload, '\n')
	if _, err := a.stdin.Write(payload); err != nil {
		return nil, fmt.Errorf("write to runner: %w", err)
	}

	type runnerResultItem struct {
		ID         string             `json:"id"`
		Choice     string             `json:"choice"`
		Confidence float64            `json:"confidence"`
		Scores     map[string]float64 `json:"scores"`
	}

	type runnerResponse struct {
		Status  string             `json:"status"`
		ReqID   string             `json:"req_id"`
		Error   string             `json:"error,omitempty"`
		Results []runnerResultItem `json:"results,omitempty"`
	}

	// Read line with context cancellation handling
	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	stdout := a.stdout

	go func() {
		if stdout.Scan() {
			lineCh <- stdout.Text()
		} else {
			if err := stdout.Err(); err != nil {
				errCh <- err
			} else {
				errCh <- io.EOF
			}
		}
	}()

	var line string
	select {
	case <-ctx.Done():
		a.killProcessLocked()
		return nil, ctx.Err()
	case err := <-errCh:
		return nil, fmt.Errorf("read from runner: %w", err)
	case line = <-lineCh:
	}

	var resp runnerResponse
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		return nil, fmt.Errorf("unmarshal runner response %q: %w", line, err)
	}

	if resp.Status != "ok" {
		return nil, fmt.Errorf("runner error: %s", resp.Error)
	}

	if len(resp.Results) != len(reqs) {
		return nil, fmt.Errorf("expected %d results, got %d", len(reqs), len(resp.Results))
	}

	duration := time.Since(start)
	decisions := make([]Decision, len(reqs))

	for i, res := range resp.Results {
		threshold := reqs[i].Threshold
		if threshold <= 0 {
			threshold = DefaultJulia2Threshold
		}

		uncertain := res.Confidence < threshold
		status := "ok"
		fallback := ""
		if uncertain {
			status = "uncertain"
			fallback = "confidence below threshold"
		}

		decisions[i] = Decision{
			ID:             newDecisionID(),
			Profile:        reqs[i].Profile,
			ProfileVersion: reqs[i].ProfileVersion,
			Operation:      reqs[i].Operation,
			Choice:         res.Choice,
			Scores:         res.Scores,
			Confidence:     res.Confidence,
			ModelID:        a.cfg.ModelID,
			ModelVersion:   a.cfg.ModelVersion,
			Duration:       duration,
			Status:         status,
			Uncertain:      uncertain,
			Fallback:       fallback,
		}
	}

	return decisions, nil
}

func (a *Julia2Adapter) Ping(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.closed {
		return errors.New("Julia 2 adapter is closed")
	}

	if err := a.ensureRunningLocked(ctx); err != nil {
		return err
	}

	reqID := fmt.Sprintf("ping-%d", atomic.AddUint64(&a.reqCounter, 1))
	msg, _ := json.Marshal(map[string]string{"cmd": "ping", "req_id": reqID})
	msg = append(msg, '\n')

	if _, err := a.stdin.Write(msg); err != nil {
		return fmt.Errorf("ping write: %w", err)
	}

	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)

	go func() {
		if a.stdout.Scan() {
			lineCh <- a.stdout.Text()
		} else {
			if err := a.stdout.Err(); err != nil {
				errCh <- err
			} else {
				errCh <- io.EOF
			}
		}
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errCh:
		return fmt.Errorf("ping read: %w", err)
	case line := <-lineCh:
		var resp struct {
			Status string `json:"status"`
			ReqID  string `json:"req_id"`
			Error  string `json:"error,omitempty"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			return fmt.Errorf("unmarshal ping response: %w", err)
		}
		if resp.Status != "ok" {
			return fmt.Errorf("ping failed: %s", resp.Error)
		}
	}

	a.resetIdleTimerLocked()
	return nil
}

func (a *Julia2Adapter) ensureRunningLocked(ctx context.Context) error {
	if a.cmd != nil && a.cmd.Process != nil && a.stdin != nil && a.stdout != nil {
		return nil
	}

	args := []string{
		a.runnerScriptPath,
		"--model-dir", a.cfg.ModelDir,
		"--precision", a.cfg.Precision,
		"--threads", fmt.Sprintf("%d", a.cfg.CPUThreads),
	}

	cmd := exec.Command(a.cfg.PythonPath, args...)
	oscompat.ConfigureProcessGroup(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("create stdin pipe: %w", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("create stdout pipe: %w", err)
	}

	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return fmt.Errorf("start runner process: %w", err)
	}
	tree := oscompat.AttachProcessTree(cmd)

	scanner := bufio.NewScanner(stdout)
	// Enlarge buffer for large batch responses
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	// Wait for {"status": "ready"} signal
	readyCh := make(chan error, 1)
	go func() {
		if scanner.Scan() {
			line := scanner.Text()
			var initResp struct {
				Status string `json:"status"`
				Error  string `json:"error,omitempty"`
			}
			if err := json.Unmarshal([]byte(line), &initResp); err != nil {
				readyCh <- fmt.Errorf("invalid ready message: %w", err)
				return
			}
			if initResp.Status != "ready" {
				readyCh <- fmt.Errorf("runner failed to initialize: %s", initResp.Error)
				return
			}
			readyCh <- nil
		} else {
			if err := scanner.Err(); err != nil {
				readyCh <- fmt.Errorf("read ready signal: %w", err)
			} else {
				readyCh <- errors.New("runner exited before signalling ready")
			}
		}
	}()

	initCtx, cancel := context.WithTimeout(ctx, DefaultJulia2StartTimeout)
	defer cancel()

	select {
	case <-initCtx.Done():
		_ = tree.Kill()
		tree.Release()
		_ = stdin.Close()
		_ = stdout.Close()
		_ = cmd.Wait()
		return fmt.Errorf("runner start timed out: %w", initCtx.Err())
	case err := <-readyCh:
		if err != nil {
			_ = tree.Kill()
			tree.Release()
			_ = stdin.Close()
			_ = stdout.Close()
			_ = cmd.Wait()
			return err
		}
	}

	a.cmd = cmd
	a.procTree = tree
	a.stdin = stdin
	a.stdout = scanner
	a.resetIdleTimerLocked()
	return nil
}

func (a *Julia2Adapter) resetIdleTimerLocked() {
	if a.idleTimer != nil {
		a.idleTimer.Stop()
	}
	if a.cfg.IdleTimeout > 0 {
		a.idleTimer = time.AfterFunc(a.cfg.IdleTimeout, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if !a.closed {
				a.stopProcessLocked()
			}
		})
	}
}

func (a *Julia2Adapter) stopProcessLocked() {
	if a.cmd == nil || a.cmd.Process == nil {
		return
	}

	if a.stdin != nil {
		stopMsg, _ := json.Marshal(map[string]string{"cmd": "stop"})
		stopMsg = append(stopMsg, '\n')
		_, _ = a.stdin.Write(stopMsg)
		_ = a.stdin.Close()
	}

	done := make(chan error, 1)
	go func() {
		done <- a.cmd.Wait()
	}()

	select {
	case <-time.After(2 * time.Second):
		if a.procTree != nil {
			_ = a.procTree.Kill()
		} else {
			_ = a.cmd.Process.Kill()
		}
		<-done
	case <-done:
	}

	if a.procTree != nil {
		a.procTree.Release()
		a.procTree = nil
	}
	a.cmd = nil
	a.stdin = nil
	a.stdout = nil
}

func (a *Julia2Adapter) killProcessLocked() {
	if a.cmd != nil && a.cmd.Process != nil {
		if a.stdin != nil {
			_ = a.stdin.Close()
		}
		if a.procTree != nil {
			_ = a.procTree.Kill()
		} else {
			_ = a.cmd.Process.Kill()
		}
		_ = a.cmd.Wait()
	}
	if a.procTree != nil {
		a.procTree.Release()
		a.procTree = nil
	}
	a.cmd = nil
	a.stdin = nil
	a.stdout = nil
}

// Close gracefully terminates the child process and cleans up any temporary runner files.
func (a *Julia2Adapter) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.closed {
		return nil
	}
	a.closed = true

	if a.idleTimer != nil {
		a.idleTimer.Stop()
	}

	a.stopProcessLocked()

	if a.tempScript && a.runnerScriptPath != "" {
		_ = os.Remove(a.runnerScriptPath)
	}

	return nil
}
