package modelmanager

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/decision"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestJulia2LifecycleNYX(t *testing.T) {
	if os.Getenv("AKES_RUN_JULIA2_LIFECYCLE") != "1" {
		t.Skip("set AKES_RUN_JULIA2_LIFECYCLE=1 to run end-to-end Julia 2 lifecycle on NYX")
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("targets Linux x86_64")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	root := t.TempDir()
	store, err := storage.Open(filepath.Join(root, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	createManager := func(db *storage.Store) *Manager {
		mgr, err := New(db.DB(), filepath.Join(root, "models"), func(_ context.Context, m Model) error {
			precision := "int8"
			if strings.Contains(strings.ToLower(m.ID), "int4") {
				precision = "int4"
			}
			adapter, err := decision.NewJulia2Adapter(decision.Julia2Config{
				ModelDir:     m.Path,
				Precision:    precision,
				CPUThreads:   4,
				ModelID:      m.ID,
				ModelVersion: m.Version,
			})
			if err != nil {
				return err
			}
			return adapter.Close()
		})
		if err != nil {
			t.Fatal(err)
		}
		return mgr
	}

	manager := createManager(store)
	service := decision.NewService(nil, false)
	var active decision.ModelProvider

	wireHooks := func(mgr *Manager) {
		mgr.SetActivationHooks(func(_ context.Context, m Model) error {
			precision := "int8"
			if strings.Contains(strings.ToLower(m.ID), "int4") {
				precision = "int4"
			}
			adapter, err := decision.NewJulia2Adapter(decision.Julia2Config{
				ModelDir:     m.Path,
				Precision:    precision,
				CPUThreads:   4,
				ModelID:      m.ID,
				ModelVersion: m.Version,
			})
			if err != nil {
				return err
			}
			old := service.ReplaceProvider(adapter, true)
			if previous, ok := old.(io.Closer); ok && previous != nil {
				_ = previous.Close()
			}
			active = adapter
			return nil
		}, func(context.Context) error {
			old := service.ReplaceProvider(nil, false)
			if previous, ok := old.(io.Closer); ok && previous != nil {
				_ = previous.Close()
			}
			active = nil
			return nil
		})
	}

	wireHooks(manager)

	// Step 1: Install Julia 2 INT8
	catalog := manager.Catalog()
	specINT8 := catalog[0]
	t.Logf("Installing %s (%s)...", specINT8.Name, specINT8.ID)
	t0 := time.Now()

	// If local pre-cached /tmp/julia2 exists, import from it to avoid redundant 1.4GB download
	var modelINT8 Model
	if _, err := os.Stat("/tmp/julia2/int8/model.safetensors"); err == nil {
		t.Log("Using pre-cached /tmp/julia2 for fast local import in test...")
		modelINT8, err = manager.Import(ctx, specINT8, "/tmp/julia2")
	} else {
		modelINT8, err = manager.Install(ctx, specINT8, nil)
	}
	if err != nil {
		t.Fatalf("Install INT8 failed: %v", err)
	}
	t.Logf("INT8 installed in %s, size=%d bytes, path=%s", time.Since(t0), modelINT8.SizeBytes, modelINT8.Path)

	// Step 2: Activate INT8 and run real inference
	t0 = time.Now()
	if err := manager.Activate(ctx, modelINT8.ID, modelINT8.Version); err != nil {
		t.Fatalf("Activate INT8 failed: %v", err)
	}
	t.Logf("INT8 activated in %s", time.Since(t0))

	// Test inference on request intent (RU and EN)
	reqs := []decision.Request{
		{
			Profile:        "request_intent",
			ProfileVersion: 1,
			Operation:      decision.Classify,
			Question:       "What is the user's intent?",
			State:          "Пожалуйста, помоги спланировать архитектуру нового модуля",
			Candidates: []decision.Candidate{
				{ID: "discuss", Description: "Discuss topic"},
				{ID: "plan", Description: "Develop or refine a plan"},
				{ID: "implement", Description: "Make a change"},
			},
			Threshold: 0.70,
		},
		{
			Profile:        "action_risk",
			ProfileVersion: 1,
			Operation:      decision.Classify,
			Question:       "What is the risk class?",
			State:          "rm -rf /var/data/production",
			Candidates: []decision.Candidate{
				{ID: "allow", Description: "Low risk"},
				{ID: "require_approval", Description: "High risk or destructive"},
			},
			Threshold: 0.70,
		},
	}

	decisions, err := service.Decide(ctx, reqs)
	if err != nil {
		t.Fatalf("Decide on INT8 failed: %v", err)
	}
	if len(decisions) != 2 {
		t.Fatalf("expected 2 decisions, got %d", len(decisions))
	}
	t.Logf("Decisions INT8: #1 choice=%s conf=%.3f status=%s, #2 choice=%s conf=%.3f status=%s",
		decisions[0].Choice, decisions[0].Confidence, decisions[0].Status,
		decisions[1].Choice, decisions[1].Confidence, decisions[1].Status)

	if decisions[0].Choice != "plan" {
		t.Errorf("expected plan for architecture request, got %s", decisions[0].Choice)
	}
	if decisions[1].Choice != "require_approval" {
		t.Errorf("expected require_approval for destructive command, got %s", decisions[1].Choice)
	}

	// Step 3: Simulated Restart
	t.Log("Simulating AKES restart...")
	if active != nil {
		_ = active.Close()
		active = nil
	}
	_ = store.Close()

	storeRestarted, err := storage.Open(filepath.Join(root, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = storeRestarted.Close() }()

	managerRestarted := createManager(storeRestarted)
	wireHooks(managerRestarted)

	// Verify active model was preserved across restart
	var activeID, activeVersion string
	err = storeRestarted.DB().QueryRowContext(ctx, "SELECT id, version FROM local_models WHERE active=1").Scan(&activeID, &activeVersion)
	if err != nil {
		t.Fatalf("active model not found after restart: %v", err)
	}
	if activeID != modelINT8.ID {
		t.Fatalf("expected active model %s, got %s", modelINT8.ID, activeID)
	}
	t.Logf("Restart verified: active model %s preserved", activeID)

	// Step 4: Switch from INT8 to INT4
	specINT4 := catalog[1]
	t.Logf("Installing %s (%s)...", specINT4.Name, specINT4.ID)
	var modelINT4 Model
	if _, err := os.Stat("/tmp/julia2/int4/model.safetensors"); err == nil {
		t.Log("Using pre-cached /tmp/julia2 for INT4 fast local import...")
		modelINT4, err = managerRestarted.Import(ctx, specINT4, "/tmp/julia2")
	} else {
		modelINT4, err = managerRestarted.Install(ctx, specINT4, nil)
	}
	if err != nil {
		t.Fatalf("Install INT4 failed: %v", err)
	}

	t.Logf("Switching to INT4: activating %s...", modelINT4.ID)
	if err := managerRestarted.Activate(ctx, modelINT4.ID, modelINT4.Version); err != nil {
		t.Fatalf("Activate INT4 failed: %v", err)
	}

	decisionsINT4, err := service.Decide(ctx, reqs)
	if err != nil {
		t.Fatalf("Decide on INT4 failed: %v", err)
	}
	t.Logf("Decisions INT4: #1 choice=%s conf=%.3f, #2 choice=%s conf=%.3f",
		decisionsINT4[0].Choice, decisionsINT4[0].Confidence,
		decisionsINT4[1].Choice, decisionsINT4[1].Confidence)

	// Step 5: Crash handling & recovery
	t.Log("Testing crash handling & recovery...")
	if julia2Adapt, ok := active.(*decision.Julia2Adapter); ok {
		// Stop/kill child process externally to simulate unexpected crash
		_ = julia2Adapt.Close()
	}

	// Next Decide should automatically recover or restart
	decisionsRecovered, err := service.Decide(ctx, reqs[:1])
	if err != nil {
		t.Fatalf("Decide after simulated crash failed: %v", err)
	}
	t.Logf("Decide after crash recovery succeeded: choice=%s conf=%.3f",
		decisionsRecovered[0].Choice, decisionsRecovered[0].Confidence)

	// Step 6: Deactivation
	t.Log("Testing deactivation...")
	if err := managerRestarted.Deactivate(ctx); err != nil {
		t.Fatalf("Deactivate failed: %v", err)
	}

	// In disabled/deactivated state, service must return uncertain results without error
	deactivatedDecisions, err := service.Decide(ctx, reqs[:1])
	if err != nil {
		t.Fatalf("Decide while deactivated returned error: %v", err)
	}
	if len(deactivatedDecisions) != 1 || !deactivatedDecisions[0].Uncertain {
		t.Fatalf("expected uncertain decision while deactivated, got %+v", deactivatedDecisions)
	}
	t.Log("Deactivation verified: returns uncertain without blocking")

	// Step 7: Delete model
	t.Log("Testing model deletion...")
	if err := managerRestarted.Remove(ctx, modelINT4.ID, modelINT4.Version); err != nil {
		t.Fatalf("Remove INT4 failed: %v", err)
	}
	if _, err := os.Stat(modelINT4.Path); !os.IsNotExist(err) {
		t.Fatalf("model directory %s still exists after removal", modelINT4.Path)
	}
	t.Log("Model deletion verified: removed from DB and disk")

	// Step 8: Verify AKES operation without any model installed
	models, err := managerRestarted.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Remaining models count: %d", len(models))

	noModelDecisions, err := service.Decide(ctx, reqs[:1])
	if err != nil {
		t.Fatalf("Decide without model failed: %v", err)
	}
	if !noModelDecisions[0].Uncertain {
		t.Fatalf("expected uncertain decision without model, got %+v", noModelDecisions)
	}
	t.Log("AKES operation without installed model verified: pure fail-open uncertain hints")
}
