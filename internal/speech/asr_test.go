package speech

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/security"
)

type mockFmtLLM struct {
	reply string
	err   error
}

func (m mockFmtLLM) Profile() config.LLMProfile { return config.LLMProfile{ModelID: "fmt"} }
func (m mockFmtLLM) Chat(_ context.Context, _ llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{Content: m.reply}, m.err
}
func (m mockFmtLLM) Stream(ctx context.Context, req llm.ChatRequest, _ func(llm.StreamDelta)) (llm.ChatResponse, error) {
	return m.Chat(ctx, req)
}

func TestOpenAIASRValidationRetryPromptAndNormalization(t *testing.T) {
	red := security.NewRedactor("sk-super-secret-value")

	// 1. Disabled guard
	disabled := NewOpenAIASR(config.ASRConfig{Enabled: false}, red)
	if _, err := disabled.Transcribe(context.Background(), "v.webm", strings.NewReader("abc"), "ru"); !errors.Is(err, ErrASRDisabled) {
		t.Fatalf("expected ErrASRDisabled, got %v", err)
	}

	// 2. Empty audio and unsupported container rejected cleanly
	cfg := config.ASRConfig{Enabled: true, Provider: "openai-compatible", BaseURL: "http://127.0.0.1:1/v1", ModelID: "whisper-1", AllowPrivateNetwork: true}
	guardASR := NewOpenAIASR(cfg, red)
	if _, err := guardASR.Transcribe(context.Background(), "voice.m4a", strings.NewReader(""), "ru"); !errors.Is(err, ErrEmptyAudio) {
		t.Fatalf("expected ErrEmptyAudio, got %v", err)
	}
	if _, err := guardASR.Transcribe(context.Background(), "script.sh", strings.NewReader("abc"), "ru"); !errors.Is(err, ErrUnsupportedAudio) {
		t.Fatalf("expected ErrUnsupportedAudio, got %v", err)
	}

	// 3. Prompt sanitization excludes secrets, includes safe RU/EN hints; 503 retries cleanly to 200
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			http.NotFound(w, r)
			return
		}
		if atomic.AddInt32(&attempts, 1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("temporary overload"))
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		p := r.FormValue("prompt")
		if !strings.Contains(p, "AKES") || !strings.Contains(p, "DemoProj") || strings.Contains(p, "sk-super-secret-value") || strings.Contains(p, ".env") {
			t.Fatalf("unexpected ASR prompt sanitization: %q", p)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"text":     "ээ не удаляй порт 8080 в проекте DemoProj",
			"language": "ru",
		})
	}))
	defer srv.Close()

	cfg.BaseURL = srv.URL + "/v1"
	cfg.APIKey = "mock-asr-key"
	asr := NewOpenAIASR(cfg, red)

	// 4a. Safe formatter preserves numbers + negation and removes hesitation "ээ"
	tr, err := asr.TranscribeWithOptions(context.Background(), TranscribeOptions{
		Filename:  "voice.m4a",
		Audio:     strings.NewReader("m4a-audio-bytes"),
		Language:  "ru",
		Hints:     []string{"DemoProj", ".env", "KEY=sk-super-secret-value"},
		Normalize: true,
		Formatter: mockFmtLLM{reply: "Не удаляй порт 8080 в проекте DemoProj."},
	})
	if err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&attempts) != 2 {
		t.Fatalf("expected retry on 503->200 (2 attempts), got %d", attempts)
	}
	if !tr.Formatted || tr.RawText != "ээ не удаляй порт 8080 в проекте DemoProj" || tr.Text != "Не удаляй порт 8080 в проекте DemoProj." {
		t.Fatalf("unexpected formatted transcript: %+v", tr)
	}

	// 4b. Unsafe formatter that drops negation or mutates port 8080 MUST fall back to RawText!
	trFlip, err := asr.TranscribeWithOptions(context.Background(), TranscribeOptions{
		Filename:  "voice.webm",
		Audio:     strings.NewReader("webm-bytes"),
		Language:  "ru",
		Hints:     []string{"DemoProj"},
		Normalize: true,
		Formatter: mockFmtLLM{reply: "Удали порт 9090 в проекте DemoProj."},
	})
	if err != nil {
		t.Fatal(err)
	}
	if trFlip.Formatted || !trFlip.FormattingFallback || trFlip.Text != trFlip.RawText {
		t.Fatalf("expected fallback to RawText when formatter mutated number/negation, got %+v", trFlip)
	}
}
