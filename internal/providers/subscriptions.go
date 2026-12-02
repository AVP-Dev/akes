package providers

// SubscriptionSupport describes the verified official support boundaries for a consumer/pro subscription.
type SubscriptionSupport struct {
	ID                  string `json:"id"`
	DisplayName         string `json:"display_name"`
	OfficialAuthMethod  string `json:"official_auth_method"`
	ExternalCLIAdapter  string `json:"external_cli_adapter,omitempty"`
	SupportsExternalCLI bool   `json:"supports_external_cli"`
	SupportsControlLLM  bool   `json:"supports_control_llm"`
	QuotaVisibility     string `json:"quota_visibility"` // "provider_reported", "unknown", "unsupported"
	Status              string `json:"status"`           // "cli_only", "api_separate", "unsupported"
	Notes               string `json:"notes"`
	CheckedAt           string `json:"checked_at"`
}

// BuiltinSubscriptions lists candidate subscriptions with honest support boundaries.
// Consumer subscriptions are never misrepresented as universal OpenAI-compatible APIs.
var BuiltinSubscriptions = []SubscriptionSupport{
	{
		ID:                  "chatgpt_codex",
		DisplayName:         "ChatGPT / Codex",
		OfficialAuthMethod:  "Official Codex CLI login (`codex login` / device auth) in isolated per-user CLI HOME",
		ExternalCLIAdapter:  "codex",
		SupportsExternalCLI: true,
		SupportsControlLLM:  false,
		QuotaVisibility:     "unsupported",
		Status:              "cli_only",
		Notes:               "Usable as External Writer via official Codex CLI. Consumer ChatGPT subscription is not a general Conversation/Critic LLM API; OpenAI API requires separate API billing.",
		CheckedAt:           "2026-11-29",
	},
	{
		ID:                  "anthropic_claude",
		DisplayName:         "Anthropic Claude (Claude Code)",
		OfficialAuthMethod:  "Official Claude Code CLI login (`claude auth login`) in isolated per-user CLI HOME",
		ExternalCLIAdapter:  "claude",
		SupportsExternalCLI: true,
		SupportsControlLLM:  false,
		QuotaVisibility:     "unsupported",
		Status:              "cli_only",
		Notes:               "Usable as External Writer via official Claude Code CLI within Anthropic terms. General API access requires separate Anthropic API key.",
		CheckedAt:           "2026-11-29",
	},
	{
		ID:                  "google_ai_pro",
		DisplayName:         "Google AI Pro / Gemini",
		OfficialAuthMethod:  "Google AI Studio API key (separate from consumer AI Pro) or official Gemini CLI if installed",
		ExternalCLIAdapter:  "",
		SupportsExternalCLI: false,
		SupportsControlLLM:  false,
		QuotaVisibility:     "unsupported",
		Status:              "api_separate",
		Notes:               "Consumer Google AI Pro web subscription does not provide a headless server API; configure Gemini Cloud API preset with a Google AI Studio API key instead.",
		CheckedAt:           "2026-11-29",
	},
	{
		ID:                  "kimi_sub",
		DisplayName:         "Kimi Subscription",
		OfficialAuthMethod:  "Official Moonshot API key (`api.moonshot.ai/v1` or `api.moonshot.cn/v1`) for API access",
		SupportsExternalCLI: false,
		SupportsControlLLM:  false,
		QuotaVisibility:     "unsupported",
		Status:              "api_separate",
		Notes:               "Consumer web subscription is unsupported as a direct LLM API; use the Kimi/Moonshot Cloud API preset with an API key.",
		CheckedAt:           "2026-11-29",
	},
	{
		ID:                  "glm_sub",
		DisplayName:         "GLM Subscription",
		OfficialAuthMethod:  "Official Z.AI / Zhipu AI API key (`api.z.ai/api/paas/v4` or `open.bigmodel.cn/api/paas/v4`) for API access",
		SupportsExternalCLI: false,
		SupportsControlLLM:  false,
		QuotaVisibility:     "unsupported",
		Status:              "api_separate",
		Notes:               "Consumer web subscription is unsupported as a direct LLM API; use the GLM Cloud API preset with an API key.",
		CheckedAt:           "2026-11-29",
	},
}
