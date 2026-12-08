package llm

import (
	"context"
	"errors"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
)

type stubProvider struct {
	profile config.LLMProfile
	chatFn  func(ctx context.Context, req ChatRequest) (ChatResponse, error)
	strFn   func(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (ChatResponse, error)
}

type captureUsageHook struct{ record UsageRecord }

func (h *captureUsageHook) CheckAndReserve(context.Context, string, string, int, float64) (string, bool, string, error) {
	return "reservation", true, "", nil
}
func (h *captureUsageHook) RecordAndRelease(_ context.Context, _ string, record UsageRecord) {
	h.record = record
}

func TestMeteredProviderRecordsReportedTokenCategories(t *testing.T) {
	hook := &captureUsageHook{}
	provider := &stubProvider{
		profile: config.LLMProfile{ModelID: "provider/model"},
		chatFn: func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{Model: "provider/model", Usage: Usage{PromptTokens: 100, CompletionTokens: 20, CachedTokens: 60, ReasoningTokens: 8}}, nil
		},
	}
	resolved := ResolvedProvider{Provider: provider, ModelID: "provider/model", CostStatus: "unknown"}
	metered := meter(context.Background(), resolved, RoleTarget{Role: "conversation"}, hook)
	if _, err := metered.Chat(context.Background(), ChatRequest{}); err != nil {
		t.Fatalf("metered chat failed: %v", err)
	}
	if hook.record.InputTokens != 100 || hook.record.OutputTokens != 20 || hook.record.CachedTokens != 60 || hook.record.ReasoningTokens != 8 {
		t.Fatalf("provider-reported token categories were not metered: %+v", hook.record)
	}
}

func (s *stubProvider) Profile() config.LLMProfile { return s.profile }
func (s *stubProvider) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	return s.chatFn(ctx, req)
}
func (s *stubProvider) Stream(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (ChatResponse, error) {
	return s.strFn(ctx, req, onDelta)
}

func TestFallbackProvider_RateLimitAndPaidGuard(t *testing.T) {
	freePrimary := &stubProvider{
		profile: config.LLMProfile{ModelID: "free-1", IsPaid: false},
		chatFn: func(_ context.Context, _ ChatRequest) (ChatResponse, error) {
			return ChatResponse{}, errors.New("HTTP 429 rate limit exceeded")
		},
	}
	paidFB := &stubProvider{
		profile: config.LLMProfile{ModelID: "paid-1", IsPaid: true},
		chatFn: func(_ context.Context, _ ChatRequest) (ChatResponse, error) {
			return ChatResponse{Model: "paid-1", Content: "from paid"}, nil
		},
	}
	freeFB := &stubProvider{
		profile: config.LLMProfile{ModelID: "free-2", IsPaid: false},
		chatFn: func(_ context.Context, _ ChatRequest) (ChatResponse, error) {
			return ChatResponse{Model: "free-2", Content: "from free-2"}, nil
		},
	}

	// Paid fallback must be skipped when allowPaidAutoFallback is false.
	fp := NewFallbackProvider(freePrimary, []Provider{paidFB, freeFB}, false)
	resp, err := fp.Chat(context.Background(), ChatRequest{})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if resp.Model != "free-2" {
		t.Fatalf("expected actual fallback model in response, got %s", resp.Model)
	}
}

func TestFallbackProvider_NoMidStreamSwitch(t *testing.T) {
	emittedPrimary := &stubProvider{
		profile: config.LLMProfile{ModelID: "p1"},
		strFn: func(_ context.Context, _ ChatRequest, onDelta func(StreamDelta)) (ChatResponse, error) {
			onDelta(StreamDelta{Content: "partial"})
			return ChatResponse{}, errors.New("502 bad gateway")
		},
	}
	fb := &stubProvider{
		profile: config.LLMProfile{ModelID: "p2"},
		strFn: func(_ context.Context, _ ChatRequest, _ func(StreamDelta)) (ChatResponse, error) {
			t.Fatal("fallback must not run after stream deltas were already emitted")
			return ChatResponse{}, nil
		},
	}
	fp := NewFallbackProvider(emittedPrimary, []Provider{fb}, false)
	_, err := fp.Stream(context.Background(), ChatRequest{}, nil)
	if err == nil {
		t.Fatal("expected error when stream failed mid-flight")
	}
}

func TestFallbackProvider_StreamErrorEligibilityAndPartialPreserve(t *testing.T) {
	primaryFail := &stubProvider{
		profile: config.LLMProfile{ModelID: "p1"},
		strFn: func(_ context.Context, _ ChatRequest, _ func(StreamDelta)) (ChatResponse, error) {
			return ChatResponse{}, errors.New("LLM stream error: upstream stalled")
		},
	}
	fbOK := &stubProvider{
		profile: config.LLMProfile{ModelID: "p2"},
		strFn: func(_ context.Context, _ ChatRequest, onDelta func(StreamDelta)) (ChatResponse, error) {
			if onDelta != nil {
				onDelta(StreamDelta{Content: "from fb"})
			}
			return ChatResponse{Model: "p2", Content: "from fb"}, nil
		},
	}
	fp := NewFallbackProvider(primaryFail, []Provider{fbOK}, false)
	resp, err := fp.Stream(context.Background(), ChatRequest{}, nil)
	if err != nil || resp.Content != "from fb" || resp.Model != "p2" {
		t.Fatalf("expected fallback content and actual fallback model, got resp=%+v err=%v", resp, err)
	}

	partialPrimary := &stubProvider{
		profile: config.LLMProfile{ModelID: "p1"},
		strFn: func(_ context.Context, _ ChatRequest, onDelta func(StreamDelta)) (ChatResponse, error) {
			if onDelta != nil {
				onDelta(StreamDelta{Content: "half answer"})
			}
			return ChatResponse{Model: "p1", Content: "half answer"}, errors.New("read stream: unexpected EOF")
		},
	}
	fpPartial := NewFallbackProvider(partialPrimary, []Provider{fbOK}, false)
	partialResp, partialErr := fpPartial.Stream(context.Background(), ChatRequest{}, nil)
	if partialErr == nil || partialResp.Content != "half answer" {
		t.Fatalf("expected partial response preserved on mid-stream error, got resp=%+v err=%v", partialResp, partialErr)
	}
}
