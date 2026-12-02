package providers

import (
	"net/url"
	"testing"
)

func TestBuiltinPresetsVerifiedEndpoints(t *testing.T) {
	expected := map[string]struct {
		kind    string
		baseURL string
	}{
		"nvidia":      {"cloud_api", "https://integrate.api.nvidia.com/v1"},
		"openai":      {"cloud_api", "https://api.openai.com/v1"},
		"gemini":      {"cloud_api", "https://generativelanguage.googleapis.com/v1beta/openai"},
		"deepseek":    {"cloud_api", "https://api.deepseek.com/v1"},
		"qwen":        {"cloud_api", "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"},
		"glm":         {"cloud_api", "https://api.z.ai/api/paas/v4"},
		"kimi":        {"cloud_api", "https://api.moonshot.ai/v1"},
		"minimax":     {"cloud_api", "https://api.minimax.io/v1"},
		"openrouter":  {"cloud_api", "https://openrouter.ai/api/v1"},
		"tokenrouter": {"cloud_api", "https://tokenrouter.me/v1"},
		"groq":        {"cloud_api", "https://api.groq.com/openai/v1"},
		"cerebras":    {"cloud_api", "https://api.cerebras.ai/v1"},
		"mistral":     {"cloud_api", "https://api.mistral.ai/v1"},
		"together":    {"cloud_api", "https://api.together.xyz/v1"},
		"fireworks":   {"cloud_api", "https://api.fireworks.ai/inference/v1"},
		"xai":         {"cloud_api", "https://api.x.ai/v1"},
		"ollama":      {"local", "http://127.0.0.1:11434/v1"},
		"lmstudio":    {"local", "http://127.0.0.1:1234/v1"},
		"llamacpp":    {"local", "http://127.0.0.1:9931/v1"},
		"vllm":        {"local", "http://127.0.0.1:8000/v1"},
	}

	seen := make(map[string]bool, len(BuiltinPresets))
	for _, p := range BuiltinPresets {
		if p.ID == "" || p.DisplayName == "" {
			t.Fatalf("preset missing id or display name: %+v", p)
		}
		if seen[p.ID] {
			t.Fatalf("duplicate preset id: %q", p.ID)
		}
		seen[p.ID] = true
		if p.Protocol != "openai-compatible" {
			t.Fatalf("preset %q unexpected protocol %q", p.ID, p.Protocol)
		}
		if p.Kind != "cloud_api" && p.Kind != "local" {
			t.Fatalf("preset %q unexpected kind %q", p.ID, p.Kind)
		}
		if p.ID == "custom" || p.ID == "custom_local" {
			if p.DefaultBaseURL != "" {
				t.Fatalf("custom preset %q must leave DefaultBaseURL empty, got %q", p.ID, p.DefaultBaseURL)
			}
			continue
		}
		exp, ok := expected[p.ID]
		if !ok {
			t.Fatalf("unexpected preset %q without verified endpoint assertion", p.ID)
		}
		if p.Kind != exp.kind {
			t.Fatalf("preset %q kind = %q, want %q", p.ID, p.Kind, exp.kind)
		}
		if p.DefaultBaseURL != exp.baseURL {
			t.Fatalf("preset %q DefaultBaseURL = %q, want %q", p.ID, p.DefaultBaseURL, exp.baseURL)
		}
		u, err := url.Parse(p.DefaultBaseURL)
		if err != nil || u.Scheme == "" || u.Host == "" {
			t.Fatalf("preset %q invalid URL %q: %v", p.ID, p.DefaultBaseURL, err)
		}
	}
	for id := range expected {
		if !seen[id] {
			t.Fatalf("expected preset %q missing from BuiltinPresets", id)
		}
	}
}
