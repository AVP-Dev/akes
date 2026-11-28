package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeOverridesPreserveOmittedBooleansAndRespectExplicitFalse(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("AKES_DATA_DIR", dataDir)

	// Seed base YAML with supports_tools: true and supports_streaming: true; partial runtime override must preserve them!
	basePath := filepath.Join(dataDir, "akes.yaml")
	if err := os.WriteFile(basePath, []byte("llm:\n  chat:\n    supports_tools: true\n    supports_streaming: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Write partial runtime override omitting SupportsTools, SupportsStream, ASR.Enabled, AllowUnisolated
	rtPath := filepath.Join(dataDir, "akes.runtime.yaml")
	partial := "llm:\n  chat:\n    model_id: custom-model\ndefault_executor: native\n"
	if err := os.WriteFile(rtPath, []byte(partial), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(basePath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LLM.Chat.ModelID != "custom-model" || cfg.Execution.DefaultExecutor != "native" {
		t.Fatalf("expected runtime overrides applied, got model=%q exec=%q", cfg.LLM.Chat.ModelID, cfg.Execution.DefaultExecutor)
	}
	if !cfg.LLM.Chat.SupportsTools || !cfg.LLM.Chat.SupportsStream {
		t.Fatalf("omitted booleans were clobbered to false: tools=%v stream=%v", cfg.LLM.Chat.SupportsTools, cfg.LLM.Chat.SupportsStream)
	}

	// Explicit false in runtime override MUST override base true!
	explicitFalse := "llm:\n  chat:\n    supports_tools: false\nasr:\n  enabled: true\n"
	if err := os.WriteFile(rtPath, []byte(explicitFalse), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg2, err := Load(basePath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.LLM.Chat.SupportsTools {
		t.Fatal("expected explicit supports_tools=false to override default true")
	}
	if !cfg2.ASR.Enabled {
		t.Fatal("expected explicit asr.enabled=true to apply")
	}
}
