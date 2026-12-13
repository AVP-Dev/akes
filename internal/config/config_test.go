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
		Enabled: true, ModelID: "supersoniclabs/julia-2-int8", ModelVersion: "int8-b3e610b",
		RuntimePath: "/data/models/julia2-venv/bin/python3", ModelPath: "/data/models/julia2/int8/model.safetensors",
		TokenizerPath: "/data/models/julia2/tokenizer/tokenizer.json", RuntimeAPIVersion: 23, CPUThreads: 6, TimeoutMillis: 4500,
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

func TestPolicyRuntimeOverridesPersist(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("AKES_DATA_DIR", dataDir)
	basePath := filepath.Join(dataDir, "akes.yaml")
	if err := os.WriteFile(basePath, []byte("storage:\n  data_dir: "+dataDir+"\npolicy:\n  mode: autonomous\n  trusted_roots:\n    - \"~\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(basePath)
	if err != nil {
		t.Fatal(err)
	}
	allowUnrestricted := true
	cfg.Policy.Mode = "autonomous"
	cfg.Policy.TrustedRoots = []string{"~", "/mnt/storage/work"}
	cfg.Policy.DeniedRoots = []string{"/var/lib"}
	cfg.Policy.AllowUnrestricted = &allowUnrestricted
	if err := cfg.SaveRuntimeOverrides(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(basePath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Policy.Mode != "autonomous" {
		t.Fatalf("expected mode autonomous, got %q", reloaded.Policy.Mode)
	}
	found := false
	for _, r := range reloaded.Policy.TrustedRoots {
		if r == "/mnt/storage/work" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected persisted trusted root, got %+v", reloaded.Policy.TrustedRoots)
	}
	if len(reloaded.Policy.DeniedRoots) != 1 || reloaded.Policy.DeniedRoots[0] != "/var/lib" {
		t.Fatalf("expected persisted denied root, got %+v", reloaded.Policy.DeniedRoots)
	}
	if reloaded.Policy.AllowUnrestricted == nil || !*reloaded.Policy.AllowUnrestricted {
		t.Fatalf("expected persisted allow_unrestricted=true")
	}
}

func TestPolicyEnvOverridesWithoutSandboxRequired(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("AKES_DATA_DIR", dataDir)
	t.Setenv("AKES_POLICY_MODE", "autonomous")
	t.Setenv("AKES_POLICY_TRUSTED_ROOTS", "/a,/b")
	t.Setenv("AKES_POLICY_DENIED_ROOTS", "/etc")
	t.Setenv("AKES_POLICY_ALLOW_UNRESTRICTED", "false")
	// Deliberately do not set AKES_SANDBOX_REQUIRED.
	basePath := filepath.Join(dataDir, "akes.yaml")
	if err := os.WriteFile(basePath, []byte("storage:\n  data_dir: "+dataDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(basePath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Policy.Mode != "autonomous" {
		t.Fatalf("expected env mode applied, got %q", cfg.Policy.Mode)
	}
	if len(cfg.Policy.TrustedRoots) != 2 || cfg.Policy.TrustedRoots[0] != "/a" || cfg.Policy.TrustedRoots[1] != "/b" {
		t.Fatalf("expected env trusted roots, got %+v", cfg.Policy.TrustedRoots)
	}
	if len(cfg.Policy.DeniedRoots) != 1 || cfg.Policy.DeniedRoots[0] != "/etc" {
		t.Fatalf("expected env denied roots, got %+v", cfg.Policy.DeniedRoots)
	}
	if cfg.Policy.AllowUnrestricted == nil || *cfg.Policy.AllowUnrestricted {
		t.Fatalf("expected env allow_unrestricted=false applied")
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

func TestLegacyAgentIterationLimitMigratesToAdaptiveMode(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("AKES_DATA_DIR", dataDir)
	path := filepath.Join(dataDir, "akes.yaml")
	for _, tc := range []struct {
		yaml string
		want int
	}{
		{"execution:\n  max_agent_loop_iterations: 15\n", 0},
		{"execution:\n  max_agent_loop_iterations: 0\n", 0},
		{"execution:\n  max_agent_loop_iterations: 100\n", 100},
	} {
		if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Execution.MaxAgentLoopIterations != tc.want {
			t.Fatalf("iteration limit = %d, want %d", cfg.Execution.MaxAgentLoopIterations, tc.want)
		}
	}
}
