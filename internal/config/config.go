package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "time/tzdata"

	"gopkg.in/yaml.v3"
)

// loadLocation loads an IANA zone using the embedded tzdata (ADR-039).
func loadLocation(name string) (*time.Location, error) {
	return time.LoadLocation(name)
}

// Config holds the full AKES runtime configuration loaded from YAML and env vars.
type Config struct {
	Server    ServerConfig          `yaml:"server"`
	Auth      AuthConfig            `yaml:"auth"`
	Storage   StorageConfig         `yaml:"storage"`
	LLM       LLMConfig             `yaml:"llm"`
	Decision  DecisionConfig        `yaml:"decision"`
	ASR       ASRConfig             `yaml:"asr"`
	GitHub    GitHubConfig          `yaml:"github"`
	Execution ExecutionConfig       `yaml:"execution"`
	Sandbox   SandboxConfig         `yaml:"sandbox"`
	Policy    PolicyConfig          `yaml:"policy"`
	UI        UIConfig              `yaml:"ui"`
	MCP       MCPConfig             `yaml:"mcp"`
	Telegram  TelegramGatewayConfig `yaml:"telegram"`
}

// SandboxConfig configures fail-closed OS/container sandbox defaults for local code execution.
type SandboxConfig struct {
	Required *bool  `yaml:"required,omitempty"`
	Backend  string `yaml:"backend,omitempty"` // "auto", "bwrap", "sandbox-exec", "docker", "none"
}

// IsRequired returns whether OS/container sandboxing is mandatory (default true).
func (s SandboxConfig) IsRequired() bool {
	if s.Required == nil {
		return true
	}
	return *s.Required
}

// EffectiveBackend returns the configured sandbox backend, falling back to execution.sandbox_mode.
func (s SandboxConfig) EffectiveBackend(executionSandboxMode string) string {
	b := strings.ToLower(strings.TrimSpace(s.Backend))
	if b != "" && b != "auto" {
		return b
	}
	if m := strings.ToLower(strings.TrimSpace(executionSandboxMode)); m != "" {
		return m
	}
	return "auto"
}

// DecisionConfig configures the optional local and cloud semantic decision runtimes.
type DecisionConfig struct {
	Enabled           bool   `yaml:"enabled"`
	ModelID           string `yaml:"model_id,omitempty"`
	ModelVersion      string `yaml:"model_version,omitempty"`
	RuntimePath       string `yaml:"runtime_path,omitempty"`
	ModelPath         string `yaml:"model_path,omitempty"`
	TokenizerPath     string `yaml:"tokenizer_path,omitempty"`
	RuntimeAPIVersion uint32 `yaml:"runtime_api_version,omitempty"`
	CPUThreads        int    `yaml:"cpu_threads,omitempty"`
	TimeoutMillis     int    `yaml:"timeout_ms,omitempty"`
	Mode              string `yaml:"mode,omitempty"` // local_only, cloud_only, local_first, cloud_first
}

type MCPConfig struct {
	Servers []MCPServerConfig `yaml:"servers"`
}

type MCPServerConfig struct {
	Name              string            `yaml:"name"`
	URL               string            `yaml:"url,omitempty"`
	Command           string            `yaml:"command,omitempty"`
	Args              []string          `yaml:"args,omitempty"`
	Env               map[string]string `yaml:"env,omitempty"`
	Headers           map[string]string `yaml:"headers,omitempty"`
	ReadOnlyTools     []string          `yaml:"read_only_tools,omitempty"`
	AllowLocalNetwork bool              `yaml:"allow_local_network,omitempty"`
	TimeoutSeconds    int               `yaml:"timeout_seconds,omitempty"`
}

type TelegramGatewayConfig struct {
	Enabled          bool             `yaml:"enabled"`
	BotToken         string           `yaml:"bot_token,omitempty"`
	BotTokenEnv      string           `yaml:"bot_token_env,omitempty"`
	BaseURL          string           `yaml:"base_url,omitempty"`
	AllowedChatUsers map[int64]string `yaml:"allowed_chat_users,omitempty"`
}

// PolicyConfig configures managed autonomy boundaries and execution mode.
type PolicyConfig struct {
	Mode              string   `yaml:"mode,omitempty"` // safe, autonomous, unrestricted
	TrustedRoots      []string `yaml:"trusted_roots,omitempty"`
	DeniedRoots       []string `yaml:"denied_roots,omitempty"`
	AllowUnrestricted *bool    `yaml:"allow_unrestricted,omitempty"`
}

func (c PolicyConfig) EffectiveMode() string {
	switch strings.ToLower(strings.TrimSpace(c.Mode)) {
	case "safe":
		return "safe"
	case "unrestricted":
		return "unrestricted"
	default:
		return "autonomous"
	}
}

func (c PolicyConfig) UnrestrictedEnabled() bool {
	if c.AllowUnrestricted == nil {
		return true
	}
	return *c.AllowUnrestricted
}

type ServerConfig struct {
	ListenAddr          string `yaml:"listen_addr"`
	BaseURL             string `yaml:"base_url"`
	TrustProxy          bool   `yaml:"trust_proxy"`
	CookieSecure        string `yaml:"cookie_secure"` // "auto", "true", "false"
	SessionTTL          int    `yaml:"session_ttl_hours"`
	RuntimeMode         string `yaml:"-"` // runtime-only: "server" or "desktop"
	DesktopHandoffToken string `yaml:"-"` // runtime-only: never serialized to config files
}

type AuthConfig struct {
	Username       string `yaml:"username"`
	PasswordHash   string `yaml:"password_hash"`
	SessionSecret  string `yaml:"session_secret"`
	MaxLoginTries  int    `yaml:"max_login_attempts"`
	LockoutSeconds int    `yaml:"lockout_seconds"`
}

type StorageConfig struct {
	DataDir                string `yaml:"data_dir"`
	DBPath                 string `yaml:"db_path"`
	AttachmentsDir         string `yaml:"attachments_dir"`
	RepositoriesDir        string `yaml:"repositories_dir"`
	WorkspacesDir          string `yaml:"workspaces_dir"`
	ArtifactsDir           string `yaml:"artifacts_dir"`
	LogsDir                string `yaml:"logs_dir"`
	BackupsDir             string `yaml:"backups_dir"`
	MaxAttachmentBytes     int64  `yaml:"max_attachment_bytes"`
	MaxToolOutputBytes     int    `yaml:"max_tool_output_bytes"`
	MaxStorageBytes        int64  `yaml:"max_storage_bytes"`
	LogMaxBytes            int64  `yaml:"log_max_bytes"`
	LogKeepFiles           int    `yaml:"log_keep_files"`
	WorkspaceRetentionDays int    `yaml:"workspace_retention_days"`
}

type LLMProfile struct {
	Name                  string   `yaml:"name"`
	Provider              string   `yaml:"provider"` // "openai-compatible"
	BaseURL               string   `yaml:"base_url"`
	APIKey                string   `yaml:"api_key,omitempty"` // discouraged in YAML; prefer APIKeyEnv
	APIKeyEnv             string   `yaml:"api_key_env"`
	ModelID               string   `yaml:"model_id"`
	ContextLimit          int      `yaml:"context_limit"`
	MaxOutputTokens       int      `yaml:"max_output_tokens"`
	Temperature           float64  `yaml:"temperature"`
	UseTemperature        bool     `yaml:"use_temperature"`
	TimeoutSeconds        int      `yaml:"timeout_seconds"`
	SupportsTools         bool     `yaml:"supports_tools"`
	SupportsVision        bool     `yaml:"supports_vision"`
	SupportsStream        bool     `yaml:"supports_streaming"`
	IsPaid                bool     `yaml:"is_paid"`
	AllowPrivateNetwork   bool     `yaml:"allow_private_network,omitempty"`
	EnforceLocalAllowlist bool     `yaml:"-"`
	AllowedLocalEndpoints []string `yaml:"-"`
}

type LLMConfig struct {
	Chat                  LLMProfile  `yaml:"chat"`
	Vision                *LLMProfile `yaml:"vision,omitempty"`
	Memory                *LLMProfile `yaml:"memory,omitempty"`
	AllowPaidAutoFallback bool        `yaml:"allow_paid_auto_fallback"`
	NVIDIARPM             int         `yaml:"nvidia_rpm"`
	NVIDIAConcurrency     int         `yaml:"nvidia_concurrency"`
}

type ASRConfig struct {
	Enabled               bool     `yaml:"enabled"`
	Provider              string   `yaml:"provider"` // "openai-compatible"
	BaseURL               string   `yaml:"base_url"`
	APIKey                string   `yaml:"api_key,omitempty"`
	APIKeyEnv             string   `yaml:"api_key_env"`
	ModelID               string   `yaml:"model_id"`
	Language              string   `yaml:"language"`
	TimeoutSeconds        int      `yaml:"timeout_seconds"`
	AllowPrivateNetwork   bool     `yaml:"allow_private_network,omitempty"`
	EnforceLocalAllowlist bool     `yaml:"-"`
	AllowedLocalEndpoints []string `yaml:"-"`
}

type GitHubConfig struct {
	APIBaseURL        string `yaml:"api_base_url"`
	Token             string `yaml:"token,omitempty"`
	TokenEnv          string `yaml:"token_env"`
	DefaultVisibility string `yaml:"default_visibility"` // "private" or "public"
	// GitHub App / OAuth app registration (user-provided after registration).
	OAuthBaseURL    string `yaml:"oauth_base_url,omitempty"`    // default https://github.com
	ClientID        string `yaml:"client_id,omitempty"`         // GitHub App client ID (web flow)
	ClientSecret    string `yaml:"client_secret,omitempty"`     // web flow only; never for device flow
	ClientSecretEnv string `yaml:"client_secret_env,omitempty"` // env name holding the client secret
	DeviceClientID  string `yaml:"device_client_id,omitempty"`  // device-flow client ID (no secret)
}

type ExecutionConfig struct {
	Enabled                    *bool             `yaml:"enabled,omitempty"`
	DefaultTimeoutSeconds      int               `yaml:"default_timeout_seconds"`
	MaxTimeoutSeconds          int               `yaml:"max_timeout_seconds"`
	CodeMaxMemoryMB            int               `yaml:"code_max_memory_mb,omitempty"`
	MaxProcesses               int               `yaml:"max_processes"`
	MaxOutputBytes             int               `yaml:"max_output_bytes"`
	MaxWorkspaceBytes          int64             `yaml:"max_workspace_bytes"`
	MaxArtifactBytes           int64             `yaml:"max_artifact_bytes"`
	NetworkAccess              *bool             `yaml:"network_access,omitempty"`
	TemporaryWorkspaceTTLHours int               `yaml:"temporary_workspace_ttl_hours"`
	CleanupIntervalMinutes     int               `yaml:"cleanup_interval_minutes"`
	MaxConcurrentTasks         int               `yaml:"max_concurrent_tasks"`
	TaskTimeoutSeconds         int               `yaml:"task_timeout_seconds"`
	MaxAgentLoopIterations     int               `yaml:"max_agent_loop_iterations"`
	LoopTimeoutSeconds         int               `yaml:"loop_timeout_seconds"`
	DefaultExecutor            string            `yaml:"default_executor"` // "auto", "native", or CLI adapter name
	MaxNativeIterations        int               `yaml:"max_native_iterations"`
	DefaultMaxCorrections      int               `yaml:"default_max_corrections"`
	MaxLLMCallsPerTask         int               `yaml:"max_llm_calls_per_task"`
	MaxTokensPerTask           int               `yaml:"max_tokens_per_task"`
	SandboxMode                string            `yaml:"sandbox_mode"`         // "auto", "bwrap", "sandbox-exec", "docker", "none"
	TerminalAccessMode         string            `yaml:"terminal_access_mode"` // "disabled", "read-only" (default), "full-access"
	AllowUnisolated            bool              `yaml:"allow_unisolated"`
	AllowNetworkInSandbox      bool              `yaml:"allow_network_in_sandbox"`
	DockerSandboxImage         string            `yaml:"docker_sandbox_image"`
	MaxMemoryMB                int               `yaml:"max_memory_mb"`
	AllowedEnvVars             []string          `yaml:"allowed_env_vars"`
	AllowedLocalEndpoints      []string          `yaml:"allowed_local_endpoints,omitempty"`
	AllowedProjectRoots        []string          `yaml:"allowed_project_roots,omitempty"`
	GenericAgents              map[string]string `yaml:"generic_agents,omitempty"`
}

// CodeExecutionEnabled reports whether native local code execution is enabled (default true).
func (e ExecutionConfig) CodeExecutionEnabled() bool {
	if e.Enabled == nil {
		return true
	}
	return *e.Enabled
}

// CodeExecutionNetworkAccess reports whether sandboxed code execution may access the network (default false).
func (e ExecutionConfig) CodeExecutionNetworkAccess() bool {
	if e.NetworkAccess != nil {
		return *e.NetworkAccess
	}
	return e.AllowNetworkInSandbox
}

// CodeExecutionMaxMemoryMB returns the memory limit in MiB for sandboxed code execution.
func (e ExecutionConfig) CodeExecutionMaxMemoryMB() int {
	if e.CodeMaxMemoryMB > 0 && e.CodeMaxMemoryMB != 512 {
		return e.CodeMaxMemoryMB
	}
	if e.MaxMemoryMB > 0 && e.MaxMemoryMB != 2048 {
		return e.MaxMemoryMB
	}
	if e.CodeMaxMemoryMB > 0 {
		return e.CodeMaxMemoryMB
	}
	return 512
}

type UIConfig struct {
	AppName         string `yaml:"app_name"`
	DefaultLanguage string `yaml:"default_language"` // "ru" or "en"
	DefaultTheme    string `yaml:"default_theme"`    // "dark" or "light"
	// Timezone is an IANA name (e.g. "Europe/Moscow") used to interpret
	// wall-clock schedules and display dates (ADR-039). Empty inherits the
	// host local zone; stored timestamps always remain UTC instants.
	Timezone    string `yaml:"timezone,omitempty"`
	TimezoneSet bool   `yaml:"-"` // runtime-only: ui.timezone was explicitly provided (YAML/env/runtime override)
}

// Default returns a safe, ready-to-customize configuration.
func Default() *Config {
	boolTrue := true
	boolFalse := false
	return &Config{
		Server: ServerConfig{
			ListenAddr:   "127.0.0.1:8080",
			CookieSecure: "auto",
			SessionTTL:   720,
		},
		Auth: AuthConfig{
			Username:       "admin",
			MaxLoginTries:  5,
			LockoutSeconds: 300,
		},
		Storage: StorageConfig{
			DataDir:                "./data",
			MaxAttachmentBytes:     25 * 1024 * 1024,
			MaxToolOutputBytes:     64 * 1024,
			MaxStorageBytes:        10 * 1024 * 1024 * 1024,
			LogMaxBytes:            10 * 1024 * 1024,
			LogKeepFiles:           5,
			WorkspaceRetentionDays: 7,
		},
		LLM: LLMConfig{
			NVIDIARPM: 12, NVIDIAConcurrency: 1,
			Chat: LLMProfile{
				ContextLimit:    32768,
				MaxOutputTokens: 4096,
				UseTemperature:  false,
				TimeoutSeconds:  120,
			},
		},
		Decision: DecisionConfig{
			CPUThreads:    4,
			TimeoutMillis: 8000,
		},
		ASR: ASRConfig{
			Enabled:        false,
			Provider:       "openai-compatible",
			BaseURL:        "https://api.openai.com/v1",
			APIKeyEnv:      "ASR_API_KEY",
			ModelID:        "whisper-1",
			Language:       "",
			TimeoutSeconds: 60,
		},
		GitHub: GitHubConfig{
			APIBaseURL:        "https://api.github.com",
			TokenEnv:          "GITHUB_TOKEN",
			DefaultVisibility: "private",
		},
		Execution: ExecutionConfig{
			Enabled:                    &boolTrue,
			DefaultTimeoutSeconds:      30,
			MaxTimeoutSeconds:          300,
			CodeMaxMemoryMB:            512,
			MaxProcesses:               32,
			MaxOutputBytes:             1048576,
			MaxWorkspaceBytes:          104857600,
			MaxArtifactBytes:           26214400,
			NetworkAccess:              &boolFalse,
			TemporaryWorkspaceTTLHours: 24,
			CleanupIntervalMinutes:     30,
			MaxConcurrentTasks:         1,
			TaskTimeoutSeconds:         900,
			MaxAgentLoopIterations:     0,
			LoopTimeoutSeconds:         420,
			DefaultExecutor:            "auto",
			MaxNativeIterations:        20,
			DefaultMaxCorrections:      3,
			SandboxMode:                "auto",
			TerminalAccessMode:         "read-only",
			AllowUnisolated:            false,
			AllowNetworkInSandbox:      false,
			DockerSandboxImage:         "alpine:3.20",
			MaxMemoryMB:                2048,
			AllowedEnvVars:             []string{"PATH", "HOME", "LANG", "LC_ALL", "TERM", "TMPDIR"},
		},
		Sandbox: SandboxConfig{
			Required: &boolTrue,
			Backend:  "auto",
		},
		Policy: PolicyConfig{
			Mode:         "autonomous",
			TrustedRoots: []string{"~"},
		},
		UI: UIConfig{
			AppName:         "AKES",
			DefaultLanguage: "ru",
			DefaultTheme:    "dark",
		},
	}
}

// Load reads YAML config from path (if non-empty and exists), applies persisted runtime overrides,
// applies env overrides, and fills defaults.
func Load(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("read config %s: %w", path, err)
			}
		} else {
			if err := yaml.Unmarshal(data, cfg); err != nil {
				return nil, fmt.Errorf("parse config %s: %w", path, err)
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("AKES_DATA_DIR")); v != "" {
		cfg.Storage.DataDir = v
	}
	if strings.TrimSpace(cfg.UI.Timezone) != "" {
		cfg.UI.TimezoneSet = true
	}
	cfg.ResolveStoragePaths()
	cfg.loadRuntimeOverrides()
	cfg.applyEnvOverrides()
	cfg.ResolveStoragePaths()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// RuntimeProfileOverrides stores partial profile overrides without clobbering omitted booleans.
type RuntimeProfileOverrides struct {
	BaseURL         string `yaml:"base_url,omitempty"`
	ModelID         string `yaml:"model_id,omitempty"`
	APIKeyEnv       string `yaml:"api_key_env,omitempty"`
	ContextLimit    int    `yaml:"context_limit,omitempty"`
	MaxOutputTokens int    `yaml:"max_output_tokens,omitempty"`
	SupportsTools   *bool  `yaml:"supports_tools,omitempty"`
	SupportsVision  *bool  `yaml:"supports_vision,omitempty"`
	SupportsStream  *bool  `yaml:"supports_streaming,omitempty"`
}

// RuntimeLLMOverrides stores partial LLM overrides.
type RuntimeLLMOverrides struct {
	Chat RuntimeProfileOverrides `yaml:"chat"`
}

// RuntimeASROverrides stores partial ASR overrides.
type RuntimeASROverrides struct {
	Enabled   *bool  `yaml:"enabled,omitempty"`
	BaseURL   string `yaml:"base_url,omitempty"`
	ModelID   string `yaml:"model_id,omitempty"`
	APIKeyEnv string `yaml:"api_key_env,omitempty"`
}

// RuntimeOverrides stores UI-updated non-secret settings across restarts without touching auth or env secrets.
type RuntimeOverrides struct {
	LLM                   RuntimeLLMOverrides      `yaml:"llm"`
	ASR                   RuntimeASROverrides      `yaml:"asr"`
	Decision              RuntimeDecisionOverrides `yaml:"decision"`
	GitHubTokenEnv        string                   `yaml:"github_token_env,omitempty"`
	DefaultExecutor       string                   `yaml:"default_executor,omitempty"`
	SandboxMode           string                   `yaml:"sandbox_mode,omitempty"`
	AllowUnisolated       *bool                    `yaml:"allow_unisolated,omitempty"`
	AllowNetworkInSandbox *bool                    `yaml:"allow_network_in_sandbox,omitempty"`
	LoopTimeoutSeconds    int                      `yaml:"loop_timeout_seconds,omitempty"`
	Timezone              string                   `yaml:"timezone,omitempty"`
	TimezoneSet           bool                     `yaml:"timezone_set,omitempty"`
	Policy                *RuntimePolicyOverrides  `yaml:"policy,omitempty"`
}

// RuntimePolicyOverrides persists UI-edited managed-autonomy policy settings.
type RuntimePolicyOverrides struct {
	Mode              string   `yaml:"mode,omitempty"`
	TrustedRoots      []string `yaml:"trusted_roots,omitempty"`
	DeniedRoots       []string `yaml:"denied_roots,omitempty"`
	AllowUnrestricted *bool    `yaml:"allow_unrestricted,omitempty"`
}

type RuntimeDecisionOverrides struct {
	Enabled           *bool  `yaml:"enabled,omitempty"`
	ModelID           string `yaml:"model_id,omitempty"`
	ModelVersion      string `yaml:"model_version,omitempty"`
	RuntimePath       string `yaml:"runtime_path,omitempty"`
	ModelPath         string `yaml:"model_path,omitempty"`
	TokenizerPath     string `yaml:"tokenizer_path,omitempty"`
	RuntimeAPIVersion uint32 `yaml:"runtime_api_version,omitempty"`
	CPUThreads        int    `yaml:"cpu_threads,omitempty"`
	TimeoutMillis     int    `yaml:"timeout_ms,omitempty"`
	Mode              string `yaml:"mode,omitempty"`
}

func (c *Config) runtimeOverridesPath() string {
	if c.Storage.DataDir == "" {
		return ""
	}
	return filepath.Join(c.Storage.DataDir, "akes.runtime.yaml")
}

func (c *Config) loadRuntimeOverrides() {
	p := c.runtimeOverridesPath()
	if p == "" {
		return
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var rt RuntimeOverrides
	if err := yaml.Unmarshal(data, &rt); err != nil {
		return
	}
	if rt.LLM.Chat.BaseURL != "" {
		c.LLM.Chat.BaseURL = rt.LLM.Chat.BaseURL
	}
	if rt.LLM.Chat.ModelID != "" {
		c.LLM.Chat.ModelID = rt.LLM.Chat.ModelID
	}
	if rt.LLM.Chat.APIKeyEnv != "" {
		c.LLM.Chat.APIKeyEnv = rt.LLM.Chat.APIKeyEnv
	}
	if rt.LLM.Chat.ContextLimit > 0 {
		c.LLM.Chat.ContextLimit = rt.LLM.Chat.ContextLimit
	}
	if rt.LLM.Chat.MaxOutputTokens > 0 {
		c.LLM.Chat.MaxOutputTokens = rt.LLM.Chat.MaxOutputTokens
	}
	if rt.LLM.Chat.SupportsTools != nil {
		c.LLM.Chat.SupportsTools = *rt.LLM.Chat.SupportsTools
	}
	if rt.LLM.Chat.SupportsVision != nil {
		c.LLM.Chat.SupportsVision = *rt.LLM.Chat.SupportsVision
	}
	if rt.LLM.Chat.SupportsStream != nil {
		c.LLM.Chat.SupportsStream = *rt.LLM.Chat.SupportsStream
	}
	if rt.ASR.Enabled != nil {
		c.ASR.Enabled = *rt.ASR.Enabled
	}
	if rt.ASR.BaseURL != "" {
		c.ASR.BaseURL = rt.ASR.BaseURL
	}
	if rt.ASR.ModelID != "" {
		c.ASR.ModelID = rt.ASR.ModelID
	}
	if rt.ASR.APIKeyEnv != "" {
		c.ASR.APIKeyEnv = rt.ASR.APIKeyEnv
	}
	if rt.Decision.Enabled != nil {
		c.Decision.Enabled = *rt.Decision.Enabled
	}
	if rt.Decision.ModelID != "" {
		c.Decision.ModelID = rt.Decision.ModelID
	}
	if rt.Decision.ModelVersion != "" {
		c.Decision.ModelVersion = rt.Decision.ModelVersion
	}
	if rt.Decision.RuntimePath != "" {
		c.Decision.RuntimePath = rt.Decision.RuntimePath
	}
	if rt.Decision.ModelPath != "" {
		c.Decision.ModelPath = rt.Decision.ModelPath
	}
	if rt.Decision.TokenizerPath != "" {
		c.Decision.TokenizerPath = rt.Decision.TokenizerPath
	}
	if rt.Decision.RuntimeAPIVersion > 0 {
		c.Decision.RuntimeAPIVersion = rt.Decision.RuntimeAPIVersion
	}
	if rt.Decision.CPUThreads > 0 {
		c.Decision.CPUThreads = rt.Decision.CPUThreads
	}
	if rt.Decision.TimeoutMillis > 0 {
		c.Decision.TimeoutMillis = rt.Decision.TimeoutMillis
	}
	if rt.Decision.Mode != "" {
		c.Decision.Mode = rt.Decision.Mode
	}
	if rt.GitHubTokenEnv != "" {
		c.GitHub.TokenEnv = rt.GitHubTokenEnv
	}
	if rt.DefaultExecutor != "" {
		c.Execution.DefaultExecutor = rt.DefaultExecutor
	}
	if rt.SandboxMode != "" {
		c.Execution.SandboxMode = rt.SandboxMode
	}
	if rt.AllowUnisolated != nil {
		c.Execution.AllowUnisolated = *rt.AllowUnisolated
	}
	if rt.AllowNetworkInSandbox != nil {
		c.Execution.AllowNetworkInSandbox = *rt.AllowNetworkInSandbox
	}
	if rt.LoopTimeoutSeconds > 0 {
		c.Execution.LoopTimeoutSeconds = rt.LoopTimeoutSeconds
	}
	if rt.TimezoneSet || strings.TrimSpace(rt.Timezone) != "" {
		c.UI.Timezone = strings.TrimSpace(rt.Timezone)
		c.UI.TimezoneSet = true
	}
	if rt.Policy != nil {
		if strings.TrimSpace(rt.Policy.Mode) != "" {
			c.Policy.Mode = rt.Policy.Mode
		}
		if rt.Policy.TrustedRoots != nil {
			c.Policy.TrustedRoots = rt.Policy.TrustedRoots
		}
		if rt.Policy.DeniedRoots != nil {
			c.Policy.DeniedRoots = rt.Policy.DeniedRoots
		}
		if rt.Policy.AllowUnrestricted != nil {
			c.Policy.AllowUnrestricted = rt.Policy.AllowUnrestricted
		}
	}
}

// SaveRuntimeOverrides persists UI-edited non-secret settings to DataDir/akes.runtime.yaml.
func (c *Config) SaveRuntimeOverrides() error {
	p := c.runtimeOverridesPath()
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	boolPtr := func(v bool) *bool { return &v }
	rt := RuntimeOverrides{
		LLM: RuntimeLLMOverrides{
			Chat: RuntimeProfileOverrides{
				BaseURL:         c.LLM.Chat.BaseURL,
				ModelID:         c.LLM.Chat.ModelID,
				APIKeyEnv:       c.LLM.Chat.APIKeyEnv,
				ContextLimit:    c.LLM.Chat.ContextLimit,
				MaxOutputTokens: c.LLM.Chat.MaxOutputTokens,
				SupportsTools:   boolPtr(c.LLM.Chat.SupportsTools),
				SupportsVision:  boolPtr(c.LLM.Chat.SupportsVision),
				SupportsStream:  boolPtr(c.LLM.Chat.SupportsStream),
			},
		},
		ASR: RuntimeASROverrides{
			Enabled:   boolPtr(c.ASR.Enabled),
			BaseURL:   c.ASR.BaseURL,
			ModelID:   c.ASR.ModelID,
			APIKeyEnv: c.ASR.APIKeyEnv,
		},
		Decision: RuntimeDecisionOverrides{
			Enabled: boolPtr(c.Decision.Enabled), ModelID: c.Decision.ModelID,
			ModelVersion: c.Decision.ModelVersion, RuntimePath: c.Decision.RuntimePath,
			ModelPath: c.Decision.ModelPath, TokenizerPath: c.Decision.TokenizerPath,
			RuntimeAPIVersion: c.Decision.RuntimeAPIVersion, CPUThreads: c.Decision.CPUThreads,
			TimeoutMillis: c.Decision.TimeoutMillis, Mode: c.Decision.Mode,
		},
		GitHubTokenEnv:        c.GitHub.TokenEnv,
		DefaultExecutor:       c.Execution.DefaultExecutor,
		SandboxMode:           c.Execution.SandboxMode,
		AllowUnisolated:       boolPtr(c.Execution.AllowUnisolated),
		AllowNetworkInSandbox: boolPtr(c.Execution.AllowNetworkInSandbox),
		LoopTimeoutSeconds:    c.Execution.LoopTimeoutSeconds,
		Timezone:              c.UI.Timezone,
		TimezoneSet:           c.UI.TimezoneSet,
		Policy: &RuntimePolicyOverrides{
			Mode:              c.Policy.EffectiveMode(),
			TrustedRoots:      append([]string(nil), c.Policy.TrustedRoots...),
			DeniedRoots:       append([]string(nil), c.Policy.DeniedRoots...),
			AllowUnrestricted: c.Policy.AllowUnrestricted,
		},
	}
	data, err := yaml.Marshal(rt)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (c *Config) applyEnvOverrides() {
	if v := strings.TrimSpace(os.Getenv("AKES_LISTEN_ADDR")); v != "" {
		c.Server.ListenAddr = v
	}
	if v := strings.TrimSpace(os.Getenv("AKES_BASE_URL")); v != "" {
		c.Server.BaseURL = v
	}
	if v := strings.TrimSpace(os.Getenv("AKES_TIMEZONE")); v != "" {
		c.UI.Timezone = v
		c.UI.TimezoneSet = true
	}
	if v := strings.TrimSpace(os.Getenv("AKES_DATA_DIR")); v != "" {
		c.Storage.DataDir = v
	}
	if v := strings.TrimSpace(os.Getenv("AKES_DB_PATH")); v != "" {
		c.Storage.DBPath = v
	}
	if v := strings.TrimSpace(os.Getenv("AKES_PASSWORD_HASH")); v != "" {
		c.Auth.PasswordHash = v
	}
	if v := strings.TrimSpace(os.Getenv("AKES_SESSION_SECRET")); v != "" {
		c.Auth.SessionSecret = v
	}
	if v := strings.TrimSpace(os.Getenv("AKES_LLM_BASE_URL")); v != "" {
		c.LLM.Chat.BaseURL = v
	}
	if v := strings.TrimSpace(os.Getenv("AKES_LLM_MODEL")); v != "" {
		c.LLM.Chat.ModelID = v
	}
	if v := strings.TrimSpace(os.Getenv("AKES_ALLOW_UNISOLATED")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Execution.AllowUnisolated = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("AKES_EXECUTION_ENABLED")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Execution.Enabled = &b
		}
	}
	if v := strings.TrimSpace(os.Getenv("AKES_SANDBOX_BACKEND")); v != "" {
		c.Sandbox.Backend = v
	}
	if v := strings.TrimSpace(os.Getenv("AKES_SANDBOX_REQUIRED")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Sandbox.Required = &b
		}
	}
	if v := strings.TrimSpace(os.Getenv("AKES_POLICY_MODE")); v != "" {
		c.Policy.Mode = v
	}
	if v := strings.TrimSpace(os.Getenv("AKES_POLICY_TRUSTED_ROOTS")); v != "" {
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
		c.Policy.TrustedRoots = out
	}
	if v := strings.TrimSpace(os.Getenv("AKES_POLICY_DENIED_ROOTS")); v != "" {
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
		c.Policy.DeniedRoots = out
	}
	if v := strings.TrimSpace(os.Getenv("AKES_POLICY_ALLOW_UNRESTRICTED")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Policy.AllowUnrestricted = &b
		}
	}
}

// ResolveStoragePaths fills empty subpaths relative to DataDir and cleans paths.
func (c *Config) ResolveStoragePaths() {
	if c.Storage.DataDir == "" {
		c.Storage.DataDir = "./data"
	}
	c.Storage.DataDir = filepath.Clean(c.Storage.DataDir)
	if c.Storage.DBPath == "" {
		c.Storage.DBPath = filepath.Join(c.Storage.DataDir, "akes.db")
	}
	if c.Storage.AttachmentsDir == "" {
		c.Storage.AttachmentsDir = filepath.Join(c.Storage.DataDir, "attachments")
	}
	if c.Storage.RepositoriesDir == "" {
		c.Storage.RepositoriesDir = filepath.Join(c.Storage.DataDir, "repositories")
	}
	if c.Storage.WorkspacesDir == "" {
		c.Storage.WorkspacesDir = filepath.Join(c.Storage.DataDir, "workspaces")
	}
	if c.Storage.ArtifactsDir == "" {
		c.Storage.ArtifactsDir = filepath.Join(c.Storage.DataDir, "artifacts")
	}
	if c.Storage.LogsDir == "" {
		c.Storage.LogsDir = filepath.Join(c.Storage.DataDir, "logs")
	}
	if c.Storage.BackupsDir == "" {
		c.Storage.BackupsDir = filepath.Join(c.Storage.DataDir, "backups")
	}
}

// EnsureStorageDirs creates all configured runtime directories with restrictive permissions.
func (c *Config) EnsureStorageDirs() error {
	dirs := []string{
		c.Storage.DataDir,
		filepath.Dir(c.Storage.DBPath),
		c.Storage.AttachmentsDir,
		c.Storage.RepositoriesDir,
		c.Storage.WorkspacesDir,
		c.Storage.ArtifactsDir,
		c.Storage.LogsDir,
		c.Storage.BackupsDir,
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create storage dir %s: %w", dir, err)
		}
	}
	return nil
}

// Validate checks critical invariants of the configuration.
func (c *Config) Validate() error {
	if c.LLM.NVIDIARPM < 0 || c.LLM.NVIDIARPM > 600 || c.LLM.NVIDIAConcurrency < 0 || c.LLM.NVIDIAConcurrency > 32 {
		return errors.New("llm.nvidia_rpm must be 0–600 and llm.nvidia_concurrency 0–32 (0 uses the default)")
	}
	if strings.TrimSpace(c.Server.ListenAddr) == "" {
		return errors.New("server.listen_addr must not be empty")
	}
	if c.Server.SessionTTL <= 0 {
		c.Server.SessionTTL = 720
	}
	if strings.TrimSpace(c.Auth.Username) == "" {
		return errors.New("auth.username must not be empty")
	}
	if c.Auth.MaxLoginTries <= 0 {
		c.Auth.MaxLoginTries = 5
	}
	if c.Auth.LockoutSeconds <= 0 {
		c.Auth.LockoutSeconds = 300
	}
	if c.Storage.MaxAttachmentBytes <= 0 {
		return errors.New("storage.max_attachment_bytes must be > 0")
	}
	if c.Storage.MaxToolOutputBytes <= 0 {
		return errors.New("storage.max_tool_output_bytes must be > 0")
	}
	if c.Execution.MaxConcurrentTasks <= 0 {
		c.Execution.MaxConcurrentTasks = 1
	}
	// The historical default (15) is migrated to adaptive mode. Other positive
	// values remain explicit emergency iteration ceilings.
	if c.Execution.MaxAgentLoopIterations == 15 {
		c.Execution.MaxAgentLoopIterations = 0
	}
	if c.Execution.MaxAgentLoopIterations < 0 {
		return errors.New("execution.max_agent_loop_iterations must be non-negative")
	}
	if c.Execution.LoopTimeoutSeconds <= 0 {
		c.Execution.LoopTimeoutSeconds = 420
	}
	if c.Execution.LoopTimeoutSeconds < 10 || c.Execution.LoopTimeoutSeconds > 3600 {
		return errors.New("execution.loop_timeout_seconds must be between 10 and 3600")
	}
	if c.Execution.TaskTimeoutSeconds <= 0 {
		c.Execution.TaskTimeoutSeconds = 900
	}
	if c.Execution.DefaultTimeoutSeconds <= 0 {
		c.Execution.DefaultTimeoutSeconds = 30
	}
	if c.Execution.MaxTimeoutSeconds <= 0 {
		c.Execution.MaxTimeoutSeconds = 300
	}
	if c.Execution.DefaultTimeoutSeconds > c.Execution.MaxTimeoutSeconds {
		c.Execution.DefaultTimeoutSeconds = c.Execution.MaxTimeoutSeconds
	}
	if c.Execution.MaxProcesses <= 0 {
		c.Execution.MaxProcesses = 32
	}
	if c.Execution.MaxOutputBytes <= 0 {
		c.Execution.MaxOutputBytes = 1048576
	}
	if c.Execution.MaxWorkspaceBytes <= 0 {
		c.Execution.MaxWorkspaceBytes = 104857600
	}
	if c.Execution.MaxArtifactBytes <= 0 {
		c.Execution.MaxArtifactBytes = c.Storage.MaxAttachmentBytes
	}
	if c.Execution.TemporaryWorkspaceTTLHours <= 0 {
		c.Execution.TemporaryWorkspaceTTLHours = 24
	}
	if c.Execution.CleanupIntervalMinutes <= 0 {
		c.Execution.CleanupIntervalMinutes = 30
	}
	switch c.Execution.SandboxMode {
	case "auto", "bwrap", "sandbox-exec", "docker", "none":
	default:
		return fmt.Errorf("invalid execution.sandbox_mode: %s", c.Execution.SandboxMode)
	}
	if c.Sandbox.Backend == "" {
		c.Sandbox.Backend = "auto"
	}
	switch strings.ToLower(strings.TrimSpace(c.Sandbox.Backend)) {
	case "auto", "bwrap", "sandbox-exec", "docker", "none":
	default:
		return fmt.Errorf("invalid sandbox.backend: %s", c.Sandbox.Backend)
	}
	switch strings.ToLower(strings.TrimSpace(c.Policy.Mode)) {
	case "", "safe", "autonomous", "unrestricted":
		if strings.TrimSpace(c.Policy.Mode) == "" {
			c.Policy.Mode = "autonomous"
		} else {
			c.Policy.Mode = strings.ToLower(strings.TrimSpace(c.Policy.Mode))
		}
	default:
		return fmt.Errorf("invalid policy.mode: %s", c.Policy.Mode)
	}
	switch c.UI.DefaultLanguage {
	case "ru", "en":
	default:
		c.UI.DefaultLanguage = "ru"
	}
	switch c.UI.DefaultTheme {
	case "dark", "light":
	default:
		c.UI.DefaultTheme = "dark"
	}
	c.UI.Timezone = strings.TrimSpace(c.UI.Timezone)
	if err := tzvalidate(c.UI.Timezone); err != nil {
		return err
	}
	return nil
}

// tzvalidate hard-fails on an explicitly configured but unloadable timezone
// (ADR-039): a typo in AKES_TIMEZONE/ui.timezone must surface at startup, not
// silently degrade every schedule to the host zone.
func tzvalidate(name string) error {
	if name == "" {
		return nil
	}
	switch name {
	case "UTC", "Etc/UTC", "Local":
		return nil
	}
	if _, err := loadLocation(name); err != nil {
		return fmt.Errorf("invalid ui.timezone %q: %w", name, err)
	}
	return nil
}

// ResolveSecret resolves a secret from direct config value (fallback) or environment variable.
func ResolveSecret(directValue, envName string) string {
	if strings.TrimSpace(envName) != "" {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			return v
		}
	}
	return strings.TrimSpace(directValue)
}

// KnownSecrets returns configured secret values for redaction in logs/UI.
func (c *Config) KnownSecrets() []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if len(s) >= 6 {
			out = append(out, s)
		}
	}
	add(c.Auth.SessionSecret)
	add(c.Server.DesktopHandoffToken)
	add(ResolveSecret(c.Telegram.BotToken, c.Telegram.BotTokenEnv))
	add(ResolveSecret(c.LLM.Chat.APIKey, c.LLM.Chat.APIKeyEnv))
	if c.LLM.Vision != nil {
		add(ResolveSecret(c.LLM.Vision.APIKey, c.LLM.Vision.APIKeyEnv))
	}
	if c.LLM.Memory != nil {
		add(ResolveSecret(c.LLM.Memory.APIKey, c.LLM.Memory.APIKeyEnv))
	}
	add(ResolveSecret(c.ASR.APIKey, c.ASR.APIKeyEnv))
	add(ResolveSecret(c.GitHub.Token, c.GitHub.TokenEnv))
	add(ResolveSecret(c.GitHub.ClientSecret, c.GitHub.ClientSecretEnv))
	return out
}

// Save writes the configuration to path with restrictive 0600 permissions.
func (c *Config) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	data, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// SavePassword updates only auth.username and auth.password_hash in path with 0600 permissions,
// avoiding leaking runtime env overrides into the persisted YAML file.
func SavePassword(path, username, passwordHash string) error {
	base := Default()
	if data, err := os.ReadFile(path); err == nil {
		if err := yaml.Unmarshal(data, base); err != nil {
			return fmt.Errorf("parse config %s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read config %s: %w", path, err)
	}
	if strings.TrimSpace(username) != "" {
		base.Auth.Username = strings.TrimSpace(username)
	}
	base.Auth.PasswordHash = passwordHash
	return base.Save(path)
}
