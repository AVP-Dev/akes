package speech

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
)

func TestOpenAIASRTranscribeAndDisabledGuard(t *testing.T) {
	disabled := NewOpenAIASR(config.ASRConfig{Enabled: false}, security.NewRedactor())
	if _, err := disabled.Transcribe(context.Background(), "v.webm", strings.NewReader("abc"), "ru"); !errors.Is(err, ErrASRDisabled) {
		t.Fatalf("expected ErrASRDisabled, got %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		if r.FormValue("model") != "whisper-1" {
			t.Fatalf("unexpected model: %q", r.FormValue("model"))
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"text":     "Проверь проект авторизации",
			"language": "ru",
		})
	}))
	defer srv.Close()

	asr := NewOpenAIASR(config.ASRConfig{
		Enabled:  true,
		Provider: "openai-compatible",
		BaseURL:  srv.URL + "/v1",
		APIKey:   "mock-asr-key",
		ModelID:  "whisper-1",
	}, security.NewRedactor())

	tr, err := asr.Transcribe(context.Background(), "voice.webm", strings.NewReader("audio-bytes"), "ru")
	if err != nil {
		t.Fatal(err)
	}
	if tr.Text != "Проверь проект авторизации" {
		t.Fatalf("unexpected transcript: %+v", tr)
	}
}
