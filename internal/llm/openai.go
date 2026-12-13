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
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/providerhttp"
	"github.com/AVP-Dev/akes/internal/security"
)

var (
	ErrAPIKeyMissing     = errors.New("LLM API key is not configured")
	ErrVisionUnsupported = errors.New("selected model does not support image analysis and no vision model is configured")
	ErrRateLimited       = errors.New("LLM provider rate limit exceeded")
)

// OpenAIClient implements Provider for OpenAI-compatible HTTP/SSE endpoints (including NVIDIA NIM).
type OpenAIClient struct {
	profile           config.LLMProfile
	apiKey            string
	client            *http.Client
	redactor          *security.Redactor
	firstChunkTimeout time.Duration
	chunkIdleTimeout  time.Duration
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
	wireToOrig := buildWireToolMap(req.Tools)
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
	restoreToolCallNames(choice.Message.ToolCalls, wireToOrig)
	reasoning := choice.Message.ReasoningContent
	if reasoning == "" {
		reasoning = choice.Message.Reasoning
	}
	content := choice.Message.Content
	if inlineThink, cleanContent := splitThinkTags(content); inlineThink != "" {
		if reasoning != "" {
			reasoning += "\n"
		}
		reasoning += inlineThink
		content = cleanContent
	}
	toolCalls, content := finalizeToolCallsAndContent(content, choice.Message.ToolCalls, req.Tools, wireToOrig)
	if len(content) > 256*1024 {
		return ChatResponse{}, errors.New("LLM response exceeded buffer limit")
	}
	cleanContent, contentInvalid := SanitizeSpecialTokens(content)
	cleanReasoning, reasoningInvalid := SanitizeSpecialTokens(reasoning)
	if contentInvalid || reasoningInvalid {
		return ChatResponse{}, errors.New("LLM response contained invalid protocol marker")
	}
	return ChatResponse{
		Model:        parsed.Model,
		Content:      cleanContent,
		Reasoning:    cleanReasoning,
		ToolCalls:    toolCalls,
		FinishReason: choice.FinishReason,
		Usage:        parsed.Usage.normalized(),
	}, nil
}

// Stream executes a streaming SSE chat completion request.
func (c *OpenAIClient) Stream(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (ChatResponse, error) {
	if !c.profile.SupportsStream {
		res, err := c.Chat(ctx, req)
		if err == nil && onDelta != nil {
			if res.Reasoning != "" {
				onDelta(StreamDelta{Reasoning: res.Reasoning})
			}
			if res.Content != "" || len(res.ToolCalls) > 0 {
				onDelta(StreamDelta{Content: res.Content, ToolCalls: res.ToolCalls, FinishReason: res.FinishReason})
			}
		}
		return res, err
	}
	req.Stream = true
	wireToOrig := buildWireToolMap(req.Tools)
	bodyBytes, err := c.buildPayload(req)
	if err != nil {
		return ChatResponse{}, err
	}

	firstTimeout := c.firstChunkTimeout
	if firstTimeout <= 0 {
		firstTimeout = 90 * time.Second
		if t := time.Duration(c.profile.TimeoutSeconds) * time.Second; t > firstTimeout {
			firstTimeout = t
		}
	}
	idleTimeout := c.chunkIdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = 60 * time.Second
	}

	const maxStreamAttempts = 3
	var lastRes ChatResponse
	var lastErr error
	for attempt := 0; attempt < maxStreamAttempts; attempt++ {
		if ctx.Err() != nil {
			return lastRes, ctx.Err()
		}
		resp, openErr := c.doWithRetryStream(ctx, bodyBytes)
		if openErr != nil {
			return ChatResponse{}, openErr
		}

		var timedOut atomic.Bool
		var sawData atomic.Bool
		idleTimer := time.AfterFunc(firstTimeout, func() {
			timedOut.Store(true)
			_ = resp.Body.Close()
		})
		emittedAny := false
		wrappedDelta := func(d StreamDelta) {
			if d.Content != "" || d.Reasoning != "" || len(d.ToolCalls) > 0 {
				emittedAny = true
			}
			if onDelta != nil {
				onDelta(d)
			}
		}

		res, streamErr := parseSSEStream(ctx, &idleResetReader{
			r: resp.Body,
			onRead: func() {
				if sawData.Load() {
					idleTimer.Reset(idleTimeout)
				} else {
					idleTimer.Reset(firstTimeout)
				}
			},
			onFirstSSE: func() {
				if sawData.CompareAndSwap(false, true) {
					idleTimer.Reset(idleTimeout)
				}
			},
		}, c.profile.ModelID, wrappedDelta)
		idleTimer.Stop()
		_ = resp.Body.Close()

		if timedOut.Load() {
			if sawData.Load() {
				streamErr = fmt.Errorf("LLM stream stalled (no data for %s)", idleTimeout.Round(time.Second))
			} else {
				streamErr = fmt.Errorf("LLM stream stalled waiting for first token (%s)", firstTimeout.Round(time.Second))
			}
		}

		if streamErr == nil {
			restoreToolCallNames(res.ToolCalls, wireToOrig)
			res.ToolCalls, res.Content = finalizeToolCallsAndContent(res.Content, res.ToolCalls, req.Tools, wireToOrig)
			if len(res.Content) > 256*1024 {
				return ChatResponse{}, errors.New("LLM response exceeded buffer limit")
			}
			cleanContent, contentInvalid := SanitizeSpecialTokens(res.Content)
			cleanReasoning, reasoningInvalid := SanitizeSpecialTokens(res.Reasoning)
			if contentInvalid || reasoningInvalid {
				return ChatResponse{}, errors.New("LLM response contained invalid protocol marker")
			}
			res.Content = cleanContent
			res.Reasoning = cleanReasoning
			return res, nil
		}

		lastRes = res
		lastErr = streamErr
		// Retry only when nothing was emitted to the caller yet and the error is transient.
		if emittedAny || ctx.Err() != nil || !isRetryableStreamErr(streamErr) || attempt == maxStreamAttempts-1 {
			if lastRes.Content != "" {
				lastRes.Content = stripLeakedToolMarkup(lastRes.Content)
			}
			return lastRes, lastErr
		}
		if sleepErr := sleepBackoff(ctx, attempt, 0); sleepErr != nil {
			return lastRes, sleepErr
		}
	}
	return lastRes, lastErr
}

func isRetryableStreamErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "eof") ||
		strings.Contains(msg, "stalled") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "overloaded") ||
		strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "temporarily") ||
		strings.Contains(msg, "502") ||
		strings.Contains(msg, "503") ||
		strings.Contains(msg, "504") ||
		strings.Contains(msg, "500") ||
		strings.Contains(msg, "429")
}

type idleResetReader struct {
	r          io.Reader
	onRead     func()
	onFirstSSE func()
}

func (ir *idleResetReader) Read(p []byte) (int, error) {
	n, err := ir.r.Read(p)
	if n > 0 {
		if ir.onFirstSSE != nil && bytes.Contains(p[:n], []byte("data:")) {
			ir.onFirstSSE()
		}
		if ir.onRead != nil {
			ir.onRead()
		}
	}
	return n, err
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

	origToWire, _ := buildWireToolMaps(req.Tools)
	wireName := func(orig string) string {
		if w, ok := origToWire[orig]; ok {
			return w
		}
		return sanitizeToolName(orig)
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
			wireTCs := make([]ToolCall, len(m.ToolCalls))
			for i, tc := range m.ToolCalls {
				wireTCs[i] = tc
				wireTCs[i].Function.Name = wireName(tc.Function.Name)
			}
			wm["tool_calls"] = wireTCs
		}
		if m.ToolCallID != "" {
			wm["tool_call_id"] = m.ToolCallID
		}
		if m.Name != "" {
			wm["name"] = wireName(m.Name)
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
		sanitized, _, err := SanitizeToolDefinitions(req.Tools)
		if err != nil {
			return nil, err
		}
		for i := range sanitized {
			if sanitized[i].Function.Parameters == nil {
				sanitized[i].Function.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
			}
		}
		wireTools := make([]ToolDefinition, len(sanitized))
		for i, td := range sanitized {
			wireTools[i] = td
			wireTools[i].Function.Name = wireName(td.Function.Name)
		}
		payload["tools"] = wireTools
		payload["tool_choice"] = "auto"
	}
	if req.Stream {
		payload["stream_options"] = map[string]any{"include_usage": true}
	}
	if strings.TrimSpace(req.PromptCacheKey) != "" && supportsPromptCacheKey(c.profile.BaseURL) {
		payload["prompt_cache_key"] = strings.TrimSpace(req.PromptCacheKey)
	}
	return json.Marshal(payload)
}

func supportsPromptCacheKey(baseURL string) bool {
	u := strings.ToLower(strings.TrimSpace(baseURL))
	return strings.Contains(u, "api.openai.com") || strings.Contains(u, "openrouter.ai")
}

func (c *OpenAIClient) doWithRetry(ctx context.Context, body []byte) (*http.Response, error) {
	return c.doWithRetryMode(ctx, body, false)
}

func (c *OpenAIClient) doWithRetryStream(ctx context.Context, body []byte) (*http.Response, error) {
	return c.doWithRetryMode(ctx, body, true)
}

func (c *OpenAIClient) doWithRetryMode(ctx context.Context, body []byte, streaming bool) (*http.Response, error) {
	endpoint := strings.TrimRight(c.profile.BaseURL, "/") + "/chat/completions"
	const maxAttempts = 3
	client := c.client
	if streaming {
		// http.Client.Timeout covers the entire response body lifetime. Streams
		// have their own idle timeout and the conversation's turn deadline, so
		// keep the safe transport/header limits but do not cap total stream time.
		streamClient := *c.client
		streamClient.Timeout = 0
		client = &streamClient
	}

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

		resp, err := client.Do(httpReq)
		if err != nil {
			if errors.Is(err, providerhttp.ErrRetryBudget) || errors.Is(err, providerhttp.ErrQueueFull) {
				return nil, err
			}
			lastErr = c.redactErr(err)
			var netErr net.Error
			isTimeout := errors.As(err, &netErr) && netErr.Timeout()
			if isTimeout {
				return nil, fmt.Errorf("LLM request timed out: %w", lastErr)
			}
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

		rawErrBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
		if resp.StatusCode == http.StatusTooManyRequests {
			lastErr = fmt.Errorf("%w (HTTP 429)", ErrRateLimited)
		} else {
			errDetail := strings.TrimSpace(string(rawErrBody))
			if errDetail != "" {
				if c.redactor != nil {
					errDetail = c.redactor.Redact(errDetail)
				}
				errDetail = strings.Join(strings.Fields(errDetail), " ")
				if len(errDetail) > 240 {
					errDetail = errDetail[:240] + "..."
				}
				lastErr = fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, errDetail)
			} else {
				lastErr = fmt.Errorf("LLM HTTP %d", resp.StatusCode)
			}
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
	return providerhttp.RetryAfter(h)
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

type openAIUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	PromptDetails    struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (u openAIUsage) normalized() Usage {
	return Usage{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		TotalTokens:      u.TotalTokens,
		CachedTokens:     u.PromptDetails.CachedTokens,
		ReasoningTokens:  u.CompletionDetails.ReasoningTokens,
	}
}

type openAIChatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content          string     `json:"content"`
			ReasoningContent string     `json:"reasoning_content"`
			Reasoning        string     `json:"reasoning"`
			ToolCalls        []ToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage openAIUsage `json:"usage"`
}

type openAIStreamChunk struct {
	Model   string          `json:"model"`
	Error   json.RawMessage `json:"error,omitempty"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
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
	Usage *openAIUsage `json:"usage"`
}

func formatSSEErrorPayload(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var obj struct {
		Message string `json:"message"`
		Error   string `json:"error"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		msg := strings.TrimSpace(obj.Message)
		if msg == "" {
			msg = strings.TrimSpace(obj.Error)
		}
		if msg != "" {
			if obj.Code != nil {
				return fmt.Sprintf("%s (code=%v)", msg, obj.Code)
			}
			return msg
		}
	}
	var str string
	if json.Unmarshal(raw, &str) == nil && strings.TrimSpace(str) != "" {
		return strings.TrimSpace(str)
	}
	if len(trimmed) > 240 {
		trimmed = trimmed[:240] + "..."
	}
	return trimmed
}

func parseSSEStream(ctx context.Context, r io.Reader, defaultModel string, onDelta func(StreamDelta)) (ChatResponse, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var contentBuf strings.Builder
	var reasoningBuf strings.Builder
	var nonSSEBuf strings.Builder
	var sawSSEData bool
	var bufferExceeded bool
	var thinkSplitter thinkStreamSplitter
	var dsmlFilter dsmlStreamSuppressor
	var genericToolFilter genericToolMarkupFilter
	var specialContentFilter specialTokenFilter
	var specialThinkingFilter specialTokenFilter
	toolMap := make(map[int]*ToolCall)
	res := ChatResponse{Model: defaultModel}

	emitThinking := func(t string) {
		if t == "" {
			return
		}
		reasoningBuf.WriteString(t)
		visible := specialThinkingFilter.Feed(t)
		if visible != "" && onDelta != nil {
			onDelta(StreamDelta{Reasoning: visible})
		}
	}
	emitContent := func(c string) {
		if c == "" {
			return
		}
		contentBuf.WriteString(c)
		if contentBuf.Len() > 256*1024 {
			bufferExceeded = true
		}
		visible := genericToolFilter.Feed(dsmlFilter.Feed(specialContentFilter.Feed(c)))
		if visible != "" && onDelta != nil {
			onDelta(StreamDelta{Content: visible})
		}
	}
	finalizePartial := func(emitTail bool) {
		tTail, cTail := thinkSplitter.Flush()
		if emitTail {
			emitThinking(tTail)
			emitContent(cTail)
			visibleTail := specialContentFilter.Feed("")
			visibleTail += genericToolFilter.Feed(dsmlFilter.Feed(specialContentFilter.Flush()))
			visibleTail += genericToolFilter.Flush()
			if visibleTail != "" && onDelta != nil {
				onDelta(StreamDelta{Content: visibleTail})
			}
		} else {
			if tTail != "" {
				reasoningBuf.WriteString(tTail)
			}
			if cTail != "" {
				contentBuf.WriteString(cTail)
			}
		}
		res.Content = strings.TrimLeft(contentBuf.String(), "\n")
		if !emitTail && res.Content != "" {
			res.Content = stripLeakedToolMarkup(res.Content)
		}
		res.Reasoning = strings.TrimSpace(reasoningBuf.String())
	}

	for scanner.Scan() {
		if bufferExceeded {
			break
		}
		if ctx.Err() != nil {
			finalizePartial(false)
			return res, ctx.Err()
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			if !sawSSEData && !strings.HasPrefix(line, ":") && !strings.HasPrefix(line, "event:") && !strings.HasPrefix(line, "id:") && !strings.HasPrefix(line, "retry:") {
				if nonSSEBuf.Len()+len(line) < 8192 {
					nonSSEBuf.WriteString(line)
				}
			}
			continue
		}
		sawSSEData = true
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			break
		}
		var chunk openAIStreamChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		if errMsg := formatSSEErrorPayload(chunk.Error); errMsg != "" {
			finalizePartial(false)
			return res, fmt.Errorf("LLM stream error: %s", errMsg)
		}
		if chunk.Model != "" {
			res.Model = chunk.Model
		}
		if chunk.Usage != nil {
			res.Usage = chunk.Usage.normalized()
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		ch := chunk.Choices[0]
		if ch.FinishReason != "" {
			res.FinishReason = ch.FinishReason
		}
		if rc := ch.Delta.ReasoningContent; rc != "" {
			emitThinking(rc)
		} else if r := ch.Delta.Reasoning; r != "" {
			emitThinking(r)
		}
		if ch.Delta.Content != "" {
			t, c := thinkSplitter.Feed(ch.Delta.Content)
			emitThinking(t)
			emitContent(c)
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
		finalizePartial(false)
		return res, fmt.Errorf("read stream: %w", err)
	}
	if !sawSSEData {
		if nonSSEBuf.Len() > 0 {
			var env struct {
				Error json.RawMessage `json:"error"`
			}
			if json.Unmarshal([]byte(nonSSEBuf.String()), &env) == nil && len(env.Error) > 0 {
				if errMsg := formatSSEErrorPayload(env.Error); errMsg != "" {
					return res, fmt.Errorf("LLM stream error: %s", errMsg)
				}
			}
			if errMsg := formatSSEErrorPayload(json.RawMessage(nonSSEBuf.String())); errMsg != "" {
				return res, fmt.Errorf("LLM stream error: %s", errMsg)
			}
		}
		return res, errors.New("read stream: unexpected EOF (empty SSE stream)")
	}
	if bufferExceeded {
		finalizePartial(false)
		return res, errors.New("LLM response exceeded buffer limit")
	}
	flushedContent := specialContentFilter.Flush()
	flushedThinking := specialThinkingFilter.Flush()
	if flushedContent != "" && onDelta != nil {
		onDelta(StreamDelta{Content: flushedContent})
	}
	if flushedThinking != "" && onDelta != nil {
		onDelta(StreamDelta{Reasoning: flushedThinking})
	}
	if specialContentFilter.Invalid() || specialThinkingFilter.Invalid() {
		finalizePartial(false)
		return res, errors.New("LLM stream error: invalid protocol marker")
	}
	finalizePartial(true)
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

// thinkStreamSplitter separates inline <think>...</think> blocks from normal content across chunk boundaries.
type thinkStreamSplitter struct {
	inThink bool
	pending string
}

func (s *thinkStreamSplitter) Feed(chunk string) (thinking string, content string) {
	s.pending += chunk
	var tBuf, cBuf strings.Builder
	for len(s.pending) > 0 {
		if !s.inThink {
			idx := strings.Index(s.pending, "<think>")
			if idx >= 0 {
				cBuf.WriteString(s.pending[:idx])
				s.pending = s.pending[idx+len("<think>"):]
				s.inThink = true
				continue
			}
			// Keep a trailing prefix if it could be a partial "<think>" tag.
			keep := partialSuffixLen(s.pending, "<think>")
			cBuf.WriteString(s.pending[:len(s.pending)-keep])
			s.pending = s.pending[len(s.pending)-keep:]
			break
		}
		idx := strings.Index(s.pending, "</think>")
		if idx >= 0 {
			tBuf.WriteString(s.pending[:idx])
			s.pending = s.pending[idx+len("</think>"):]
			s.inThink = false
			continue
		}
		keep := partialSuffixLen(s.pending, "</think>")
		tBuf.WriteString(s.pending[:len(s.pending)-keep])
		s.pending = s.pending[len(s.pending)-keep:]
		break
	}
	return tBuf.String(), cBuf.String()
}

func (s *thinkStreamSplitter) Flush() (thinking string, content string) {
	rem := s.pending
	s.pending = ""
	if s.inThink {
		return rem, ""
	}
	return "", rem
}

func partialSuffixLen(s, tag string) int {
	max := len(tag) - 1
	if len(s) < max {
		max = len(s)
	}
	for n := max; n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}

func splitThinkTags(raw string) (reasoning string, content string) {
	var sp thinkStreamSplitter
	t1, c1 := sp.Feed(raw)
	t2, c2 := sp.Flush()
	return strings.TrimSpace(t1 + t2), strings.TrimLeft(c1+c2, "\n")
}

// sanitizeToolName converts dotted internal names (e.g. "memory.search") into OpenAI-compliant [a-zA-Z0-9_-] names.
func sanitizeToolName(name string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, name)
}

func buildWireToolMaps(tools []ToolDefinition) (origToWire, wireToOrig map[string]string) {
	origToWire = make(map[string]string, len(tools))
	wireToOrig = make(map[string]string, len(tools))
	usedWire := make(map[string]bool, len(tools))

	// First pass: preserve exact names that already match [a-zA-Z0-9_-]+.
	for _, t := range tools {
		orig := t.Function.Name
		if sanitizeToolName(orig) == orig {
			origToWire[orig] = orig
			usedWire[orig] = true
		}
	}

	// Second pass: map dotted/special tool names without colliding with exact names.
	for _, t := range tools {
		orig := t.Function.Name
		if _, done := origToWire[orig]; done {
			continue
		}
		wire := sanitizeToolName(orig)
		if usedWire[wire] {
			alt := strings.ReplaceAll(orig, ".", "-")
			if usedWire[alt] || sanitizeToolName(alt) != alt {
				alt = strings.ReplaceAll(orig, ".", "__")
			}
			for n := 2; usedWire[alt]; n++ {
				alt = fmt.Sprintf("%s_%d", wire, n)
			}
			wire = alt
		}
		origToWire[orig] = wire
		wireToOrig[wire] = orig
		usedWire[wire] = true
	}
	return origToWire, wireToOrig
}

func buildWireToolMap(tools []ToolDefinition) map[string]string {
	_, wireToOrig := buildWireToolMaps(tools)
	return wireToOrig
}

func restoreToolCallNames(calls []ToolCall, wireToOrig map[string]string) {
	for i := range calls {
		if orig, ok := wireToOrig[calls[i].Function.Name]; ok {
			calls[i].Function.Name = orig
		}
	}
}

var (
	textToolCallRe    = regexp.MustCompile(`(?:<\|tool_call\|>\s*(?:call:)?)?([a-zA-Z0-9_.-]+)\s*(?:\{([^{}]*)\}|\(([^()]*)\))(?:\s*<\|/tool_call\|>)?`)
	unquotedJSONKeyRe = regexp.MustCompile(`([\{,]\s*)([a-zA-Z_][a-zA-Z0-9_]*)\s*[:=]`)

	dsmlCallsBlockRe   = regexp.MustCompile(`(?s)<[｜|]DSML[｜|]\s*(?:function_)?calls\b[^>]*>.*?</[｜|]DSML[｜|]\s*(?:function_)?calls\s*>`)
	dsmlInvokeRe       = regexp.MustCompile(`(?s)<[｜|]DSML[｜|]\s*invoke\s+([^>]*)>(.*?)</[｜|]DSML[｜|]\s*invoke\s*>`)
	dsmlParamRe        = regexp.MustCompile(`(?s)<[｜|]DSML[｜|]\s*parameter\s+([^>]*)>(.*?)</[｜|]DSML[｜|]\s*parameter\s*>`)
	dsmlCloseCallsRe   = regexp.MustCompile(`</[｜|]DSML[｜|]\s*(?:function_)?calls\s*>`)
	dsmlCloseInvokeRe  = regexp.MustCompile(`</[｜|]DSML[｜|]\s*invoke\s*>`)
	dsmlTrailingRe     = regexp.MustCompile(`(?s)<[｜|]DSML[｜|].*$`)
	dsmlNameAttrRe     = regexp.MustCompile(`\bname\s*=\s*"([^"]+)"`)
	dsmlStringAttrRe   = regexp.MustCompile(`\bstring\s*=\s*"([^"]+)"`)
	leakedToolBlockRe  = regexp.MustCompile(`(?s)<\|tool_call\|>.*?<\|/tool_call\|>`)
	genericToolBlockRe = regexp.MustCompile(`(?is)<tool_call\b[^>]*>.*?(?:</tool_call\s*>|$)`)
)

func finalizeToolCallsAndContent(content string, toolCalls []ToolCall, tools []ToolDefinition, wireToOrig map[string]string) ([]ToolCall, string) {
	if len(toolCalls) == 0 && len(tools) > 0 {
		if recovered, cleaned := recoverTextToolCalls(content, tools, wireToOrig); len(recovered) > 0 {
			toolCalls = recovered
			content = cleaned
		}
	}
	// Textual tool markup is never user-facing, even if the provider also
	// returned valid structured tool calls in the same response.
	content = stripLeakedToolMarkup(content)
	return toolCalls, content
}

func stripLeakedToolMarkup(content string) string {
	if !strings.Contains(content, "DSML") && !strings.Contains(content, "<|tool_call|") && !strings.Contains(strings.ToLower(content), "<tool_call") {
		return content
	}
	cleaned := dsmlCallsBlockRe.ReplaceAllString(content, "")
	cleaned = dsmlInvokeRe.ReplaceAllString(cleaned, "")
	cleaned = dsmlTrailingRe.ReplaceAllString(cleaned, "")
	cleaned = leakedToolBlockRe.ReplaceAllString(cleaned, "")
	cleaned = genericToolBlockRe.ReplaceAllString(cleaned, "")
	cleaned = specialTokenRe.ReplaceAllStringFunc(cleaned, func(match string) string {
		sub := specialTokenRe.FindStringSubmatch(match)
		if len(sub) >= 2 && knownSpecialTokens[sub[1]] {
			return ""
		}
		return match
	})
	return strings.TrimSpace(cleaned)
}

// genericToolMarkupFilter withholds plain-text tool envelopes from live user-visible deltas.
// Such text is never executed; only provider-supplied structured tool calls are actionable.
type genericToolMarkupFilter struct {
	inside  bool
	pending string
}

func (f *genericToolMarkupFilter) Feed(chunk string) string {
	f.pending += chunk
	var out strings.Builder
	const openTag = "<tool_call"
	const closeTag = "</tool_call>"
	for len(f.pending) > 0 {
		lower := strings.ToLower(f.pending)
		if f.inside {
			idx := strings.Index(lower, closeTag)
			if idx < 0 {
				f.pending = ""
				break
			}
			f.pending = f.pending[idx+len(closeTag):]
			f.inside = false
			continue
		}
		idx := strings.Index(lower, openTag)
		if idx >= 0 {
			afterName := idx + len(openTag)
			if afterName < len(lower) && !isGenericToolTagBoundary(lower[afterName]) {
				// Similar literal tags (for example, <tool_caller>) are not
				// envelopes. Emit through the mismatching byte and keep scanning.
				out.WriteString(f.pending[:afterName+1])
				f.pending = f.pending[afterName+1:]
				continue
			}
			out.WriteString(f.pending[:idx])
			end := strings.IndexByte(f.pending[idx:], '>')
			if end < 0 {
				f.pending = f.pending[idx:]
				break
			}
			f.pending = f.pending[idx+end+1:]
			f.inside = true
			continue
		}
		keep := partialSuffixLen(lower, openTag)
		out.WriteString(f.pending[:len(f.pending)-keep])
		f.pending = f.pending[len(f.pending)-keep:]
		break
	}
	return out.String()
}

func isGenericToolTagBoundary(b byte) bool {
	return b == '>' || b == '/' || b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func (f *genericToolMarkupFilter) Flush() string {
	if f.inside || strings.HasPrefix(strings.ToLower(f.pending), "<tool_call") {
		f.pending = ""
		return ""
	}
	out := f.pending
	f.pending = ""
	return out
}

// dsmlStreamSuppressor hides DeepSeek DSML tool-call markup from live SSE content deltas
// while parseSSEStream still records the raw text so recoverTextToolCalls can parse it at stream end.
type dsmlStreamSuppressor struct {
	inDSML   bool
	rootKind string
	pending  string
}

func (s *dsmlStreamSuppressor) Feed(chunk string) string {
	s.pending += chunk
	var out strings.Builder
	for len(s.pending) > 0 {
		if !s.inDSML {
			idx := findFirstDSMLMarker(s.pending)
			if idx >= 0 {
				out.WriteString(s.pending[:idx])
				s.pending = s.pending[idx:]
				s.inDSML = true
				s.rootKind = ""
				continue
			}
			keep := max(partialSuffixLen(s.pending, "<｜DSML｜"), partialSuffixLen(s.pending, "<|DSML|"))
			out.WriteString(s.pending[:len(s.pending)-keep])
			s.pending = s.pending[len(s.pending)-keep:]
			break
		}
		if s.rootKind == "" {
			gt := strings.IndexByte(s.pending, '>')
			if gt < 0 {
				break
			}
			header := s.pending[:gt+1]
			switch {
			case strings.Contains(header, "calls"):
				s.rootKind = "calls"
			case strings.Contains(header, "invoke"):
				s.rootKind = "invoke"
			default:
				s.pending = s.pending[gt+1:]
				s.inDSML = false
				continue
			}
		}
		var closeLoc []int
		if s.rootKind == "calls" {
			closeLoc = dsmlCloseCallsRe.FindStringIndex(s.pending)
		} else {
			closeLoc = dsmlCloseInvokeRe.FindStringIndex(s.pending)
		}
		if closeLoc == nil {
			break
		}
		s.pending = s.pending[closeLoc[1]:]
		s.inDSML = false
		s.rootKind = ""
	}
	return out.String()
}

func (s *dsmlStreamSuppressor) Flush() string {
	rem := s.pending
	s.pending = ""
	if s.inDSML {
		s.inDSML = false
		s.rootKind = ""
		return ""
	}
	return rem
}

func findFirstDSMLMarker(s string) int {
	i1 := strings.Index(s, "<｜DSML｜")
	i2 := strings.Index(s, "<|DSML|")
	if i1 < 0 {
		return i2
	}
	if i2 < 0 || i1 < i2 {
		return i1
	}
	return i2
}

func resolveAllowedToolName(rawName string, allowed, wireToOrig map[string]string) (string, bool) {
	if origName, ok := allowed[rawName]; ok {
		return origName, true
	}
	if mapped, ok := wireToOrig[rawName]; ok {
		return mapped, true
	}
	return "", false
}

func recoverDSMLToolCalls(content string, allowed, wireToOrig map[string]string) ([]ToolCall, string) {
	if !strings.Contains(content, "DSML") {
		return nil, content
	}
	invokes := dsmlInvokeRe.FindAllStringSubmatch(content, 8)
	if len(invokes) == 0 {
		return nil, content
	}
	var calls []ToolCall
	for idx, inv := range invokes {
		nameMatch := dsmlNameAttrRe.FindStringSubmatch(inv[1])
		if len(nameMatch) < 2 {
			continue
		}
		origName, ok := resolveAllowedToolName(strings.TrimSpace(nameMatch[1]), allowed, wireToOrig)
		if !ok {
			continue
		}
		args := make(map[string]any)
		for _, p := range dsmlParamRe.FindAllStringSubmatch(inv[2], 32) {
			pNameMatch := dsmlNameAttrRe.FindStringSubmatch(p[1])
			if len(pNameMatch) < 2 {
				continue
			}
			key := strings.TrimSpace(pNameMatch[1])
			rawVal := p[2]
			strAttr := ""
			if sm := dsmlStringAttrRe.FindStringSubmatch(p[1]); len(sm) >= 2 {
				strAttr = strings.ToLower(strings.TrimSpace(sm[1]))
			}
			if strAttr == "true" {
				args[key] = rawVal
				continue
			}
			trimmed := strings.TrimSpace(rawVal)
			var parsed any
			if trimmed != "" && json.Unmarshal([]byte(trimmed), &parsed) == nil {
				args[key] = parsed
			} else {
				args[key] = rawVal
			}
		}
		argBytes, _ := json.Marshal(args)
		calls = append(calls, ToolCall{
			ID:   fmt.Sprintf("call_dsml_%d", idx),
			Type: "function",
			Function: FunctionCall{
				Name:      origName,
				Arguments: string(argBytes),
			},
		})
	}
	if len(calls) == 0 {
		return nil, content
	}
	return calls, stripLeakedToolMarkup(content)
}

var knownSpecialTokens = map[string]bool{
	"message_model":            true,
	"content_invoke_tool_json": true,
	"end_message":              true,
}

var specialTokenRe = regexp.MustCompile(`<\|([A-Za-z0-9_]+)\|>`)

func SanitizeSpecialTokens(text string) (string, bool) {
	invalid := false
	cleaned := specialTokenRe.ReplaceAllStringFunc(text, func(match string) string {
		sub := specialTokenRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		if knownSpecialTokens[sub[1]] {
			return ""
		}
		invalid = true
		return ""
	})
	return cleaned, invalid
}

// ContentStreamFilter incrementally sanitizes a streamed assistant-content
// channel: known <|...|> markers are stripped, unknown markers flip Invalid
// (caller aborts), and a trailing "<" is held back so a marker split across
// chunks is never emitted. Safe prefix text is emitted immediately.
type ContentStreamFilter struct {
	pending string
	invalid bool
}

func (f *ContentStreamFilter) Invalid() bool { return f.invalid }

func (f *ContentStreamFilter) Feed(chunk string) string {
	f.pending += chunk
	var out strings.Builder
	for len(f.pending) > 0 {
		idx := strings.Index(f.pending, "<|")
		if idx < 0 {
			if strings.HasSuffix(f.pending, "<") {
				out.WriteString(f.pending[:len(f.pending)-1])
				f.pending = "<"
			} else {
				out.WriteString(f.pending)
				f.pending = ""
			}
			break
		}
		if idx > 0 {
			out.WriteString(f.pending[:idx])
		}
		rest := f.pending[idx:]
		end := strings.Index(rest, "|>")
		if end < 0 {
			f.pending = rest
			break
		}
		token := rest[:end+2]
		if sub := specialTokenRe.FindStringSubmatch(token); len(sub) >= 2 {
			if !knownSpecialTokens[sub[1]] {
				f.invalid = true
			}
		} else {
			f.invalid = true
		}
		f.pending = rest[end+2:]
	}
	return out.String()
}

func (f *ContentStreamFilter) Flush() string {
	pending := f.pending
	f.pending = ""
	if strings.Contains(pending, "<|") {
		for _, sub := range specialTokenRe.FindAllStringSubmatch(pending, -1) {
			if len(sub) >= 2 && !knownSpecialTokens[sub[1]] {
				f.invalid = true
			}
		}
		pending = specialTokenRe.ReplaceAllString(pending, "")
		if strings.Contains(pending, "<|") {
			// unclosed marker at end of stream
			f.invalid = true
			pending = strings.ReplaceAll(pending, "<|", "")
		}
	}
	return pending
}

type specialTokenFilter struct {
	pending string
	invalid bool
}

func (f *specialTokenFilter) Invalid() bool { return f.invalid }

func (f *specialTokenFilter) Feed(chunk string) string {
	f.pending += chunk
	var out strings.Builder
	for len(f.pending) > 0 {
		idx := strings.Index(f.pending, "<|")
		if idx < 0 {
			keep := partialSuffixLen(f.pending, "<|")
			out.WriteString(f.pending[:len(f.pending)-keep])
			f.pending = f.pending[len(f.pending)-keep:]
			break
		}
		out.WriteString(f.pending[:idx])
		closeIdx := strings.Index(f.pending[idx:], "|>")
		if closeIdx < 0 {
			f.pending = f.pending[idx:]
			break
		}
		closeIdx += idx
		token := f.pending[idx : closeIdx+2]
		sub := specialTokenRe.FindStringSubmatch(token)
		if len(sub) >= 2 && knownSpecialTokens[sub[1]] {
			// known token: strip
		} else if len(sub) >= 2 {
			f.invalid = true
		}
		f.pending = f.pending[closeIdx+2:]
	}
	return out.String()
}

func (f *specialTokenFilter) Flush() string {
	if strings.Contains(f.pending, "<|") {
		sub := specialTokenRe.FindStringSubmatch(f.pending)
		if len(sub) >= 2 {
			if knownSpecialTokens[sub[1]] {
				f.pending = specialTokenRe.ReplaceAllString(f.pending, "")
			} else {
				f.invalid = true
				f.pending = specialTokenRe.ReplaceAllString(f.pending, "")
			}
		} else {
			f.invalid = true
		}
	}
	if f.invalid {
		out := f.pending
		f.pending = ""
		// remove any remaining marker-like text
		out = specialTokenRe.ReplaceAllString(out, "")
		return out
	}
	out := f.pending
	f.pending = ""
	return out
}

// recoverJSONActionToolCalls recovers tool calls printed as JSON objects
// with an action/tool/name field, e.g. {"action":"schedule_list"} or
// {"tool":"schedule.list","args":{"name":"x"}}. Name resolution accepts
// dotted (schedule.list), wire (schedule_list), and underscored forms
// against the same allow-list as structured calls. Only objects that map
// to an offered tool are converted; surrounding prose is preserved as
// cleaned content so the agent loop continues with the real call.
func recoverJSONActionToolCalls(content string, allowed, wireToOrig map[string]string) ([]ToolCall, string) {
	if !strings.Contains(content, "{") {
		return nil, content
	}
	type span struct{ start, end int }
	var spans []span
	for i := 0; i < len(content); i++ {
		if content[i] != '{' {
			continue
		}
		depth := 0
		inStr := false
		esc := false
		end := -1
		for j := i; j < len(content); j++ {
			c := content[j]
			if inStr {
				if esc {
					esc = false
				} else if c == '\\' {
					esc = true
				} else if c == '"' {
					inStr = false
				}
				continue
			}
			switch c {
			case '"':
				inStr = true
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					end = j
				}
			}
			if end >= 0 {
				break
			}
		}
		if end < 0 {
			break
		}
		spans = append(spans, span{i, end + 1})
		i = end
	}
	if len(spans) == 0 {
		return nil, content
	}
	resolve := func(raw string) (string, bool) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return "", false
		}
		if orig, ok := resolveAllowedToolName(raw, allowed, wireToOrig); ok {
			return orig, true
		}
		// schedule_list -> schedule.list style normalization.
		underscored := strings.ReplaceAll(raw, ".", "_")
		if orig, ok := resolveAllowedToolName(underscored, allowed, wireToOrig); ok {
			return orig, true
		}
		dotted := strings.ReplaceAll(raw, "_", ".")
		if orig, ok := resolveAllowedToolName(dotted, allowed, wireToOrig); ok {
			return orig, true
		}
		if orig, ok := wireToOrig[dotted]; ok {
			return orig, true
		}
		if orig, ok := wireToOrig[underscored]; ok {
			return orig, true
		}
		return "", false
	}
	type hit struct {
		call  ToolCall
		start int
		end   int
	}
	var hits []hit
	for idx, sp := range spans {
		rawObj := content[sp.start:sp.end]
		var obj map[string]any
		if err := json.Unmarshal([]byte(rawObj), &obj); err != nil {
			continue
		}
		var rawName string
		for _, key := range []string{"action", "tool", "name", "function"} {
			if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
				rawName = v
				break
			}
		}
		origName, ok := resolve(rawName)
		if !ok {
			continue
		}
		argsObj := map[string]any{}
		if v, exists := obj["args"]; exists {
			if m, isMap := v.(map[string]any); isMap {
				argsObj = m
			} else if s, isStr := v.(string); isStr && strings.TrimSpace(s) != "" {
				var inner map[string]any
				if err := json.Unmarshal([]byte(s), &inner); err == nil {
					argsObj = inner
				}
			}
		} else if v, exists := obj["arguments"]; exists {
			if m, isMap := v.(map[string]any); isMap {
				argsObj = m
			} else if s, isStr := v.(string); isStr && strings.TrimSpace(s) != "" {
				var inner map[string]any
				if err := json.Unmarshal([]byte(s), &inner); err == nil {
					argsObj = inner
				}
			}
		} else {
			for k, v := range obj {
				switch k {
				case "action", "tool", "name", "function":
					continue
				}
				argsObj[k] = v
			}
		}
		argBytes, _ := json.Marshal(argsObj)
		hits = append(hits, hit{
			call: ToolCall{
				ID:   fmt.Sprintf("call_recovered_json_%d", idx),
				Type: "function",
				Function: FunctionCall{
					Name:      origName,
					Arguments: string(argBytes),
				},
			},
			start: sp.start,
			end:   sp.end,
		})
	}
	if len(hits) == 0 {
		return nil, content
	}
	cleaned := content
	// Remove from back to front so indices stay valid.
	for i := len(hits) - 1; i >= 0; i-- {
		h := hits[i]
		cleaned = cleaned[:h.start] + cleaned[h.end:]
	}
	calls := make([]ToolCall, 0, len(hits))
	for _, h := range hits {
		calls = append(calls, h.call)
	}
	return calls, strings.TrimSpace(cleaned)
}

// recoverTextToolCalls parses leaked text-format tool calls (e.g. DeepSeek DSML blocks,
// "web_search{query:<|"|>...<|"|>}", or "web_search(query=\"...\")")
// emitted by models when they fail to use structured OpenAI tool_calls.
func recoverTextToolCalls(content string, tools []ToolDefinition, wireToOrig map[string]string) ([]ToolCall, string) {
	if strings.TrimSpace(content) == "" || len(tools) == 0 {
		return nil, content
	}
	origToWire, _ := buildWireToolMaps(tools)
	allowed := make(map[string]string, len(tools)*2)
	for _, t := range tools {
		allowed[t.Function.Name] = t.Function.Name
		if wire, ok := origToWire[t.Function.Name]; ok {
			allowed[wire] = t.Function.Name
		} else {
			allowed[sanitizeToolName(t.Function.Name)] = t.Function.Name
		}
	}
	if dsmlCalls, cleaned := recoverDSMLToolCalls(content, allowed, wireToOrig); len(dsmlCalls) > 0 {
		return dsmlCalls, cleaned
	}
	// JSON-object action form leaked as plain text, e.g.
	// {"action":"schedule_list"} / {"tool":"schedule.list","args":{...}}.
	// Weak models often print the intended call as JSON instead of using
	// structured tool_calls; recover it through the same allow-list.
	if jsonCalls, cleaned := recoverJSONActionToolCalls(content, allowed, wireToOrig); len(jsonCalls) > 0 {
		return jsonCalls, cleaned
	}
	matches := textToolCallRe.FindAllStringSubmatchIndex(content, 4)
	if len(matches) == 0 {
		return nil, content
	}
	var calls []ToolCall
	cleaned := content
	for idx := len(matches) - 1; idx >= 0; idx-- {
		m := matches[idx]
		rawName := content[m[2]:m[3]]
		origName, ok := resolveAllowedToolName(rawName, allowed, wireToOrig)
		if !ok {
			continue
		}
		inner := ""
		if m[4] >= 0 && m[5] >= 0 {
			inner = content[m[4]:m[5]]
		} else if m[6] >= 0 && m[7] >= 0 {
			inner = content[m[6]:m[7]]
		}
		rawArgs := "{" + strings.ReplaceAll(inner, `<|"|>`, `"`) + "}"
		jsonArgs := unquotedJSONKeyRe.ReplaceAllString(rawArgs, `$1"$2":`)
		var parsed map[string]any
		if err := json.Unmarshal([]byte(jsonArgs), &parsed); err != nil {
			continue
		}
		normBytes, _ := json.Marshal(parsed)
		calls = append(calls, ToolCall{
			ID:   fmt.Sprintf("call_recovered_%d", idx),
			Type: "function",
			Function: FunctionCall{
				Name:      origName,
				Arguments: string(normBytes),
			},
		})
		cleaned = cleaned[:m[0]] + cleaned[m[1]:]
	}
	if len(calls) == 0 {
		return nil, content
	}
	for i, j := 0, len(calls)-1; i < j; i, j = i+1, j-1 {
		calls[i], calls[j] = calls[j], calls[i]
	}
	return calls, strings.TrimSpace(cleaned)
}
