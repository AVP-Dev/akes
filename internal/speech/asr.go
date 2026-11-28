package speech

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
)

var (
	ErrASRDisabled   = errors.New("ASR voice transcription is disabled in settings")
	ErrASRKeyMissing = errors.New("ASR API key is not configured")
)

// Transcript holds the text recognized by an ASR provider.
type Transcript struct {
	Text     string `json:"text"`
	Language string `json:"language,omitempty"`
}

// Provider abstracts external speech-to-text services.
type Provider interface {
	Enabled() bool
	Transcribe(ctx context.Context, filename string, audio io.Reader, language string) (Transcript, error)
}

// OpenAIASR implements Provider via an OpenAI-compatible `/audio/transcriptions` multipart endpoint.
type OpenAIASR struct {
	cfg      config.ASRConfig
	apiKey   string
	client   *http.Client
	redactor *security.Redactor
}

func NewOpenAIASR(cfg config.ASRConfig, redactor *security.Redactor) *OpenAIASR {
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	key := config.ResolveSecret(cfg.APIKey, cfg.APIKeyEnv)
	if redactor != nil && key != "" {
		redactor.AddSecrets(key)
	}
	return &OpenAIASR{
		cfg:      cfg,
		apiKey:   key,
		client:   &http.Client{Timeout: timeout},
		redactor: redactor,
	}
}

func (a *OpenAIASR) Enabled() bool {
	return a.cfg.Enabled
}

func (a *OpenAIASR) Transcribe(ctx context.Context, filename string, audio io.Reader, language string) (Transcript, error) {
	if !a.cfg.Enabled {
		return Transcript{}, ErrASRDisabled
	}
	if strings.TrimSpace(a.apiKey) == "" && !strings.HasPrefix(a.cfg.BaseURL, "http://127.0.0.1") && !strings.HasPrefix(a.cfg.BaseURL, "http://localhost") {
		return Transcript{}, ErrASRKeyMissing
	}
	if filename == "" {
		filename = "voice.webm"
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return Transcript{}, err
	}
	if _, err := io.Copy(fw, io.LimitReader(audio, 25*1024*1024)); err != nil {
		return Transcript{}, err
	}
	model := a.cfg.ModelID
	if model == "" {
		model = "whisper-1"
	}
	_ = mw.WriteField("model", model)
	lang := strings.TrimSpace(language)
	if lang == "" {
		lang = strings.TrimSpace(a.cfg.Language)
	}
	if lang != "" && lang != "auto" {
		_ = mw.WriteField("language", lang)
	}
	if err := mw.Close(); err != nil {
		return Transcript{}, err
	}

	endpoint := strings.TrimRight(a.cfg.BaseURL, "/") + "/audio/transcriptions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return Transcript{}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if a.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+a.apiKey)
	}

	resp, err := a.client.Do(req)
	if err != nil {
		if a.redactor != nil {
			return Transcript{}, errors.New(a.redactor.Redact(err.Error()))
		}
		return Transcript{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return Transcript{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if a.redactor != nil {
			msg = a.redactor.Redact(msg)
		}
		return Transcript{}, fmt.Errorf("ASR HTTP %d: %s", resp.StatusCode, msg)
	}

	var parsed struct {
		Text     string `json:"text"`
		Language string `json:"language"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Transcript{}, fmt.Errorf("decode ASR response: %w", err)
	}
	return Transcript{Text: strings.TrimSpace(parsed.Text), Language: parsed.Language}, nil
}
