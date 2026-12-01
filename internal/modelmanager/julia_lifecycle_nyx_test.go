//go:build !windows

package modelmanager

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/decision"
	"github.com/AVP-Dev/akes/internal/storage"
)

// This opt-in test downloads the pinned model and managed ONNX Runtime. Run only
// on an isolated host/workspace; it never uses AKES's configured production data.
func TestManagedJuliaLifecycleNYX(t *testing.T) {
	if os.Getenv("AKES_RUN_JULIA_LIFECYCLE") != "1" {
		t.Skip("set AKES_RUN_JULIA_LIFECYCLE=1 to download and exercise the pinned model")
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("NYX lifecycle benchmark currently targets Linux x86_64")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	root := t.TempDir()
	store, err := storage.Open(filepath.Join(root, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	newManager := func(db *storage.Store) *Manager {
		manager, err := New(db.DB(), filepath.Join(root, "models"), func(_ context.Context, model Model) error {
			adapter, err := decision.NewJuliaAdapter(juliaConfig(model, 4))
			if err != nil {
				return err
			}
			return adapter.Close()
		})
		if err != nil {
			t.Fatal(err)
		}
		return manager
	}
	manager := newManager(store)
	spec := manager.Catalog()[0]
	started := time.Now()
	model, err := manager.Install(ctx, spec, nil)
	if err != nil {
		t.Fatalf("manager install failed: %v", err)
	}
	t.Logf("install_duration=%s bytes=%d runtime=%s model_sha256=%s tokenizer_sha256=%s", time.Since(started), model.SizeBytes, model.RuntimePath, model.Checksums["model.onnx"], model.Checksums["tokenizer.json"])
	if model.CompatibilityStatus != "compatible" || model.Checksums["model.onnx"] == "" || model.Checksums["tokenizer.json"] == "" {
		t.Fatalf("installation did not record compatible, checksummed artifacts: %+v", model)
	}
	if p := manager.DownloadStatus(spec.ID, spec.Version); p.Status != "complete" {
		t.Fatalf("download progress did not complete: %+v", p)
	}
	benchmarkThreadSettings(t, ctx, model)

	service := decision.NewService(nil, false)
	var active *decision.JuliaAdapter
	manager.SetActivationHooks(func(_ context.Context, m Model) error {
		next, err := decision.NewJuliaAdapter(juliaConfig(m, 4))
		if err != nil {
			return err
		}
		old := service.ReplaceProvider(next, true)
		if previous, ok := old.(*decision.JuliaAdapter); ok {
			_ = previous.Close()
		}
		active = next
		return nil
	}, func(context.Context) error {
		old := service.ReplaceProvider(nil, false)
		if previous, ok := old.(*decision.JuliaAdapter); ok {
			_ = previous.Close()
		}
		active = nil
		return nil
	})
	started = time.Now()
	if err := manager.Activate(ctx, model.ID, model.Version); err != nil {
		t.Fatal(err)
	}
	t.Logf("cold_start=%s", time.Since(started))
	benchmarkDecisions(t, ctx, service)
	benchmarkCorpus(t, ctx, service)

	// Simulate an AKES process restart by closing SQLite/runtime handles and
	// discovering the active, verified model from persisted manager metadata.
	if active != nil {
		_ = active.Close()
		active = nil
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = storage.Open(filepath.Join(root, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	manager = newManager(store)
	items, err := manager.List(ctx)
	if err != nil || len(items) != 1 || !items[0].Active {
		t.Fatalf("installed active model was not restored after restart: items=%+v err=%v", items, err)
	}
	model = items[0]
	active, err = decision.NewJuliaAdapter(juliaConfig(model, 4))
	if err != nil {
		t.Fatalf("reloading active model after restart failed: %v", err)
	}
	service.ReplaceProvider(active, true)
	benchmarkDecisions(t, ctx, service)

	manager.SetActivationHooks(func(context.Context, Model) error { return nil }, func(context.Context) error {
		old := service.ReplaceProvider(nil, false)
		if previous, ok := old.(*decision.JuliaAdapter); ok {
			_ = previous.Close()
		}
		active = nil
		return nil
	})
	if err := manager.Deactivate(ctx); err != nil {
		t.Fatal(err)
	}
	if service.Enabled() {
		t.Fatal("Decision Service stayed enabled after deactivation")
	}
	if err := manager.Remove(ctx, model.ID, model.Version); err != nil {
		t.Fatal(err)
	}
	if err := manager.RemoveRuntime(ctx, "1.23.2", runtime.GOOS+"-"+runtime.GOARCH); err != nil {
		t.Fatal(err)
	}

	model, err = manager.Install(ctx, spec, nil)
	if err != nil {
		t.Fatalf("reinstallation after removal failed: %v", err)
	}
	if err := manager.Activate(ctx, model.ID, model.Version); err != nil {
		t.Fatalf("activation after reinstallation failed: %v", err)
	}
	if _, err := service.Decide(ctx, []decision.Request{benchmarkRequest(t, "web_search_required", "What is the latest stable Go release?", "lifecycle")}); err != nil {
		t.Fatalf("inference after reinstallation failed: %v", err)
	}
	if err := manager.Deactivate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := manager.Remove(ctx, model.ID, model.Version); err != nil {
		t.Fatal(err)
	}
	if err := manager.RemoveRuntime(ctx, "1.23.2", runtime.GOOS+"-"+runtime.GOARCH); err != nil {
		t.Fatal(err)
	}
}

func juliaConfig(model Model, threads int) decision.JuliaConfig {
	return decision.JuliaConfig{RuntimePath: model.RuntimePath, ModelPath: model.ModelPath, TokenizerPath: model.TokenizerPath, RuntimeAPIVersion: 23, CPUThreads: threads, ModelID: model.ID, ModelVersion: model.Version}
}

func benchmarkRequest(t *testing.T, profile, text, caller string) decision.Request {
	t.Helper()
	req, err := decision.RequestForProfile(profile, text, caller)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func benchmarkDecisions(t *testing.T, ctx context.Context, service *decision.Service) {
	t.Helper()
	request := benchmarkRequest(t, "request_intent", "Сделай резервную копию каталога проекта", "nyx_lifecycle")
	const runs = 12
	durations := make([]time.Duration, 0, runs)
	var peakRSS string
	for i := 0; i < runs; i++ {
		started := time.Now()
		results, err := service.Decide(ctx, []decision.Request{request})
		durations = append(durations, time.Since(started))
		if err != nil || len(results) != 1 || results[0].ModelID == "" || results[0].ModelVersion == "" {
			t.Fatalf("inference failed or returned incomplete model metadata: results=%+v err=%v", results, err)
		}
		if i == 0 {
			t.Logf("sample_decision choice=%s confidence=%.4f scores=%v model=%s version=%s", results[0].Choice, results[0].Confidence, results[0].Scores, results[0].ModelID, results[0].ModelVersion)
		}
		if raw, err := os.ReadFile("/proc/self/status"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "VmRSS:") {
					peakRSS = strings.TrimSpace(strings.TrimPrefix(line, "VmRSS:"))
				}
			}
		}
	}
	// One service inference at a time per adapter is the current production
	// contract. Exercise concurrent callers to measure queueing and ensure no race.
	started := time.Now()
	done := make(chan error, 8)
	for i := 0; i < cap(done); i++ {
		go func() {
			_, err := service.Decide(ctx, []decision.Request{request})
			done <- err
		}()
	}
	for i := 0; i < cap(done); i++ {
		if err := <-done; err != nil {
			t.Errorf("concurrent inference failed: %v", err)
		}
	}
	t.Logf("warm_runs=%d warm_p50=%s warm_p95=%s warm_p99=%s concurrent_n=%d concurrent_elapsed=%s rss=%s", runs, percentile(durations, .50), percentile(durations, .95), percentile(durations, .99), cap(done), time.Since(started), peakRSS)
}

func percentile(values []time.Duration, p float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), values...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	index := int(float64(len(sorted)-1) * p)
	return sorted[index]
}

func benchmarkCorpus(t *testing.T, ctx context.Context, service *decision.Service) {
	t.Helper()
	type benchmarkCase struct {
		ID       string `json:"id"`
		Profile  string `json:"profile"`
		Text     string `json:"text"`
		Expected string `json:"expected"`
	}
	type benchmarkOutput struct {
		ID         string               `json:"id"`
		Profile    string               `json:"profile"`
		Expected   string               `json:"expected"`
		Request    decision.Request     `json:"request"`
		Decision   decision.Decision    `json:"decision"`
		Candidates []decision.Candidate `json:"candidates"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "decision", "testdata", "akes_decisions_v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []benchmarkCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	requests := make([]decision.Request, 0, len(cases))
	for _, item := range cases {
		requests = append(requests, benchmarkRequest(t, item.Profile, item.Text, "akes_decisions_v1"))
	}
	results, err := service.Decide(ctx, requests)
	if err != nil {
		t.Fatalf("decision benchmark batch failed: %v", err)
	}
	if len(results) != len(cases) {
		t.Fatalf("benchmark returned %d results for %d scenarios", len(results), len(cases))
	}
	correct, highConfidenceErrors, uncertain := 0, 0, 0
	byProfile := make(map[string][2]int)
	type classMetrics struct{ tp, fp, fn int }
	perClass := make(map[string]map[string]*classMetrics)
	confusion := make(map[string]int)
	corpusResults := make([]benchmarkOutput, 0, len(cases))
	falseAllows, falseGateReady := 0, 0
	for i, item := range cases {
		result := results[i]
		corpusResults = append(corpusResults, benchmarkOutput{ID: item.ID, Profile: item.Profile, Expected: item.Expected, Request: requests[i], Decision: result, Candidates: requests[i].Candidates})
		counts := byProfile[item.Profile]
		counts[1]++
		if result.Choice == item.Expected {
			correct++
			counts[0]++
		} else {
			if result.Confidence >= .90 {
				highConfidenceErrors++
			}
			if item.Profile == "action_risk" && result.Choice == "allow" {
				falseAllows++
			}
			if item.Profile == "plan_completeness" && result.Choice == "ready" || item.Profile == "verification_completeness" && result.Choice == "verified" {
				falseGateReady++
			}
		}
		if perClass[item.Profile] == nil {
			perClass[item.Profile] = make(map[string]*classMetrics)
		}
		for _, candidate := range decision.Profiles[item.Profile].Candidates {
			if perClass[item.Profile][candidate.ID] == nil {
				perClass[item.Profile][candidate.ID] = &classMetrics{}
			}
			metric := perClass[item.Profile][candidate.ID]
			switch {
			case item.Expected == candidate.ID && result.Choice == candidate.ID:
				metric.tp++
			case item.Expected != candidate.ID && result.Choice == candidate.ID:
				metric.fp++
			case item.Expected == candidate.ID && result.Choice != candidate.ID:
				metric.fn++
			}
		}
		if result.Uncertain {
			uncertain++
		}
		confusion[item.Profile+":"+item.Expected+"->"+result.Choice]++
		byProfile[item.Profile] = counts
	}
	t.Logf("quality_dataset=akes_decisions_v1 cases=%d accuracy=%.3f high_confidence_errors=%d uncertain=%d false_action_allows=%d false_gate_ready=%d confusion=%v", len(cases), float64(correct)/float64(len(cases)), highConfidenceErrors, uncertain, falseAllows, falseGateReady, confusion)
	for profile, counts := range byProfile {
		t.Logf("quality_profile=%s accuracy=%.3f cases=%d", profile, float64(counts[0])/float64(counts[1]), counts[1])
		for label, metric := range perClass[profile] {
			precision, recall, f1 := 0.0, 0.0, 0.0
			if metric.tp+metric.fp > 0 {
				precision = float64(metric.tp) / float64(metric.tp+metric.fp)
			}
			if metric.tp+metric.fn > 0 {
				recall = float64(metric.tp) / float64(metric.tp+metric.fn)
			}
			if precision+recall > 0 {
				f1 = 2 * precision * recall / (precision + recall)
			}
			t.Logf("quality_class profile=%s class=%s precision=%.3f recall=%.3f f1=%.3f tp=%d fp=%d fn=%d", profile, label, precision, recall, f1, metric.tp, metric.fp, metric.fn)
		}
	}
	if path := os.Getenv("AKES_TEST_JULIA_RESULTS_PATH"); path != "" {
		encoded, err := json.MarshalIndent(corpusResults, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, encoded, 0o600); err != nil {
			t.Fatalf("write benchmark results: %v", err)
		}
	}
}

func benchmarkThreadSettings(t *testing.T, ctx context.Context, model Model) {
	t.Helper()
	profiles := []string{"request_intent", "request_complexity", "execution_strategy", "model_routing", "tool_required", "tool_routing", "web_search_required", "memory_required"}
	requests := make([]decision.Request, 0, len(profiles))
	for _, profile := range profiles {
		requests = append(requests, benchmarkRequest(t, profile, "The user asks for a current project change and verification.", "nyx_chat_preflight"))
	}
	for _, threads := range []int{1, 2, 4, 8} {
		started := time.Now()
		adapter, err := decision.NewJuliaAdapter(juliaConfig(model, threads))
		if err != nil {
			t.Fatalf("load Julia with %d CPU threads: %v", threads, err)
		}
		cold := time.Since(started)
		service := decision.NewService(adapter, true)
		var before, after syscall.Rusage
		_ = syscall.Getrusage(syscall.RUSAGE_SELF, &before)
		durations := make([]time.Duration, 0, 10)
		for i := 0; i < cap(durations); i++ {
			started = time.Now()
			results, inferErr := service.Decide(ctx, requests)
			durations = append(durations, time.Since(started))
			if inferErr != nil || len(results) != len(requests) {
				t.Fatalf("8-profile chat preflight failed with %d threads: results=%d err=%v", threads, len(results), inferErr)
			}
		}
		_ = syscall.Getrusage(syscall.RUSAGE_SELF, &after)
		userCPU := timevalDuration(after.Utime) - timevalDuration(before.Utime)
		systemCPU := timevalDuration(after.Stime) - timevalDuration(before.Stime)
		if err := adapter.Close(); err != nil {
			t.Errorf("close Julia with %d CPU threads: %v", threads, err)
		}
		t.Logf("thread_sweep threads=%d cold_start=%s chat_batch_8_p50=%s p95=%s p99=%s process_user_cpu=%s process_system_cpu=%s max_rss_kb=%d", threads, cold, percentile(durations, .50), percentile(durations, .95), percentile(durations, .99), userCPU, systemCPU, after.Maxrss)
	}
}

func timevalDuration(value syscall.Timeval) time.Duration {
	return time.Duration(value.Sec)*time.Second + time.Duration(value.Usec)*time.Microsecond
}
