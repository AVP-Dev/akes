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
	"path/filepath"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/providerhttp"
	"github.com/AVP-Dev/akes/internal/security"
)

const MaxAudioUploadBytes = 25 * 1024 * 1024

var (
	ErrASRDisabled        = errors.New("ASR voice transcription is disabled in settings")
	ErrASRKeyMissing      = errors.New("ASR API key is not configured")
	ErrEmptyAudio         = errors.New("audio recording is empty")
	ErrAudioTooLarge      = errors.New("audio recording exceeds 25 MiB limit")
	ErrUnsupportedAudio   = errors.New("unsupported audio container/extension")
	allowedAudioExtension = map[string]bool{
		".webm": true,
		".ogg":  true,
		".opus": true,
		".mp4":  true,
		".m4a":  true,
		".mp3":  true,
		".mpeg": true,
		".mpga": true,
		".wav":  true,
		".flac": true,
		".aac":  true,
	}
)

// Transcript holds both raw ASR text and optional normalized output.
type Transcript struct {
	Text               string `json:"text"`
	RawText            string `json:"raw_text"`
	NormalizedText     string `json:"normalized_text,omitempty"`
	Formatted          bool   `json:"formatted"`
	FormattingFallback bool   `json:"formatting_fallback,omitempty"`
	Language           string `json:"language,omitempty"`
}

// TranscribeOptions configures ASR recognition, safe vocabulary hints, and optional post-formatting.
type TranscribeOptions struct {
	Filename  string
	Audio     io.Reader
	Language  string
	Hints     []string
	Normalize bool
	Formatter llm.Provider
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
		cfg:    cfg,
		apiKey: key,
		client: security.NewSafeHTTPClient(security.OutboundPolicy{
			AllowPrivateNetwork:   cfg.AllowPrivateNetwork,
			AllowPlainHTTP:        cfg.AllowPrivateNetwork,
			EnforceLocalAllowlist: cfg.EnforceLocalAllowlist,
			AllowedLocalEndpoints: cfg.AllowedLocalEndpoints,
			Timeout:               timeout,
		}),
		redactor: redactor,
	}
}

func (a *OpenAIASR) Enabled() bool {
	return a.cfg.Enabled
}

// Transcribe satisfies Provider with technical RU/EN prompting enabled and raw output returned.
func (a *OpenAIASR) Transcribe(ctx context.Context, filename string, audio io.Reader, language string) (Transcript, error) {
	return a.TranscribeWithOptions(ctx, TranscribeOptions{
		Filename: filename,
		Audio:    audio,
		Language: language,
	})
}

// TranscribeWithOptions validates audio payload, runs multipart ASR with bounded retry on
// transient errors, passes RU/EN technical context prompts, and optionally formats raw text.
func (a *OpenAIASR) TranscribeWithOptions(ctx context.Context, opts TranscribeOptions) (Transcript, error) {
	if !a.cfg.Enabled {
		return Transcript{}, ErrASRDisabled
	}
	if strings.TrimSpace(a.apiKey) == "" && !strings.HasPrefix(a.cfg.BaseURL, "http://127.0.0.1") && !strings.HasPrefix(a.cfg.BaseURL, "http://localhost") && !(a.cfg.AllowPrivateNetwork && security.IsPrivateEndpoint(a.cfg.BaseURL)) {
		return Transcript{}, ErrASRKeyMissing
	}
	if opts.Audio == nil {
		return Transcript{}, ErrEmptyAudio
	}
	filename := strings.TrimSpace(filepath.Base(opts.Filename))
	if filename == "" || filename == "." {
		filename = "voice.webm"
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if !allowedAudioExtension[ext] {
		return Transcript{}, fmt.Errorf("%w: %s", ErrUnsupportedAudio, ext)
	}

	audioBytes, err := io.ReadAll(io.LimitReader(opts.Audio, MaxAudioUploadBytes+1))
	if err != nil {
		return Transcript{}, err
	}
	if len(audioBytes) == 0 {
		return Transcript{}, ErrEmptyAudio
	}
	if len(audioBytes) > MaxAudioUploadBytes {
		return Transcript{}, ErrAudioTooLarge
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return Transcript{}, err
	}
	if _, err := fw.Write(audioBytes); err != nil {
		return Transcript{}, err
	}

	model := a.cfg.ModelID
	if model == "" {
		model = "whisper-1"
	}
	_ = mw.WriteField("model", model)

	lang := strings.TrimSpace(opts.Language)
	if lang == "" {
		lang = strings.TrimSpace(a.cfg.Language)
	}
	if lang != "" && lang != "auto" {
		_ = mw.WriteField("language", lang)
	}
	prompt := BuildTechnicalASRPrompt(opts.Hints, a.redactor)
	if prompt != "" {
		_ = mw.WriteField("prompt", prompt)
	}
	if err := mw.Close(); err != nil {
		return Transcript{}, err
	}

	endpoint := strings.TrimRight(a.cfg.BaseURL, "/") + "/audio/transcriptions"
	rawResp, err := a.postWithRetry(ctx, endpoint, mw.FormDataContentType(), body.Bytes())
	if err != nil {
		return Transcript{}, err
	}

	var parsed struct {
		Text     string `json:"text"`
		Language string `json:"language"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return Transcript{}, fmt.Errorf("decode ASR response: %w", err)
	}

	rawText := strings.TrimSpace(parsed.Text)
	tr := Transcript{
		Text:     rawText,
		RawText:  rawText,
		Language: parsed.Language,
	}
	if opts.Normalize && rawText != "" {
		norm, ok, fb := NormalizeTranscript(ctx, opts.Formatter, a.redactor, rawText, opts.Hints)
		if ok {
			tr.Text = norm
			tr.NormalizedText = norm
			tr.Formatted = true
		} else {
			tr.FormattingFallback = fb
		}
	}
	return tr, nil
}

func (a *OpenAIASR) postWithRetry(ctx context.Context, endpoint, contentType string, payload []byte) ([]byte, error) {
	var lastErr error
	var retryAfter time.Duration
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(max(retryAfter, 250*time.Millisecond<<(attempt-1)))
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", contentType)
		if a.apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+a.apiKey)
		}

		resp, err := a.client.Do(req)
		if err != nil {
			if errors.Is(err, providerhttp.ErrRetryBudget) || errors.Is(err, providerhttp.ErrQueueFull) {
				return nil, err
			}
			lastErr = err
			if a.redactor != nil {
				lastErr = errors.New(a.redactor.Redact(err.Error()))
			}
			continue
		}
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		_ = resp.Body.Close()
		if rErr != nil {
			lastErr = rErr
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return raw, nil
		}
		lastErr = fmt.Errorf("ASR HTTP %d", resp.StatusCode)
		retryAfter = providerhttp.RetryAfter(resp.Header.Get("Retry-After"))

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			continue
		}
		return nil, lastErr
	}
	return nil, lastErr
}
