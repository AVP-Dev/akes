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

func TestDecisionModelRuntimeOverridesSurviveRestart(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("AKES_DATA_DIR", dataDir)
	basePath := filepath.Join(dataDir, "akes.yaml")
	if err := os.WriteFile(basePath, []byte("decision:\n  enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(basePath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Decision = DecisionConfig{
		Enabled: true, ModelID: "supersoniclabs/julia-1.5", ModelVersion: "onnx-int8-f895ef8",
		RuntimePath: "/data/models/ort/libonnxruntime.so.1.23.2", ModelPath: "/data/models/julia/model.onnx",
		TokenizerPath: "/data/models/julia/tokenizer.json", RuntimeAPIVersion: 23, CPUThreads: 6, TimeoutMillis: 4500,
	}
	if err := cfg.SaveRuntimeOverrides(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Load(basePath)
	if err != nil {
		t.Fatal(err)
	}
	if !restarted.Decision.Enabled || restarted.Decision.ModelID != cfg.Decision.ModelID || restarted.Decision.ModelVersion != cfg.Decision.ModelVersion || restarted.Decision.RuntimePath != cfg.Decision.RuntimePath || restarted.Decision.ModelPath != cfg.Decision.ModelPath || restarted.Decision.TokenizerPath != cfg.Decision.TokenizerPath || restarted.Decision.RuntimeAPIVersion != 23 || restarted.Decision.CPUThreads != 6 || restarted.Decision.TimeoutMillis != 4500 {
		t.Fatalf("decision runtime settings were not restored: %+v", restarted.Decision)
	}
	restarted.Decision.Enabled = false
	if err := restarted.SaveRuntimeOverrides(); err != nil {
		t.Fatal(err)
	}
	deactivated, err := Load(basePath)
	if err != nil {
		t.Fatal(err)
	}
	if deactivated.Decision.Enabled {
		t.Fatal("explicit deactivation was not persisted")
	}
}

func TestLoopTimeoutSecondsDefaultValidationAndPersistence(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("AKES_DATA_DIR", dataDir)
	basePath := filepath.Join(dataDir, "akes.yaml")
	if err := os.WriteFile(basePath, []byte("storage:\n  data_dir: "+dataDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(basePath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Execution.LoopTimeoutSeconds != 420 {
		t.Fatalf("expected default LoopTimeoutSeconds=420, got %d", cfg.Execution.LoopTimeoutSeconds)
	}
	cfg.Execution.LoopTimeoutSeconds = 600
	if err := cfg.SaveRuntimeOverrides(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(basePath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Execution.LoopTimeoutSeconds != 600 {
		t.Fatalf("expected persisted LoopTimeoutSeconds=600, got %d", reloaded.Execution.LoopTimeoutSeconds)
	}
	reloaded.Execution.LoopTimeoutSeconds = 5
	if err := reloaded.Validate(); err == nil {
		t.Fatal("expected Validate to reject LoopTimeoutSeconds < 10")
	}
}
