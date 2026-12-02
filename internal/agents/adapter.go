package agents

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/oscompat"
)

// Capabilities describes what a CLI agent adapter supports.
type Capabilities struct {
	NonInteractive    bool   `json:"non_interactive"`
	JSONEvents        bool   `json:"json_events"`
	SupportsModelFlag bool   `json:"supports_model_flag"`
	SupportsWorktree  bool   `json:"supports_worktree"`
	SupportsStdin     bool   `json:"supports_stdin"`
	SupportsResume    bool   `json:"supports_resume"`
	Notes             string `json:"notes,omitempty"`
	Limitations       string `json:"limitations,omitempty"`
}

// VerificationMatrix tracks factual verification evidence per executor without claiming unverified live runs.
type VerificationMatrix struct {
	Detected             bool   `json:"detected"`
	VersionVerified      bool   `json:"version_verified"`
	CapabilitiesVerified bool   `json:"capabilities_verified"`
	MockTested           bool   `json:"mock_tested"`
	LiveTested           bool   `json:"live_tested"`
	PlatformVerified     string `json:"platform_verified,omitempty"`
}

// LaunchRequest defines inputs passed to an adapter to construct a safe subprocess invocation.
type LaunchRequest struct {
	WorkspaceDir string
	Prompt       string
	Model        string
	SessionID    string
	LastMsgFile  string
}

// LaunchSpec holds the resolved binary, arguments, optional stdin, and redacted summary.
type LaunchSpec struct {
	Binary         string
	Args           []string
	Stdin          string
	WorkDir        string
	CommandSummary string
}

// HealthStatus represents the result of probing an installed CLI binary.
type HealthStatus struct {
	Name         string             `json:"name"`
	DisplayName  string             `json:"display_name"`
	AdapterType  string             `json:"adapter_type"`
	CommandPath  string             `json:"command_path,omitempty"`
	Version      string             `json:"version,omitempty"`
	Available    bool               `json:"available"`
	Capabilities Capabilities       `json:"capabilities"`
	Matrix       VerificationMatrix `json:"matrix"`
	Error        string             `json:"error,omitempty"`
	LastChecked  string             `json:"last_checked_at"`
}

func buildMatrix(avail bool, version string, capsVerified, mockTested bool) VerificationMatrix {
	plat := ""
	if avail {
		plat = runtime.GOOS + "/" + runtime.GOARCH
	}
	return VerificationMatrix{
		Detected:             avail,
		VersionVerified:      avail && strings.TrimSpace(version) != "",
		CapabilitiesVerified: capsVerified,
		MockTested:           mockTested,
		LiveTested:           false, // live paid CLI sessions require operator verification
		PlatformVerified:     plat,
	}
}

// Adapter abstracts an external CLI coding agent without shell concatenation.
type Adapter interface {
	Name() string
	DisplayName() string
	AdapterType() string
	Capabilities() Capabilities
	Detect(ctx context.Context) HealthStatus
	ValidateConfiguration() error
	BuildCommand(req LaunchRequest) (LaunchSpec, error)
}

func resolveBinaryPath(binary string) (string, error) {
	if p, err := exec.LookPath(binary); err == nil {
		return p, nil
	}
	if binary == "" || strings.ContainsAny(binary, "/\\") {
		return "", exec.ErrNotFound
	}
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".opencode", "bin"),
			filepath.Join(home, ".bun", "bin"),
			filepath.Join(home, ".cargo", "bin"),
			filepath.Join(home, "go", "bin"),
			filepath.Join(home, ".npm-global", "bin"),
		)
	}
	if runtime.GOOS == "windows" {
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			dirs = append(dirs, filepath.Join(appData, "npm"))
		}
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			dirs = append(dirs, filepath.Join(localAppData, "Programs"))
		}
	} else {
		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	}
	candidates := oscompat.ExecutableCandidates(binary)
	for _, dir := range dirs {
		for _, name := range candidates {
			cand := filepath.Join(dir, name)
			if oscompat.IsExecutableFile(cand) {
				return cand, nil
			}
		}
	}
	return "", exec.ErrNotFound
}

func probeBinary(ctx context.Context, binary string, versionArgs ...string) (path string, version string, err error) {
	p, err := resolveBinaryPath(binary)
	if err != nil {
		return "", "", err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if len(versionArgs) == 0 {
		versionArgs = []string{"--version"}
	}
	cmd := exec.CommandContext(probeCtx, p, versionArgs...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if runErr := cmd.Run(); runErr != nil {
		return p, "", fmt.Errorf("version check failed: %w", runErr)
	}
	line := strings.TrimSpace(strings.Split(out.String(), "\n")[0])
	return p, line, nil
}

func probeCapabilities(ctx context.Context, binary string, subArgs []string, requiredFlags []string) bool {
	if binary == "" || len(requiredFlags) == 0 {
		return false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := append([]string(nil), subArgs...)
	args = append(args, "--help")
	cmd := exec.CommandContext(probeCtx, binary, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil && out.Len() == 0 {
		return false
	}
	helpText := out.String()
	for _, flag := range requiredFlags {
		if !strings.Contains(helpText, flag) {
			return false
		}
	}
	return true
}

// CodexAdapter integrates OpenAI Codex CLI (`codex exec`).
type CodexAdapter struct{ Binary string }

func (a CodexAdapter) Name() string        { return "codex" }
func (a CodexAdapter) DisplayName() string { return "Codex CLI" }
func (a CodexAdapter) AdapterType() string { return "codex" }
func (a CodexAdapter) Capabilities() Capabilities {
	return Capabilities{
		NonInteractive:    true,
		JSONEvents:        true,
		SupportsModelFlag: true,
		SupportsWorktree:  true,
		SupportsStdin:     true,
		Notes:             "Uses `codex exec -C <dir> -s workspace-write --json -`",
	}
}
func (a CodexAdapter) binary() string {
	if a.Binary != "" {
		return a.Binary
	}
	return "codex"
}
func (a CodexAdapter) ValidateConfiguration() error {
	_, err := resolveBinaryPath(a.binary())
	return err
}
func (a CodexAdapter) Detect(ctx context.Context) HealthStatus {
	p, ver, err := probeBinary(ctx, a.binary(), "--version")
	avail := err == nil && p != ""
	capsOK := avail && probeCapabilities(ctx, p, []string{"exec"}, []string{"--cd", "--sandbox", "--json", "--ephemeral"})
	st := HealthStatus{
		Name:         a.Name(),
		DisplayName:  a.DisplayName(),
		AdapterType:  a.AdapterType(),
		CommandPath:  p,
		Version:      ver,
		Available:    avail,
		Capabilities: a.Capabilities(),
		Matrix:       buildMatrix(avail, ver, capsOK, true),
		LastChecked:  time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err != nil {
		st.Error = err.Error()
	}
	return st
}
func (a CodexAdapter) BuildCommand(req LaunchRequest) (LaunchSpec, error) {
	if req.WorkspaceDir == "" {
		return LaunchSpec{}, errors.New("workspace dir is required")
	}
	p, err := resolveBinaryPath(a.binary())
	if err != nil {
		return LaunchSpec{}, err
	}
	args := []string{"exec", "-C", req.WorkspaceDir, "-s", "workspace-write", "--json", "--ephemeral", "--skip-git-repo-check"}
	if req.LastMsgFile != "" {
		args = append(args, "-o", req.LastMsgFile)
	}
	if req.Model != "" {
		args = append(args, "-m", req.Model)
	}
	args = append(args, "-")
	return LaunchSpec{
		Binary:         p,
		Args:           args,
		Stdin:          req.Prompt,
		WorkDir:        req.WorkspaceDir,
		CommandSummary: "codex exec -C " + filepath.Base(req.WorkspaceDir) + " -s workspace-write --json -",
	}, nil
}

// OpenCodeAdapter integrates OpenCode CLI (`opencode run`).
type OpenCodeAdapter struct{ Binary string }

func (a OpenCodeAdapter) Name() string        { return "opencode" }
func (a OpenCodeAdapter) DisplayName() string { return "OpenCode CLI" }
func (a OpenCodeAdapter) AdapterType() string { return "opencode" }
func (a OpenCodeAdapter) Capabilities() Capabilities {
	return Capabilities{
		NonInteractive:    true,
		JSONEvents:        true,
		SupportsModelFlag: true,
		SupportsWorktree:  true,
		SupportsStdin:     false,
		Notes:             "Uses `opencode run --format json --auto`",
	}
}
func (a OpenCodeAdapter) binary() string {
	if a.Binary != "" {
		return a.Binary
	}
	return "opencode"
}
func (a OpenCodeAdapter) ValidateConfiguration() error {
	_, err := resolveBinaryPath(a.binary())
	return err
}
func (a OpenCodeAdapter) Detect(ctx context.Context) HealthStatus {
	p, ver, err := probeBinary(ctx, a.binary(), "--version")
	avail := err == nil && p != ""
	capsOK := avail && probeCapabilities(ctx, p, []string{"run"}, []string{"--format", "--auto", "--standalone"})
	st := HealthStatus{
		Name: a.Name(), DisplayName: a.DisplayName(), AdapterType: a.AdapterType(),
		CommandPath: p, Version: ver, Available: avail,
		Capabilities: a.Capabilities(), Matrix: buildMatrix(avail, ver, capsOK, true), LastChecked: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err != nil {
		st.Error = err.Error()
	}
	return st
}
func (a OpenCodeAdapter) BuildCommand(req LaunchRequest) (LaunchSpec, error) {
	p, err := resolveBinaryPath(a.binary())
	if err != nil {
		return LaunchSpec{}, err
	}
	args := []string{"run", "--format", "json", "--auto", "--standalone"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, req.Prompt)
	return LaunchSpec{
		Binary:         p,
		Args:           args,
		WorkDir:        req.WorkspaceDir,
		CommandSummary: "opencode run --format json --auto --standalone <prompt>",
	}, nil
}

// ClaudeAdapter integrates Claude Code CLI (`claude -p --output-format json --permission-mode acceptEdits`).
// Adapted from AVP-Dev/talos (commit e08b8192ce094a39531daa2447014c2609af459d, src/adapter/claude.rs).
type ClaudeAdapter struct{ Binary string }

func (a ClaudeAdapter) Name() string        { return "claude" }
func (a ClaudeAdapter) DisplayName() string { return "Claude Code CLI" }
func (a ClaudeAdapter) AdapterType() string { return "claude" }
func (a ClaudeAdapter) Capabilities() Capabilities {
	return Capabilities{
		NonInteractive:    true,
		JSONEvents:        true,
		SupportsModelFlag: true,
		SupportsWorktree:  true,
		SupportsStdin:     true,
		SupportsResume:    true,
		Notes:             "Uses `claude -p --output-format json --permission-mode acceptEdits`",
		Limitations:       "Live execution requires Anthropic subscription/API auth via CLI login or env.",
	}
}
func (a ClaudeAdapter) binary() string {
	if a.Binary != "" {
		return a.Binary
	}
	return "claude"
}
func (a ClaudeAdapter) ValidateConfiguration() error {
	_, err := resolveBinaryPath(a.binary())
	return err
}
func (a ClaudeAdapter) Detect(ctx context.Context) HealthStatus {
	p, ver, err := probeBinary(ctx, a.binary(), "--version")
	avail := err == nil && p != ""
	capsOK := avail && probeCapabilities(ctx, p, nil, []string{"--print", "--output-format", "--permission-mode", "--resume"})
	st := HealthStatus{
		Name: a.Name(), DisplayName: a.DisplayName(), AdapterType: a.AdapterType(),
		CommandPath: p, Version: ver, Available: avail,
		Capabilities: a.Capabilities(), Matrix: buildMatrix(avail, ver, capsOK, true), LastChecked: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err != nil {
		st.Error = err.Error()
	}
	return st
}
func (a ClaudeAdapter) BuildCommand(req LaunchRequest) (LaunchSpec, error) {
	p, err := resolveBinaryPath(a.binary())
	if err != nil {
		return LaunchSpec{}, err
	}
	args := []string{"-p", "--output-format", "json", "--permission-mode", "acceptEdits"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.SessionID != "" {
		args = append(args, "--resume", req.SessionID)
	}
	return LaunchSpec{
		Binary:         p,
		Args:           args,
		Stdin:          req.Prompt,
		WorkDir:        req.WorkspaceDir,
		CommandSummary: "claude -p --output-format json --permission-mode acceptEdits",
	}, nil
}

// PiAdapter integrates Pi CLI (`pi -p`).
type PiAdapter struct{ Binary string }

func (a PiAdapter) Name() string        { return "pi" }
func (a PiAdapter) DisplayName() string { return "Pi CLI" }
func (a PiAdapter) AdapterType() string { return "pi" }
func (a PiAdapter) Capabilities() Capabilities {
	return Capabilities{
		NonInteractive:    true,
		JSONEvents:        true,
		SupportsModelFlag: true,
		SupportsWorktree:  true,
		Notes:             "Uses `pi -p --mode json --no-session`",
	}
}
func (a PiAdapter) binary() string {
	if a.Binary != "" {
		return a.Binary
	}
	return "pi"
}
func (a PiAdapter) ValidateConfiguration() error {
	_, err := resolveBinaryPath(a.binary())
	return err
}
func (a PiAdapter) Detect(ctx context.Context) HealthStatus {
	p, ver, err := probeBinary(ctx, a.binary(), "--version")
	avail := err == nil && p != ""
	capsOK := avail && probeCapabilities(ctx, p, nil, []string{"--print", "--mode", "--no-session"})
	st := HealthStatus{
		Name: a.Name(), DisplayName: a.DisplayName(), AdapterType: a.AdapterType(),
		CommandPath: p, Version: ver, Available: avail,
		Capabilities: a.Capabilities(), Matrix: buildMatrix(avail, ver, capsOK, true), LastChecked: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err != nil {
		st.Error = err.Error()
	}
	return st
}
func (a PiAdapter) BuildCommand(req LaunchRequest) (LaunchSpec, error) {
	p, err := resolveBinaryPath(a.binary())
	if err != nil {
		return LaunchSpec{}, err
	}
	args := []string{"-p", "--mode", "json", "--no-session"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, req.Prompt)
	return LaunchSpec{
		Binary:         p,
		Args:           args,
		WorkDir:        req.WorkspaceDir,
		CommandSummary: "pi -p --mode json --no-session <prompt>",
	}, nil
}

// OMPAdapter integrates OMP CLI (`omp -p`).
type OMPAdapter struct{ Binary string }

func (a OMPAdapter) Name() string        { return "omp" }
func (a OMPAdapter) DisplayName() string { return "OMP CLI" }
func (a OMPAdapter) AdapterType() string { return "omp" }
func (a OMPAdapter) Capabilities() Capabilities {
	return Capabilities{
		NonInteractive:    true,
		JSONEvents:        true,
		SupportsModelFlag: true,
		SupportsWorktree:  true,
		Notes:             "Uses `omp -p --mode json --no-session --cwd <dir>`",
	}
}
func (a OMPAdapter) binary() string {
	if a.Binary != "" {
		return a.Binary
	}
	return "omp"
}
func (a OMPAdapter) ValidateConfiguration() error {
	_, err := resolveBinaryPath(a.binary())
	return err
}
func (a OMPAdapter) Detect(ctx context.Context) HealthStatus {
	p, ver, err := probeBinary(ctx, a.binary(), "--version")
	avail := err == nil && p != ""
	capsOK := avail && probeCapabilities(ctx, p, nil, []string{"--print", "--mode", "--no-session", "--cwd"})
	st := HealthStatus{
		Name: a.Name(), DisplayName: a.DisplayName(), AdapterType: a.AdapterType(),
		CommandPath: p, Version: ver, Available: avail,
		Capabilities: a.Capabilities(), Matrix: buildMatrix(avail, ver, capsOK, true), LastChecked: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err != nil {
		st.Error = err.Error()
	}
	return st
}
func (a OMPAdapter) BuildCommand(req LaunchRequest) (LaunchSpec, error) {
	p, err := resolveBinaryPath(a.binary())
	if err != nil {
		return LaunchSpec{}, err
	}
	args := []string{"-p", "--mode", "json", "--no-session", "--cwd", req.WorkspaceDir}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, req.Prompt)
	return LaunchSpec{
		Binary:         p,
		Args:           args,
		WorkDir:        req.WorkspaceDir,
		CommandSummary: "omp -p --mode json --no-session --cwd " + filepath.Base(req.WorkspaceDir) + " <prompt>",
	}, nil
}

// AGYAdapter integrates Antigravity CLI (`agy -p`).
type AGYAdapter struct{ Binary string }

func (a AGYAdapter) Name() string        { return "agy" }
func (a AGYAdapter) DisplayName() string { return "Antigravity CLI (agy)" }
func (a AGYAdapter) AdapterType() string { return "agy" }
func (a AGYAdapter) Capabilities() Capabilities {
	return Capabilities{
		NonInteractive:    true,
		JSONEvents:        true,
		SupportsModelFlag: true,
		SupportsWorktree:  true,
		Notes:             "Uses `agy -p --output-format stream-json --mode accept-edits`",
	}
}
func (a AGYAdapter) binary() string {
	if a.Binary != "" {
		return a.Binary
	}
	return "agy"
}
func (a AGYAdapter) ValidateConfiguration() error {
	_, err := resolveBinaryPath(a.binary())
	return err
}
func (a AGYAdapter) Detect(ctx context.Context) HealthStatus {
	p, ver, err := probeBinary(ctx, a.binary(), "--version")
	avail := err == nil && p != ""
	capsOK := avail && probeCapabilities(ctx, p, nil, []string{"--print", "--output-format", "--mode"})
	st := HealthStatus{
		Name: a.Name(), DisplayName: a.DisplayName(), AdapterType: a.AdapterType(),
		CommandPath: p, Version: ver, Available: avail,
		Capabilities: a.Capabilities(), Matrix: buildMatrix(avail, ver, capsOK, true), LastChecked: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err != nil {
		st.Error = err.Error()
	}
	return st
}
func (a AGYAdapter) BuildCommand(req LaunchRequest) (LaunchSpec, error) {
	p, err := resolveBinaryPath(a.binary())
	if err != nil {
		return LaunchSpec{}, err
	}
	args := []string{"-p", "--output-format", "stream-json", "--mode", "accept-edits"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, req.Prompt)
	return LaunchSpec{
		Binary:         p,
		Args:           args,
		WorkDir:        req.WorkspaceDir,
		CommandSummary: "agy -p --output-format stream-json --mode accept-edits <prompt>",
	}, nil
}

// GenericAdapter supports any configurable non-interactive CLI agent without shell interpolation.
type GenericAdapter struct {
	AgentName string
	Title     string
	Binary    string
	ArgTmpl   []string
}

func (a GenericAdapter) Name() string { return a.AgentName }
func (a GenericAdapter) DisplayName() string {
	if a.Title != "" {
		return a.Title
	}
	return a.AgentName
}
func (a GenericAdapter) AdapterType() string { return "generic" }
func (a GenericAdapter) Capabilities() Capabilities {
	return Capabilities{
		NonInteractive:    true,
		JSONEvents:        false,
		SupportsModelFlag: true,
		SupportsWorktree:  true,
		SupportsStdin:     true,
		Notes:             "Generic CLI adapter",
	}
}
func (a GenericAdapter) ValidateConfiguration() error {
	if strings.TrimSpace(a.Binary) == "" {
		return errors.New("generic agent binary is required")
	}
	_, err := resolveBinaryPath(a.Binary)
	return err
}
func (a GenericAdapter) Detect(ctx context.Context) HealthStatus {
	p, ver, err := probeBinary(ctx, a.Binary, "--version")
	if err != nil {
		// Some generic tools exit non-zero on --version; check LookPath at least.
		if lp, lpErr := resolveBinaryPath(a.Binary); lpErr == nil {
			p = lp
			err = nil
		}
	}
	avail := err == nil && p != ""
	st := HealthStatus{
		Name: a.Name(), DisplayName: a.DisplayName(), AdapterType: a.AdapterType(),
		CommandPath: p, Version: ver, Available: avail,
		Capabilities: a.Capabilities(), Matrix: buildMatrix(avail, ver, false, true), LastChecked: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err != nil {
		st.Error = err.Error()
	}
	return st
}
func (a GenericAdapter) BuildCommand(req LaunchRequest) (LaunchSpec, error) {
	p, err := resolveBinaryPath(a.Binary)
	if err != nil {
		return LaunchSpec{}, err
	}
	args := make([]string, 0, len(a.ArgTmpl))
	usedPromptArg := false
	for _, tmpl := range a.ArgTmpl {
		val := strings.ReplaceAll(tmpl, "{{workspace}}", req.WorkspaceDir)
		val = strings.ReplaceAll(val, "{{model}}", req.Model)
		if strings.Contains(val, "{{prompt}}") {
			usedPromptArg = true
			val = strings.ReplaceAll(val, "{{prompt}}", req.Prompt)
		}
		args = append(args, val)
	}
	stdin := ""
	if !usedPromptArg {
		stdin = req.Prompt
	}
	return LaunchSpec{
		Binary:         p,
		Args:           args,
		Stdin:          stdin,
		WorkDir:        req.WorkspaceDir,
		CommandSummary: filepath.Base(p) + " (generic)",
	}, nil
}
