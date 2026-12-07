package execruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/attachments"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

const maxInlineToolStreamBytes = 20 * 1024

type turnArtifactCollectorKey struct{}

// TurnArtifactCollector collects artifacts registered across tool calls in a single conversation turn.
type TurnArtifactCollector struct {
	mu        sync.Mutex
	artifacts []Artifact
}

// Add appends registered artifacts to the collector.
func (c *TurnArtifactCollector) Add(items ...Artifact) {
	if c == nil || len(items) == 0 {
		return
	}
	c.mu.Lock()
	c.artifacts = append(c.artifacts, items...)
	c.mu.Unlock()
}

// List returns a copy of collected artifacts.
func (c *TurnArtifactCollector) List() []Artifact {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Artifact, len(c.artifacts))
	copy(out, c.artifacts)
	return out
}

// WithTurnArtifactCollector attaches a TurnArtifactCollector to ctx.
func WithTurnArtifactCollector(ctx context.Context, c *TurnArtifactCollector) context.Context {
	return context.WithValue(ctx, turnArtifactCollectorKey{}, c)
}

func turnArtifactCollector(ctx context.Context) *TurnArtifactCollector {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(turnArtifactCollectorKey{}).(*TurnArtifactCollector)
	return c
}

// Service coordinates workspace lifecycle, sandboxed code execution, artifact registration,
// and background cleanup.
type Service struct {
	store      *storage.Store
	workspaces *WorkspaceManager
	runner     *SandboxRunner
	artifacts  *ArtifactManager
	logger     *observability.Logger
	redactor   *security.Redactor
	cfg        *config.Config
	cfgPath    string
	cleanupInt time.Duration

	mu      sync.Mutex
	stopCh  chan struct{}
	doneCh  chan struct{}
	started bool
}

// ServiceDeps holds dependencies required to build the Execution Runtime Service.
type ServiceDeps struct {
	Config            *config.Config
	ConfigPath        string
	Store             *storage.Store
	Projects          *projects.Service
	Attachments       *attachments.Store
	Logger            *observability.Logger
	Redactor          *security.Redactor
	StorageQuotaCheck func(ctx context.Context, userID string) error
}

// NewService constructs the integrated Execution Runtime Service.
func NewService(deps ServiceDeps) (*Service, error) {
	if deps.Config == nil {
		return nil, fmt.Errorf("config is required")
	}
	if deps.Store == nil {
		return nil, fmt.Errorf("store is required")
	}
	red := deps.Redactor
	if red == nil {
		red = security.NewRedactor()
	}
	wsMgr, err := NewWorkspaceManager(WorkspaceManagerConfig{
		Store:             deps.Store,
		WorkspacesDir:     deps.Config.Storage.WorkspacesDir,
		Projects:          deps.Projects,
		Attachments:       deps.Attachments,
		MaxWorkspaceBytes: deps.Config.Execution.MaxWorkspaceBytes,
		TemporaryTTL:      time.Duration(deps.Config.Execution.TemporaryWorkspaceTTLHours) * time.Hour,
		StorageQuotaCheck: deps.StorageQuotaCheck,
	})
	if err != nil {
		return nil, err
	}
	artMgr, err := NewArtifactManager(
		deps.Store,
		deps.Config.Storage.ArtifactsDir,
		deps.Config.Execution.MaxArtifactBytes,
		deps.StorageQuotaCheck,
	)
	if err != nil {
		return nil, err
	}
	goCacheRoot := filepath.Join(deps.Config.Storage.WorkspacesDir, ".gocache")
	_ = os.MkdirAll(goCacheRoot, 0o750)

	runner := NewSandboxRunner(SandboxRunnerConfig{
		Enabled:           deps.Config.Execution.CodeExecutionEnabled(),
		SandboxRequired:   deps.Config.Sandbox.IsRequired(),
		SandboxBackend:    deps.Config.Sandbox.EffectiveBackend(deps.Config.Execution.SandboxMode),
		AllowUnisolated:   deps.Config.Execution.AllowUnisolated,
		NetworkAccess:     deps.Config.Execution.CodeExecutionNetworkAccess(),
		DockerImage:       deps.Config.Execution.DockerSandboxImage,
		DefaultTimeoutSec: deps.Config.Execution.DefaultTimeoutSeconds,
		MaxTimeoutSec:     deps.Config.Execution.MaxTimeoutSeconds,
		MaxMemoryMB:       deps.Config.Execution.CodeExecutionMaxMemoryMB(),
		MaxProcesses:      deps.Config.Execution.MaxProcesses,
		MaxOutputBytes:    deps.Config.Execution.MaxOutputBytes,
		MaxWorkspaceBytes: deps.Config.Execution.MaxWorkspaceBytes,
		DataDir:           deps.Config.Storage.DataDir,
		ConfigPath:        deps.ConfigPath,
		GoCacheRoot:       goCacheRoot,
		Redactor:          red,
	})

	cleanupMins := deps.Config.Execution.CleanupIntervalMinutes
	if cleanupMins <= 0 {
		cleanupMins = 30
	}
	return &Service{
		store:      deps.Store,
		workspaces: wsMgr,
		runner:     runner,
		artifacts:  artMgr,
		logger:     deps.Logger,
		redactor:   red,
		cfg:        deps.Config,
		cfgPath:    deps.ConfigPath,
		cleanupInt: time.Duration(cleanupMins) * time.Minute,
	}, nil
}

// Start launches the periodic cleanup loop for expired temporary workspaces.
func (s *Service) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.stopCh = make(chan struct{})
	s.doneCh = make(chan struct{})
	stopCh := s.stopCh
	doneCh := s.doneCh
	interval := s.cleanupInt
	s.mu.Unlock()

	go func() {
		defer close(doneCh)
		_, _ = s.workspaces.CleanupExpired(ctx)
		tk := time.NewTicker(interval)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case <-tk.C:
				_, _ = s.workspaces.CleanupExpired(ctx)
			}
		}
	}()
}

// Stop terminates the background cleanup loop.
func (s *Service) Stop() {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	stopCh := s.stopCh
	doneCh := s.doneCh
	s.started = false
	s.mu.Unlock()

	close(stopCh)
	<-doneCh
}

// ProbeCapabilities returns the host sandbox and language runtime capability report.
func (s *Service) ProbeCapabilities(ctx context.Context) CapabilityReport {
	return s.runner.ProbeCapabilities(ctx)
}

// CreateWorkspace creates or reuses an authorized workspace.
func (s *Service) CreateWorkspace(ctx context.Context, wsType WorkspaceType, conversationID, projectID string) (Workspace, error) {
	if !s.cfg.Execution.CodeExecutionEnabled() {
		return Workspace{}, ErrDisabled
	}
	return s.workspaces.CreateWorkspace(ctx, wsType, conversationID, projectID)
}

// GetWorkspace fetches an owned active workspace by ID.
func (s *Service) GetWorkspace(ctx context.Context, wsID string) (Workspace, error) {
	return s.workspaces.GetWorkspace(ctx, wsID)
}

// ReadFile reads a file from an authorized workspace.
func (s *Service) ReadFile(ctx context.Context, wsID, relPath string, offset, limit int) (ReadResult, error) {
	return s.workspaces.ReadFile(ctx, wsID, relPath, offset, limit)
}

// WriteFile writes a file in an authorized workspace.
func (s *Service) WriteFile(ctx context.Context, wsID, relPath, content, encoding string) (WriteResult, error) {
	if !s.cfg.Execution.CodeExecutionEnabled() {
		return WriteResult{}, ErrDisabled
	}
	return s.workspaces.WriteFile(ctx, wsID, relPath, content, encoding)
}

// SavePrototypeHTML creates a conversation workspace, writes an HTML file into it,
// registers it as a downloadable artifact, and returns the artifact URL. Used for
// quick prototypes/dashboards the user can open in a browser.
func (s *Service) SavePrototypeHTML(ctx context.Context, convID, title, html string) (map[string]any, error) {
	if !s.cfg.Execution.CodeExecutionEnabled() {
		return nil, ErrDisabled
	}
	if strings.TrimSpace(convID) == "" {
		return nil, errors.New("conversation_id is required")
	}
	if strings.TrimSpace(html) == "" {
		return nil, errors.New("html is required")
	}
	ws, err := s.CreateWorkspace(ctx, WorkspaceConversation, convID, "")
	if err != nil {
		return nil, err
	}
	before, _ := s.artifacts.SnapshotWorkspace(ws.RootPath)
	if _, err := s.WriteFile(ctx, ws.ID, "index.html", html, "utf-8"); err != nil {
		return nil, err
	}
	arts, err := s.artifacts.RegisterGeneratedArtifacts(ctx, ws, "prototype", before)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"workspace_id": ws.ID,
		"files":        []string{"index.html"},
	}
	if len(arts) > 0 {
		out["artifact_id"] = arts[0].ID
		out["download_url"] = arts[0].DownloadURL
		out["mime_type"] = arts[0].MimeType
		out["size_bytes"] = arts[0].SizeBytes
	}
	if strings.TrimSpace(title) != "" {
		out["title"] = title
	}
	return out, nil
}
func (s *Service) ListFiles(ctx context.Context, wsID, relPath string, recursive bool) ([]FileEntry, error) {
	return s.workspaces.ListFiles(ctx, wsID, relPath, recursive)
}

// CleanupExpired runs one pass removing expired temporary workspaces.
func (s *Service) CleanupExpired(ctx context.Context) (int, error) {
	return s.workspaces.CleanupExpired(ctx)
}

// DeleteWorkspace removes an owned workspace (never deletes project workspaces unless allowProject=true).
func (s *Service) DeleteWorkspace(ctx context.Context, wsID string, allowProject bool) error {
	return s.workspaces.DeleteWorkspace(ctx, wsID, allowProject)
}

// DeleteConversationResources removes workspaces and artifacts bound to a deleted conversation.
func (s *Service) DeleteConversationResources(ctx context.Context, convID string) error {
	err1 := s.artifacts.DeleteByConversation(ctx, convID)
	err2 := s.workspaces.DeleteConversationWorkspaces(ctx, convID)
	if err1 != nil {
		return err1
	}
	return err2
}

// GetArtifact fetches an artifact owned by the authenticated caller.
func (s *Service) GetArtifact(ctx context.Context, artifactID string) (Artifact, error) {
	return s.artifacts.GetArtifact(ctx, artifactID)
}

// ListConversationArtifacts returns artifacts generated in a conversation.
func (s *Service) ListConversationArtifacts(ctx context.Context, convID string) ([]Artifact, error) {
	return s.artifacts.ListByConversation(ctx, convID)
}

// BindMessageArtifacts associates generated artifacts with a persisted assistant message.
func (s *Service) BindMessageArtifacts(ctx context.Context, convID, messageID string, artifactIDs []string) error {
	return s.artifacts.BindMessage(ctx, convID, messageID, artifactIDs)
}

// ExecuteCode runs a Python, Go, or Bash program inside an authorized sandboxed workspace,
// collects bounded output, registers generated artifacts, and records metadata in SQLite.
func (s *Service) ExecuteCode(ctx context.Context, req ExecuteRequest) (ExecuteResult, error) {
	if !s.cfg.Execution.CodeExecutionEnabled() {
		return ExecuteResult{}, ErrDisabled
	}
	ws, err := s.workspaces.GetWorkspace(ctx, req.WorkspaceID)
	if err != nil {
		return ExecuteResult{}, err
	}

	execID := domain.NewID("exec")
	entrypoint := strings.TrimSpace(req.ScriptPath)
	if entrypoint == "" {
		entrypoint = "<inline>"
	}
	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.store.DB().ExecContext(ctx, `
		INSERT INTO code_executions(
			id, user_id, workspace_id, conversation_id, language, entrypoint,
			status, exit_code, duration_ms, stdout_bytes, stderr_bytes, truncated,
			sandbox_backend, error_message, created_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, 'running', -1, 0, 0, 0, 0, '', '', ?, '')`,
		execID, ws.UserID, ws.ID, ws.ConversationID, string(req.Language), entrypoint, startedAt,
	)
	if err != nil {
		return ExecuteResult{}, fmt.Errorf("record execution start: %w", err)
	}

	beforeSnap, _ := s.artifacts.SnapshotWorkspace(ws.RootPath)

	tools.EmitProgress(ctx, fmt.Sprintf("execution=%s language=%s status=running\n", execID, req.Language))
	outcome := s.runner.Run(ctx, ws, execID, req, func(chunk string) {
		tools.EmitProgress(ctx, chunk)
	})

	// If stdout or stderr exceeds concise inline tool response size, save full stream to workspace log
	// before snapshotting artifacts (or exclude from user artifacts while letting file_read access it).
	stdoutDisplay := outcome.Stdout
	stderrDisplay := outcome.Stderr
	if len(stdoutDisplay) > maxInlineToolStreamBytes {
		logRel := filepath.ToSlash(filepath.Join("logs", execID+"_stdout.log"))
		if _, wErr := s.workspaces.WriteFile(ctx, ws.ID, logRel, stdoutDisplay, "utf-8"); wErr == nil {
			stdoutDisplay = stdoutDisplay[:maxInlineToolStreamBytes] + "\n...[stdout truncated; full output saved to " + logRel + "]"
			outcome.Truncated = true
		} else {
			stdoutDisplay = stdoutDisplay[:maxInlineToolStreamBytes] + "\n...[stdout truncated]"
			outcome.Truncated = true
		}
	}
	if len(stderrDisplay) > maxInlineToolStreamBytes {
		logRel := filepath.ToSlash(filepath.Join("logs", execID+"_stderr.log"))
		if _, wErr := s.workspaces.WriteFile(ctx, ws.ID, logRel, stderrDisplay, "utf-8"); wErr == nil {
			stderrDisplay = stderrDisplay[:maxInlineToolStreamBytes] + "\n...[stderr truncated; full output saved to " + logRel + "]"
			outcome.Truncated = true
		} else {
			stderrDisplay = stderrDisplay[:maxInlineToolStreamBytes] + "\n...[stderr truncated]"
			outcome.Truncated = true
		}
	}

	artifacts, artErr := s.artifacts.RegisterGeneratedArtifacts(ctx, ws, execID, beforeSnap)
	if artErr != nil && outcome.Error == "" {
		outcome.Error = s.redactor.Redact(artErr.Error())
	}
	if collector := turnArtifactCollector(ctx); collector != nil && len(artifacts) > 0 {
		collector.Add(artifacts...)
	}

	_ = s.workspaces.recomputeSize(ctx, ws)

	finishedAt := time.Now().UTC().Format(time.RFC3339Nano)
	truncInt := 0
	if outcome.Truncated {
		truncInt = 1
	}
	_, _ = s.store.DB().ExecContext(context.WithoutCancel(ctx), `
		UPDATE code_executions
		SET status = ?, exit_code = ?, duration_ms = ?, stdout_bytes = ?, stderr_bytes = ?,
		    truncated = ?, sandbox_backend = ?, error_message = ?, finished_at = ?
		WHERE id = ? AND user_id = ?`,
		string(outcome.Status), outcome.ExitCode, outcome.DurationMS, outcome.StdoutBytes, outcome.StderrBytes,
		truncInt, outcome.SandboxBackend, outcome.Error, finishedAt, execID, ws.UserID,
	)

	s.store.RecordAudit(ctx, "execruntime", "code_execute", ws.UserID, "execution", execID, string(outcome.Status), map[string]any{
		"workspace_id":    ws.ID,
		"language":        req.Language,
		"exit_code":       outcome.ExitCode,
		"duration_ms":     outcome.DurationMS,
		"sandbox_backend": outcome.SandboxBackend,
		"artifact_count":  len(artifacts),
	})

	if artifacts == nil {
		artifacts = []Artifact{}
	}
	return ExecuteResult{
		ExecutionID:        execID,
		WorkspaceID:        ws.ID,
		Language:           req.Language,
		Status:             outcome.Status,
		ExitCode:           outcome.ExitCode,
		Stdout:             stdoutDisplay,
		Stderr:             stderrDisplay,
		Truncated:          outcome.Truncated,
		DurationMS:         outcome.DurationMS,
		SandboxBackend:     outcome.SandboxBackend,
		GeneratedArtifacts: artifacts,
		Error:              outcome.Error,
	}, nil
}
