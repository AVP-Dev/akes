package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
)

var (
	ErrAPIKeyMissing     = errors.New("LLM API key is not configured")
	ErrVisionUnsupported = errors.New("selected model does not support image analysis and no vision model is configured")
	ErrRateLimited       = errors.New("LLM provider rate limit exceeded")
)

// OpenAIClient implements Provider for OpenAI-compatible HTTP/SSE endpoints (including NVIDIA NIM).
type OpenAIClient struct {
	profile  config.LLMProfile
	apiKey   string
	client   *http.Client
	redactor *security.Redactor
}

// NewOpenAIClient constructs an OpenAI-compatible client from an LLMProfile.
func NewOpenAIClient(profile config.LLMProfile, redactor *security.Redactor) *OpenAIClient {
	timeout := time.Duration(profile.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	apiKey := config.ResolveSecret(profile.APIKey, profile.APIKeyEnv)
	if redactor != nil && apiKey != "" {
		redactor.AddSecrets(apiKey)
	}
	return &OpenAIClient{
		profile: profile,
		apiKey:  apiKey,
		client: security.NewSafeHTTPClient(security.OutboundPolicy{
			AllowPrivateNetwork:   profile.AllowPrivateNetwork,
			AllowPlainHTTP:        profile.AllowPrivateNetwork,
			EnforceLocalAllowlist: profile.EnforceLocalAllowlist,
			AllowedLocalEndpoints: profile.AllowedLocalEndpoints,
			Timeout:               timeout,
		}),
		redactor: redactor,
	}
}

func (c *OpenAIClient) Profile() config.LLMProfile {
	return c.profile
}

// Chat executes a non-streaming chat completion request with bounded retries on transient errors.
func (c *OpenAIClient) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	req.Stream = false
	bodyBytes, err := c.buildPayload(req)
	if err != nil {
		return ChatResponse{}, err
	}
	resp, err := c.doWithRetry(ctx, bodyBytes)
	if err != nil {
		return ChatResponse{}, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return ChatResponse{}, fmt.Errorf("read llm response: %w", err)
	}

	var parsed openAIChatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ChatResponse{}, fmt.Errorf("decode llm response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return ChatResponse{}, errors.New("llm returned empty choices")
	}
	choice := parsed.Choices[0]
	return ChatResponse{
		Model:        parsed.Model,
		Content:      choice.Message.Content,
		ToolCalls:    choice.Message.ToolCalls,
		FinishReason: choice.FinishReason,
		Usage:        parsed.Usage,
	}, nil
}

// Stream executes a streaming SSE chat completion request.
func (c *OpenAIClient) Stream(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (ChatResponse, error) {
	if !c.profile.SupportsStream {
		res, err := c.Chat(ctx, req)
		if err == nil && onDelta != nil && res.Content != "" {
			onDelta(StreamDelta{Content: res.Content, ToolCalls: res.ToolCalls, FinishReason: res.FinishReason})
		}
		return res, err
	}
	req.Stream = true
	bodyBytes, err := c.buildPayload(req)
	if err != nil {
		return ChatResponse{}, err
	}
	resp, err := c.doWithRetry(ctx, bodyBytes)
	if err != nil {
		return ChatResponse{}, err
	}
	defer resp.Body.Close()

	return parseSSEStream(ctx, resp.Body, c.profile.ModelID, onDelta)
}

func (c *OpenAIClient) buildPayload(req ChatRequest) ([]byte, error) {
	if strings.TrimSpace(c.apiKey) == "" && !c.profile.AllowPrivateNetwork && !isLocalLoopbackURL(c.profile.BaseURL) {
		return nil, ErrAPIKeyMissing
	}
	model := req.Model
	if model == "" {
		model = c.profile.ModelID
	}
	for _, m := range req.Messages {
		if m.HasImages() && !c.profile.SupportsVision {
			return nil, ErrVisionUnsupported
		}
	}

	wireMsgs := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		wm := map[string]any{"role": m.Role}
		if len(m.Parts) > 0 {
			wm["content"] = m.Parts
		} else {
			wm["content"] = m.Content
		}
		if len(m.ToolCalls) > 0 {
			wm["tool_calls"] = m.ToolCalls
		}
		if m.ToolCallID != "" {
			wm["tool_call_id"] = m.ToolCallID
		}
		if m.Name != "" {
			wm["name"] = m.Name
		}
		wireMsgs = append(wireMsgs, wm)
	}

	payload := map[string]any{
		"model":    model,
		"messages": wireMsgs,
		"stream":   req.Stream,
	}
	if req.MaxOutputTokens > 0 {
		payload["max_tokens"] = req.MaxOutputTokens
	} else if c.profile.MaxOutputTokens > 0 {
		payload["max_tokens"] = c.profile.MaxOutputTokens
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	} else if c.profile.UseTemperature {
		payload["temperature"] = c.profile.Temperature
	}
	if len(req.Tools) > 0 && c.profile.SupportsTools {
		payload["tools"] = req.Tools
		payload["tool_choice"] = "auto"
	}
	if req.Stream {
		payload["stream_options"] = map[string]any{"include_usage": true}
	}
	return json.Marshal(payload)
}

func (c *OpenAIClient) doWithRetry(ctx context.Context, body []byte) (*http.Response, error) {
	endpoint := strings.TrimRight(c.profile.BaseURL, "/") + "/chat/completions"
	const maxAttempts = 3

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if c.apiKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
		}

		resp, err := c.client.Do(httpReq)
		if err != nil {
			lastErr = c.redactErr(err)
			if attempt < maxAttempts-1 && !errors.Is(ctx.Err(), context.Canceled) && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				if sleepErr := sleepBackoff(ctx, attempt, 0); sleepErr != nil {
					return nil, sleepErr
				}
				continue
			}
			return nil, lastErr
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}

		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
		msg := strings.TrimSpace(string(errBody))
		if c.redactor != nil {
			msg = c.redactor.Redact(msg)
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			lastErr = fmt.Errorf("%w (HTTP 429): %s", ErrRateLimited, msg)
		} else {
			lastErr = fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, msg)
		}

		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if retryable && attempt < maxAttempts-1 {
			if sleepErr := sleepBackoff(ctx, attempt, retryAfter); sleepErr != nil {
				return nil, sleepErr
			}
			continue
		}
		return nil, lastErr
	}
	return nil, lastErr
}

func (c *OpenAIClient) redactErr(err error) error {
	if err == nil || c.redactor == nil {
		return err
	}
	return errors.New(c.redactor.Redact(err.Error()))
}

func parseRetryAfter(h string) time.Duration {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0
	}
	if secs, err := strconv.Atoi(h); err == nil && secs > 0 {
		if secs > 30 {
			secs = 30
		}
		return time.Duration(secs) * time.Second
	}
	return 0
}

func sleepBackoff(ctx context.Context, attempt int, retryAfter time.Duration) error {
	d := retryAfter
	if d <= 0 {
		base := time.Duration(250*(1<<attempt)) * time.Millisecond
		jitter := time.Duration(rand.IntN(150)) * time.Millisecond
		d = base + jitter
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func isLocalLoopbackURL(raw string) bool {
	return strings.HasPrefix(raw, "http://127.0.0.1") || strings.HasPrefix(raw, "http://localhost")
}

type openAIChatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content   string     `json:"content"`
			ToolCalls []ToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage Usage `json:"usage"`
}

type openAIStreamChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage `json:"usage"`
}

func parseSSEStream(ctx context.Context, r io.Reader, defaultModel string, onDelta func(StreamDelta)) (ChatResponse, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var contentBuf strings.Builder
	toolMap := make(map[int]*ToolCall)
	res := ChatResponse{Model: defaultModel}

	for scanner.Scan() {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			break
		}
		var chunk openAIStreamChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		if chunk.Model != "" {
			res.Model = chunk.Model
		}
		if chunk.Usage != nil {
			res.Usage = *chunk.Usage
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		ch := chunk.Choices[0]
		if ch.FinishReason != "" {
			res.FinishReason = ch.FinishReason
		}
		if ch.Delta.Content != "" {
			contentBuf.WriteString(ch.Delta.Content)
			if onDelta != nil {
				onDelta(StreamDelta{Content: ch.Delta.Content})
			}
		}
		for _, tc := range ch.Delta.ToolCalls {
			entry, ok := toolMap[tc.Index]
			if !ok {
				entry = &ToolCall{Type: "function"}
				toolMap[tc.Index] = entry
			}
			if tc.ID != "" {
				entry.ID = tc.ID
			}
			if tc.Type != "" {
				entry.Type = tc.Type
			}
			if tc.Function.Name != "" {
				entry.Function.Name += tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				entry.Function.Arguments += tc.Function.Arguments
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return res, fmt.Errorf("read stream: %w", err)
	}

	res.Content = contentBuf.String()
	if len(toolMap) > 0 {
		indices := make([]int, 0, len(toolMap))
		for idx := range toolMap {
			indices = append(indices, idx)
		}
		sort.Ints(indices)
		for _, idx := range indices {
			res.ToolCalls = append(res.ToolCalls, *toolMap[idx])
		}
		if onDelta != nil {
			onDelta(StreamDelta{ToolCalls: res.ToolCalls, FinishReason: res.FinishReason})
		}
	}
	return res, nil
}
