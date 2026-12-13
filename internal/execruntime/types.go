package execruntime

import (
	"errors"

	"github.com/AVP-Dev/akes/internal/security"
)

// WorkspaceType defines the lifecycle and ownership scope of an execution workspace.
type WorkspaceType string

const (
	WorkspaceTemporary    WorkspaceType = "temporary"
	WorkspaceConversation WorkspaceType = "conversation"
	WorkspaceProject      WorkspaceType = "project"
)

// WorkspaceStatus defines the current state of an execution workspace.
type WorkspaceStatus string

const (
	WorkspaceActive  WorkspaceStatus = "active"
	WorkspaceExpired WorkspaceStatus = "expired"
	WorkspaceDeleted WorkspaceStatus = "deleted"
)

// Language identifies a supported local execution runtime.
type Language string

const (
	LangPython Language = "python"
	LangGo     Language = "go"
	LangBash   Language = "bash"
)

// ExecutionStatus captures the outcome of a code execution run.
type ExecutionStatus string

const (
	ExecRunning   ExecutionStatus = "running"
	ExecCompleted ExecutionStatus = "completed"
	ExecFailed    ExecutionStatus = "failed"
	ExecTimedOut  ExecutionStatus = "timed_out"
	ExecCancelled ExecutionStatus = "cancelled"
	ExecBlocked   ExecutionStatus = "blocked"
)

var (
	ErrDisabled             = errors.New("local code execution is disabled")
	ErrWorkspaceNotFound    = errors.New("workspace not found")
	ErrWorkspaceInactive    = errors.New("workspace is expired or deleted")
	ErrWorkspaceSizeLimit   = errors.New("workspace size limit exceeded")
	ErrMemoryLimit          = errors.New("memory limit exceeded")
	ErrProcessLimit         = errors.New("process limit exceeded")
	ErrArtifactSizeLimit    = errors.New("artifact size limit exceeded")
	ErrArtifactNotFound     = errors.New("artifact not found")
	ErrUnsupportedLanguage  = errors.New("unsupported execution language")
	ErrRuntimeUnavailable   = errors.New("requested language runtime is not available on this host")
	ErrSandboxBlocked       = errors.New("sandbox isolation is required but unavailable on this host")
	ErrSensitiveAccess      = security.ErrSensitiveFile
	ErrInvalidWorkspaceType = errors.New("invalid workspace type")
)

// Workspace represents an isolated filesystem workspace tracked in SQLite.
type Workspace struct {
	ID             string          `json:"workspace_id"`
	UserID         string          `json:"-"`
	Type           WorkspaceType   `json:"workspace_type"`
	Status         WorkspaceStatus `json:"workspace_status"`
	ConversationID string          `json:"conversation_id,omitempty"`
	ProjectID      string          `json:"project_id,omitempty"`
	RootPath       string          `json:"-"` // never exposed in tool responses by default
	SizeBytes      int64           `json:"size_bytes"`
	StagedFiles    []string        `json:"staged_files,omitempty"`
	CreatedAt      string          `json:"created_at"`
	UpdatedAt      string          `json:"updated_at"`
	ExpiresAt      string          `json:"expires_at,omitempty"`
}

// FileEntry describes a file or directory inside a workspace.
type FileEntry struct {
	Path      string `json:"path"`
	IsDir     bool   `json:"is_dir"`
	SizeBytes int64  `json:"size_bytes"`
	ModTime   string `json:"mod_time"`
}

// Artifact represents a generated file registered by the Artifact Manager.
type Artifact struct {
	ID             string `json:"artifact_id"`
	UserID         string `json:"-"`
	WorkspaceID    string `json:"workspace_id"`
	ExecutionID    string `json:"execution_id"`
	ConversationID string `json:"conversation_id,omitempty"`
	MessageID      string `json:"message_id,omitempty"`
	Filename       string `json:"filename"`
	SafeName       string `json:"safe_name"`
	RelPath        string `json:"rel_path"`
	MimeType       string `json:"mime_type"`
	SizeBytes      int64  `json:"size_bytes"`
	SHA256         string `json:"sha256"`
	StoragePath    string `json:"-"`
	DownloadURL    string `json:"download_url"`
	IsImage        bool   `json:"is_image,omitempty"`
	CreatedAt      string `json:"created_at"`
}

// ExecuteRequest specifies a local code execution invocation.
type ExecuteRequest struct {
	WorkspaceID    string
	Language       Language
	Code           string
	ScriptPath     string
	TimeoutSeconds int
	Arguments      []string
}

// ExecuteResult contains the bounded outcome and generated artifacts of code_execute.
type ExecuteResult struct {
	ExecutionID        string          `json:"execution_id"`
	WorkspaceID        string          `json:"workspace_id"`
	Language           Language        `json:"language"`
	Status             ExecutionStatus `json:"status"`
	ExitCode           int             `json:"exit_code"`
	Stdout             string          `json:"stdout"`
	Stderr             string          `json:"stderr"`
	Truncated          bool            `json:"truncated,omitempty"`
	DurationMS         int64           `json:"duration_ms"`
	SandboxBackend     string          `json:"sandbox_backend"`
	GeneratedArtifacts []Artifact      `json:"generated_artifacts"`
	Error              string          `json:"error,omitempty"`
}

// RuntimeCapability describes availability of a language runtime on the current host.
type RuntimeCapability struct {
	Available bool   `json:"available"`
	Binary    string `json:"binary,omitempty"`
	Version   string `json:"version,omitempty"`
	Error     string `json:"error,omitempty"`
}

// CapabilityReport describes host sandbox and language runtime readiness.
type CapabilityReport struct {
	ExecutionEnabled   bool                           `json:"execution_enabled"`
	ExecutionAvailable bool                           `json:"execution_available"`
	HostOS             string                         `json:"host_os"`
	HostArch           string                         `json:"host_arch"`
	SandboxRequired    bool                           `json:"sandbox_required"`
	SandboxRequested   string                         `json:"sandbox_requested"`
	SandboxBackend     string                         `json:"sandbox_backend"`
	SandboxVerified    bool                           `json:"sandbox_verified"`
	SandboxError       string                         `json:"sandbox_error,omitempty"`
	CgroupBackend      string                         `json:"cgroup_backend,omitempty"`
	NetworkAccess      bool                           `json:"network_access"`
	Languages          map[Language]RuntimeCapability `json:"languages"`
}
