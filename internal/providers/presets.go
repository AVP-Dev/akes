package providers

// Preset describes a known provider template (Cloud API, Local Model, or Subscription).
type Preset struct {
	ID             string `json:"id"`
	DisplayName    string `json:"display_name"`
	Kind           string `json:"kind"` // "cloud_api", "local", "subscription"
	Protocol       string `json:"protocol"`
	DefaultBaseURL string `json:"default_base_url"`
	RequiresAPIKey bool   `json:"requires_api_key"`
	AllowPrivate   bool   `json:"allow_private"`
	Notes          string `json:"notes,omitempty"`
}

// BuiltinPresets lists supported/candidate provider presets.
// None of these are activated automatically on a clean installation.
var BuiltinPresets = []Preset{
	{
		ID:             "nvidia",
		DisplayName:    "NVIDIA NIM",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://integrate.api.nvidia.com/v1",
		RequiresAPIKey: true,
		Notes:          "OpenAI-compatible catalog; ASR audio/transcriptions not supported as drop-in.",
	},
	{
		ID:             "openai",
		DisplayName:    "OpenAI API",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://api.openai.com/v1",
		RequiresAPIKey: true,
	},
	{
		ID:             "gemini",
		DisplayName:    "Google Gemini (OpenAI-compatible)",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		RequiresAPIKey: true,
	},
	{
		ID:             "deepseek",
		DisplayName:    "DeepSeek",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://api.deepseek.com/v1",
		RequiresAPIKey: true,
	},
	{
		ID:             "qwen",
		DisplayName:    "Qwen (DashScope)",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
		RequiresAPIKey: true,
	},
	{
		ID:             "glm",
		DisplayName:    "GLM (Zhipu AI)",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://open.bigmodel.cn/api/paas/v4",
		RequiresAPIKey: true,
	},
	{
		ID:             "kimi",
		DisplayName:    "Kimi / Moonshot",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://api.moonshot.cn/v1",
		RequiresAPIKey: true,
	},
	{
		ID:             "minimax",
		DisplayName:    "MiniMax",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://api.minimaxi.chat/v1",
		RequiresAPIKey: true,
	},
	{
		ID:             "openrouter",
		DisplayName:    "OpenRouter",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://openrouter.ai/api/v1",
		RequiresAPIKey: true,
		Notes:          "Unified router with free (:free) and paid models.",
	},
	{
		ID:             "tokenrouter",
		DisplayName:    "TokenRouter",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://api.tokenrouter.io/v1",
		RequiresAPIKey: true,
		Notes:          "OpenAI-compatible smart model router (api.tokenrouter.io).",
	},
	{
		ID:             "groq",
		DisplayName:    "Groq",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://api.groq.com/openai/v1",
		RequiresAPIKey: true,
		Notes:          "Fast inference with free tier rate limits.",
	},
	{
		ID:             "cerebras",
		DisplayName:    "Cerebras",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://api.cerebras.ai/v1",
		RequiresAPIKey: true,
		Notes:          "High-speed inference with free tier.",
	},
	{
		ID:             "mistral",
		DisplayName:    "Mistral AI",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://api.mistral.ai/v1",
		RequiresAPIKey: true,
	},
	{
		ID:             "together",
		DisplayName:    "Together AI",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://api.together.xyz/v1",
		RequiresAPIKey: true,
	},
	{
		ID:             "fireworks",
		DisplayName:    "Fireworks AI",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://api.fireworks.ai/inference/v1",
		RequiresAPIKey: true,
	},
	{
		ID:             "xai",
		DisplayName:    "xAI (Grok)",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "https://api.x.ai/v1",
		RequiresAPIKey: true,
	},
	{
		ID:             "custom",
		DisplayName:    "Custom OpenAI-compatible API",
		Kind:           "cloud_api",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "",
		RequiresAPIKey: true,
	},
	{
		ID:             "ollama",
		DisplayName:    "Ollama",
		Kind:           "local",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "http://127.0.0.1:11434/v1",
		RequiresAPIKey: false,
		AllowPrivate:   true,
	},
	{
		ID:             "lmstudio",
		DisplayName:    "LM Studio",
		Kind:           "local",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "http://127.0.0.1:1234/v1",
		RequiresAPIKey: false,
		AllowPrivate:   true,
	},
	{
		ID:             "llamacpp",
		DisplayName:    "llama.cpp Server",
		Kind:           "local",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "http://127.0.0.1:8080/v1",
		RequiresAPIKey: false,
		AllowPrivate:   true,
	},
	{
		ID:             "custom_local",
		DisplayName:    "Custom Local / LAN / WireGuard Endpoint",
		Kind:           "local",
		Protocol:       "openai-compatible",
		DefaultBaseURL: "",
		RequiresAPIKey: false,
		AllowPrivate:   true,
	},
}

// FindPreset returns a built-in preset by ID.
func FindPreset(id string) (Preset, bool) {
	for _, p := range BuiltinPresets {
		if p.ID == id {
			return p, true
		}
	}
	return Preset{}, false
}
