package llm

import (
	"context"
	"errors"
	"strings"

	"github.com/AVP-Dev/akes/internal/config"
)

// FallbackProvider wraps a primary Provider and falls back to ordered secondary Providers
// on transient upstream failures (rate limits, 5xx, network errors), respecting paid-fallback policy.
type FallbackProvider struct {
	primary               Provider
	fallbacks             []Provider
	allowPaidAutoFallback bool
}

// NewFallbackProvider creates a FallbackProvider.
func NewFallbackProvider(primary Provider, fallbacks []Provider, allowPaidAutoFallback bool) Provider {
	if len(fallbacks) == 0 {
		return primary
	}
	return &FallbackProvider{
		primary:               primary,
		fallbacks:             fallbacks,
		allowPaidAutoFallback: allowPaidAutoFallback,
	}
}

func (f *FallbackProvider) Profile() config.LLMProfile {
	return f.primary.Profile()
}

func (f *FallbackProvider) candidates() []Provider {
	out := make([]Provider, 0, 1+len(f.fallbacks))
	out = append(out, f.primary)
	primaryPaid := f.primary.Profile().IsPaid
	for _, fb := range f.fallbacks {
		if fb == nil {
			continue
		}
		if fb.Profile().IsPaid && !primaryPaid && !f.allowPaidAutoFallback {
			continue
		}
		out = append(out, fb)
	}
	return out
}

func isFallbackEligibleError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, ErrVisionUnsupported) {
		return false
	}
	msg := strings.ToLower(err.Error())
	// Do not mask explicit auth/bad-request/content-policy errors from primary if they are user-config errors,
	// except rate limits (429), 5xx, timeouts, and transient connection failures.
	if strings.Contains(msg, "429") ||
		strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "500") ||
		strings.Contains(msg, "502") ||
		strings.Contains(msg, "503") ||
		strings.Contains(msg, "504") ||
		strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "timed out") ||
		strings.Contains(msg, "stalled") ||
		strings.Contains(msg, "llm stream error") ||
		strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "eof") {
		return true
	}
	return false
}

func (f *FallbackProvider) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	cands := f.candidates()
	var lastErr error
	for _, p := range cands {
		resp, err := p.Chat(ctx, req)
		if err == nil {
			// Keep the reported model consistent with the configured primary, even
			// when a fallback provider actually served the request, so the UI and
			// usage telemetry do not show a different model than the user selected.
			resp.Model = f.primary.Profile().ModelID
			return resp, nil
		}
		lastErr = err
		if !isFallbackEligibleError(ctx, err) {
			return ChatResponse{}, err
		}
	}
	return ChatResponse{}, lastErr
}

func (f *FallbackProvider) Stream(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (ChatResponse, error) {
	cands := f.candidates()
	var lastErr error
	for _, p := range cands {
		emitted := false
		wrappedDelta := func(d StreamDelta) {
			if d.Content != "" || d.Reasoning != "" || len(d.ToolCalls) > 0 {
				emitted = true
			}
			if onDelta != nil {
				onDelta(d)
			}
		}
		resp, err := p.Stream(ctx, req, wrappedDelta)
		if err == nil {
			// Keep the reported model consistent with the configured primary, even
			// when a fallback provider actually served the request.
			resp.Model = f.primary.Profile().ModelID
			return resp, nil
		}
		lastErr = err
		// Never switch providers mid-stream after tokens have already been emitted to the user.
		if emitted || !isFallbackEligibleError(ctx, err) {
			return resp, err
		}
	}
	return ChatResponse{}, lastErr
}
