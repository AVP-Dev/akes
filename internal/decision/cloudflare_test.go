package decision

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/storage"
)

func openTestBudgetDB(t *testing.T) (*storage.Store, *BudgetTracker) {
	t.Helper()
	st, err := storage.Open(filepath.Join(t.TempDir(), "akes-test.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, NewBudgetTracker(st.DB())
}

func TestCloudflareSystemOneBatchingAndMapping(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		if r.Header.Get("Authorization") != "Bearer cf-secret-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req systemOneRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if len(req.Questions) != 3 {
			t.Fatalf("expected 3 batched questions, got %d", len(req.Questions))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"success": true,
			"result": {
				"model": "@cf/cloudflare/clef-flash",
				"answers": {
					"q0": {"type": "choice", "choice": "implement", "confidence": 0.92, "probabilities": {"discuss": 0.03, "plan": 0.05, "implement": 0.92, "execute": 0.0}},
					"q1": {"type": "noul", "noul": 0.88},
					"q2": {"type": "score", "score": 1.8, "confidence": 0.85, "probabilities": [0.05, 0.10, 0.85]}
				},
				"usage": {"prompt_tokens": 120}
			}
		}`))
	}))
	defer srv.Close()

	_, budget := openTestBudgetDB(t)
	prov := NewCloudflareProvider(CloudflareConfig{
		Enabled:       true,
		AccountID:     "acc-123",
		APIToken:      "cf-secret-token",
		ModelID:       DefaultCloudflareModelID,
		BaseURL:       srv.URL,
		BudgetTracker: budget,
	})

	sharedState := "User wants to implement a new feature."
	r0, _ := RequestForProfile("request_intent", sharedState, "test")
	r1, _ := RequestForProfile("memory_required", sharedState, "test")
	r2, _ := RequestForProfile("evidence_relevance", sharedState, "test")

	decs, err := prov.Decide(context.Background(), []Request{r0, r1, r2})
	if err != nil {
		t.Fatalf("Decide failed: %v", err)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("expected 1 batched HTTP call for shared state, got %d", calls)
	}
	if len(decs) != 3 {
		t.Fatalf("expected 3 decisions, got %d", len(decs))
	}
	if decs[0].Choice != "implement" || decs[0].Confidence != 0.92 {
		t.Fatalf("unexpected choice decision: %+v", decs[0])
	}
	if decs[1].Choice != "true" || decs[1].Confidence != 0.88 {
		t.Fatalf("unexpected noul decision: %+v", decs[1])
	}
	if decs[2].Choice != "strong" || decs[2].Confidence != 0.85 {
		t.Fatalf("unexpected score decision: %+v", decs[2])
	}

	bStat, err := budget.Status(context.Background(), "acc-123", BudgetPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	if bStat.UsedNeurons <= 0 || bStat.ActualRequests != 1 {
		t.Fatalf("expected recorded actual usage, got %+v", bStat)
	}
}

func TestCloudflareUnknownTariffRejected(t *testing.T) {
	_, budget := openTestBudgetDB(t)
	prov := NewCloudflareProvider(CloudflareConfig{
		Enabled:       true,
		AccountID:     "acc-123",
		APIToken:      "cf-secret-token",
		ModelID:       "@cf/cloudflare/clef", // known=false by default
		BudgetTracker: budget,
	})
	if prov.Status().State != StateModelUnavailable {
		t.Fatalf("expected StateModelUnavailable for unknown tariff, got %s", prov.Status().State)
	}
	req, _ := RequestForProfile("tool_required", "hello", "test")
	if _, err := prov.Decide(context.Background(), []Request{req}); !errors.Is(err, ErrUnknownModelTariff) {
		t.Fatalf("expected ErrUnknownModelTariff, got %v", err)
	}
}

func TestCloudflareBudgetPersistenceResetAndConcurrency(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "budget-persist.db")
	st1, err := storage.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	b1 := NewBudgetTracker(st1.DB())
	now := time.Date(2026, 12, 1, 23, 55, 0, 0, time.UTC)
	b1.SetNowFunc(func() time.Time { return now })

	policy := BudgetPolicy{DailyAllowance: 100, UsageLimitPct: 80} // effective = 80

	// Concurrent reservations: 10 goroutines each requesting 12 neurons -> at most 6 succeed (72 <= 80).
	var wg sync.WaitGroup
	var okCount int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, rErr := b1.Reserve(context.Background(), "acc-shared", 12, policy)
			if rErr == nil {
				atomic.AddInt32(&okCount, 1)
				_ = b1.Commit(context.Background(), res, nil)
			}
		}()
	}
	wg.Wait()
	if okCount != 6 {
		t.Fatalf("expected exactly 6 concurrent reservations within 80 neuron budget, got %d", okCount)
	}
	_ = st1.Close()

	// Reopen DB (simulates AKES restart) and verify persistence.
	st2, err := storage.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	b2 := NewBudgetTracker(st2.DB())
	b2.SetNowFunc(func() time.Time { return now })

	stat, err := b2.Status(context.Background(), "acc-shared", policy)
	if err != nil {
		t.Fatal(err)
	}
	if stat.UsedNeurons != 72 || !stat.Warning90Pct || !stat.EstimatedOnly {
		t.Fatalf("unexpected persisted budget status: %+v", stat)
	}
	if _, err := b2.Reserve(context.Background(), "acc-shared", 10, policy); !errors.Is(err, ErrDailyBudgetReached) {
		t.Fatalf("expected ErrDailyBudgetReached, got %v", err)
	}

	// Advance past 00:00 UTC -> automatic rollover!
	b2.SetNowFunc(func() time.Time { return now.Add(10 * time.Minute) })
	statReset, err := b2.Status(context.Background(), "acc-shared", policy)
	if err != nil {
		t.Fatal(err)
	}
	if statReset.UsedNeurons != 0 || statReset.BudgetReached {
		t.Fatalf("expected budget reset at 00:00 UTC, got %+v", statReset)
	}
}

func TestCloudflareHTTPErrorsNoRetryOnAuthAndRetryOn5xx(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		wantState ProviderState
		wantCalls int32
	}{
		{"401", http.StatusUnauthorized, `{"errors":[{"message":"invalid token"}]}`, StateAuthFailed, 1},
		{"403", http.StatusForbidden, `{"errors":[{"message":"forbidden"}]}`, StateAuthFailed, 1},
		{"404", http.StatusNotFound, `{"errors":[{"message":"model not found"}]}`, StateModelUnavailable, 1},
		{"429_quota", http.StatusTooManyRequests, `{"errors":[{"message":"daily neuron quota exceeded"}]}`, StateProviderQuotaExceeded, 1},
		{"503_retry_once", http.StatusServiceUnavailable, `{"errors":[{"message":"unavailable"}]}`, StateTemporarilyUnavailable, 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&calls, 1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, budget := openTestBudgetDB(t)
			prov := NewCloudflareProvider(CloudflareConfig{
				Enabled:       true,
				AccountID:     "acc-1",
				APIToken:      "tok-secret-12345",
				ModelID:       DefaultCloudflareModelID,
				BaseURL:       srv.URL,
				Timeout:       2 * time.Second,
				BudgetTracker: budget,
			})
			req, _ := RequestForProfile("tool_required", "test state", "test")
			_, err := prov.Decide(context.Background(), []Request{req})
			if err == nil {
				t.Fatal("expected error")
			}
			if got := atomic.LoadInt32(&calls); got != tc.wantCalls {
				t.Fatalf("expected %d calls, got %d", tc.wantCalls, got)
			}
			if st := prov.Status().State; st != tc.wantState {
				t.Fatalf("expected state %s, got %s", tc.wantState, st)
			}
		})
	}
}

func TestCloudflareTimeoutAndInvalidJSON(t *testing.T) {
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer slowSrv.Close()

	_, budget := openTestBudgetDB(t)
	prov := NewCloudflareProvider(CloudflareConfig{
		Enabled:       true,
		AccountID:     "acc-1",
		APIToken:      "tok",
		ModelID:       DefaultCloudflareModelID,
		BaseURL:       slowSrv.URL,
		Timeout:       60 * time.Millisecond,
		BudgetTracker: budget,
	})
	req, _ := RequestForProfile("tool_required", "test state", "test")
	if _, err := prov.Decide(context.Background(), []Request{req}); err == nil {
		t.Fatal("expected timeout error")
	}
	if prov.Status().State != StateTimeout {
		t.Fatalf("expected StateTimeout, got %s", prov.Status().State)
	}

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{not valid json`))
	}))
	defer badSrv.Close()

	prov.Reconfigure(CloudflareConfig{
		Enabled:       true,
		AccountID:     "acc-1",
		APIToken:      "tok",
		ModelID:       DefaultCloudflareModelID,
		BaseURL:       badSrv.URL,
		Timeout:       time.Second,
		BudgetTracker: budget,
	})
	if _, err := prov.Decide(context.Background(), []Request{req}); err == nil {
		t.Fatal("expected invalid JSON error")
	}
	if prov.Status().State != StateInvalidResponse {
		t.Fatalf("expected StateInvalidResponse, got %s", prov.Status().State)
	}
}

func TestCloudflareCircuitBreakerAndRecovery(t *testing.T) {
	var failMode atomic.Bool
	failMode.Store(true)
	var calls int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		if failMode.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"result":{"answers":{"q0":{"type":"noul","noul":0.9}}}}`))
	}))
	defer srv.Close()

	_, budget := openTestBudgetDB(t)
	prov := NewCloudflareProvider(CloudflareConfig{
		Enabled:        true,
		AccountID:      "acc-1",
		APIToken:       "tok",
		ModelID:        DefaultCloudflareModelID,
		BaseURL:        srv.URL,
		Timeout:        time.Second,
		BreakerMaxFail: 2,
		BreakerCool:    80 * time.Millisecond,
		BudgetTracker:  budget,
	})
	req, _ := RequestForProfile("tool_required", "test state", "test")
	_, _ = prov.Decide(context.Background(), []Request{req})
	_, _ = prov.Decide(context.Background(), []Request{req})
	if !prov.Status().CircuitOpen {
		t.Fatal("expected circuit breaker to open after consecutive failures")
	}

	callsBefore := atomic.LoadInt32(&calls)
	if _, err := prov.Decide(context.Background(), []Request{req}); err == nil {
		t.Fatal("expected open circuit error")
	}
	if atomic.LoadInt32(&calls) != callsBefore {
		t.Fatal("expected no HTTP calls while circuit breaker is open")
	}

	failMode.Store(false)
	time.Sleep(100 * time.Millisecond)
	decs, err := prov.Decide(context.Background(), []Request{req})
	if err != nil || len(decs) != 1 || decs[0].Choice != "true" {
		t.Fatalf("expected circuit breaker recovery, got %+v, err=%v", decs, err)
	}
	if prov.Status().CircuitOpen || prov.Status().State != StateReady {
		t.Fatalf("expected circuit closed and StateReady, got %+v", prov.Status())
	}
}

func TestRouterFallbackAndSensitiveDataGuard(t *testing.T) {
	var cloudCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&cloudCalls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	_, budget := openTestBudgetDB(t)
	cloud := NewCloudflareProvider(CloudflareConfig{
		Enabled:       true,
		AccountID:     "acc-1",
		APIToken:      "tok",
		ModelID:       DefaultCloudflareModelID,
		BaseURL:       srv.URL,
		Timeout:       time.Second,
		BudgetTracker: budget,
	})
	local := &fakeProvider{
		decisions: []Decision{{Choice: "true", Confidence: 0.91, Status: "ok", ModelID: "local-julia"}},
	}

	router := NewRouter(local, cloud, ModeCloudFirst, ProviderKindCloud, ProviderKindLocal, 5*time.Second)
	svc := NewService(router, true)

	// 1. Sensitive data must never touch cloud even in cloud_first mode.
	sensReq, _ := RequestForProfile("tool_required", "Use api_key="+"sk-"+strings.Repeat("a", 24), "test")
	decs, err := svc.Decide(context.Background(), []Request{sensReq})
	if err != nil || len(decs) != 1 || decs[0].ModelID != "local-julia" {
		t.Fatalf("expected sensitive request to route locally, got %+v, err=%v", decs, err)
	}
	if atomic.LoadInt32(&cloudCalls) != 0 {
		t.Fatalf("expected 0 cloud calls for sensitive data, got %d", cloudCalls)
	}

	// 2. Non-sensitive request in cloud_first mode falls back to local when cloud fails.
	normReq, _ := RequestForProfile("tool_required", "What is the weather?", "test")
	decs, err = svc.Decide(context.Background(), []Request{normReq})
	if err != nil || len(decs) != 1 || decs[0].ModelID != "local-julia" || decs[0].Fallback == "" {
		t.Fatalf("expected fallback to local provider, got %+v, err=%v", decs, err)
	}

	// 3. Fallback when no local model is configured -> service returns uncertain without error.
	router.SetLocal(nil)
	decs, err = svc.Decide(context.Background(), []Request{normReq})
	if err != nil || len(decs) != 1 || !decs[0].Uncertain || decs[0].Status != "unavailable" {
		t.Fatalf("expected graceful uncertain fallback without local model, got %+v, err=%v", decs, err)
	}
}

func TestCloudflareChunkingOver64QuestionsJSONStateAndCompaction(t *testing.T) {
	var calls int32
	var sawJSONState bool
	var sawCompacted bool
	var sawModelSelector string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		var rawMap map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&rawMap); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		_ = json.Unmarshal(rawMap["model"], &sawModelSelector)
		stateRaw := string(rawMap["state"])
		if len(stateRaw) > 0 && stateRaw[0] == '{' {
			sawJSONState = true
		}
		if strings.Contains(stateRaw, "[...compacted by AKES...]") {
			sawCompacted = true
		}
		var questions map[string]json.RawMessage
		_ = json.Unmarshal(rawMap["questions"], &questions)
		if len(questions) > 64 {
			t.Fatalf("expected <= 64 questions per call, got %d", len(questions))
		}
		answers := make(map[string]map[string]any, len(questions))
		for k := range questions {
			answers[k] = map[string]any{"type": "noul", "noul": 0.9}
		}
		resp := map[string]any{
			"success": true,
			"result": map[string]any{
				"model":   sawModelSelector,
				"answers": answers,
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	_, budget := openTestBudgetDB(t)
	prov := NewCloudflareProvider(CloudflareConfig{
		Enabled:       true,
		AccountID:     "acc-1",
		APIToken:      "tok",
		ModelID:       DefaultCloudflareModelID,
		ModelSelector: "clef-flash",
		ContextWindow: 1024,
		MaxQuestions:  64,
		BaseURL:       srv.URL,
		BudgetTracker: budget,
	})

	// 1. JSON object state + 65 questions -> 2 calls (64 + 1).
	jsonReqs := make([]Request, 65)
	for i := range jsonReqs {
		r, _ := RequestForProfile("tool_required", `{"intent":"deploy","env":"staging"}`, "test")
		jsonReqs[i] = r
	}
	decs, err := prov.Decide(context.Background(), jsonReqs)
	if err != nil || len(decs) != 65 {
		t.Fatalf("chunked Decide failed: len=%d err=%v", len(decs), err)
	}
	if atomic.LoadInt32(&calls) != 2 || !sawJSONState || sawModelSelector != "clef-flash" {
		t.Fatalf("expected 2 calls, JSON state, and model selector, got calls=%d json=%v model=%q", calls, sawJSONState, sawModelSelector)
	}

	// 2. Oversized text state -> compacted by AKES before sending.
	longText := strings.Repeat("A", 10000)
	longReq, _ := RequestForProfile("tool_required", longText, "test")
	if _, err := prov.Decide(context.Background(), []Request{longReq}); err != nil {
		t.Fatalf("compacted Decide failed: %v", err)
	}
	if !sawCompacted {
		t.Fatal("expected AKES to compact oversized text state before sending")
	}

	// 3. TestConnection also accounts for daily budget consumption.
	beforeStat, err := budget.Status(context.Background(), "acc-1", BudgetPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prov.TestConnection(context.Background(), DefaultCloudflareModelID); err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}
	afterStat, err := budget.Status(context.Background(), "acc-1", BudgetPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	if afterStat.UsedNeurons <= beforeStat.UsedNeurons {
		t.Fatalf("expected TestConnection to record daily budget usage: before=%v after=%v", beforeStat.UsedNeurons, afterStat.UsedNeurons)
	}
}
