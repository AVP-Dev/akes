package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/AVP-Dev/akes/internal/reader"
)

// convProjectID resolves the project of a conversation for provider role routing.

func (a *Application) convProjectID(ctx context.Context, convID string) string {
	if convID == "" || a.Conversation == nil {
		return ""
	}
	if conv, err := a.Conversation.GetConversation(ctx, convID); err == nil {
		return conv.ProjectID
	}
	return ""
}

func writeReaderJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// POST /api/reader/fetch {url, conversation_id?} — SSRF-safe fetch + clean text.
func (a *Application) handleReaderFetch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL            string `json:"url"`
		ConversationID string `json:"conversation_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeReaderJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	rawURL := strings.TrimSpace(req.URL)
	if rawURL == "" {
		writeReaderJSON(w, http.StatusBadRequest, map[string]any{"error": "url is required"})
		return
	}
	if reader.ShouldOpenExternally(rawURL) {
		writeReaderJSON(w, http.StatusOK, map[string]any{"external": true, "url": rawURL})
		return
	}
	ctx := r.Context()
	art, err := a.Reader.Fetch(ctx, rawURL)
	if err != nil {
		a.Logger.Warn(ctx, "reader fetch failed", "error", err.Error())
		writeReaderJSON(w, http.StatusBadGateway, map[string]any{"error": "could not fetch article: " + err.Error()})
		return
	}
	writeReaderJSON(w, http.StatusOK, map[string]any{
		"external":     false,
		"url":          art.URL,
		"title":        art.Title,
		"description":  art.Description,
		"published_at": art.PublishedAt,
		"text":         art.Text,
		"truncated":    art.Truncated,
	})
}

func decodeReaderReq(r *http.Request, dst any) error {
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		return json.NewDecoder(r.Body).Decode(dst)
	}
	if err := r.ParseForm(); err != nil {
		return err
	}
	m := map[string]string{}
	for k, v := range r.Form {
		if len(v) > 0 {
			m[k] = v[0]
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

// POST /api/reader/translate {text|url, target_lang, conversation_id?, title?}
func (a *Application) handleReaderTranslate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text           string `json:"text"`
		URL            string `json:"url"`
		Title          string `json:"title"`
		TargetLang     string `json:"target_lang"`
		ConversationID string `json:"conversation_id"`
	}
	if err := decodeReaderReq(r, &req); err != nil {
		writeReaderJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	ctx := r.Context()
	text := strings.TrimSpace(req.Text)
	if text == "" && strings.TrimSpace(req.URL) != "" && !reader.ShouldOpenExternally(req.URL) {
		if art, err := a.Reader.Fetch(ctx, req.URL); err == nil {
			text = art.Text
			if req.Title == "" {
				req.Title = art.Title
			}
		} else {
			writeReaderJSON(w, http.StatusBadGateway, map[string]any{"error": "could not fetch article: " + err.Error()})
			return
		}
	}
	target := strings.TrimSpace(req.TargetLang)
	if target == "" {
		if lang := strings.TrimSpace(r.Header.Get("X-Akes-Lang")); lang != "" {
			target = lang
		} else {
			target = "Russian"
		}
	}
	out, err := a.Reader.Translate(ctx, a.convProjectID(ctx, req.ConversationID), req.ConversationID, text, target)
	if err != nil {
		a.Logger.Warn(ctx, "reader translate failed", "error", err.Error())
		writeReaderJSON(w, http.StatusBadGateway, map[string]any{"error": "translation failed: " + err.Error()})
		return
	}
	writeReaderJSON(w, http.StatusOK, map[string]any{"translation": out})
}

// POST /api/reader/summarize {text|url, detail?, conversation_id?, title?}
func (a *Application) handleReaderSummarize(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text           string `json:"text"`
		URL            string `json:"url"`
		Title          string `json:"title"`
		Detail         string `json:"detail"`
		ConversationID string `json:"conversation_id"`
	}
	if err := decodeReaderReq(r, &req); err != nil {
		writeReaderJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	ctx := r.Context()
	text := strings.TrimSpace(req.Text)
	title := strings.TrimSpace(req.Title)
	if text == "" && strings.TrimSpace(req.URL) != "" && !reader.ShouldOpenExternally(req.URL) {
		if art, err := a.Reader.Fetch(ctx, req.URL); err == nil {
			text = art.Text
			if title == "" {
				title = art.Title
			}
		} else {
			writeReaderJSON(w, http.StatusBadGateway, map[string]any{"error": "could not fetch article: " + err.Error()})
			return
		}
	}
	detail := strings.TrimSpace(req.Detail)
	if detail != "detailed" {
		detail = "short"
	}
	out, err := a.Reader.Summarize(ctx, a.convProjectID(ctx, req.ConversationID), req.ConversationID, title, text, detail)
	if err != nil {
		a.Logger.Warn(ctx, "reader summarize failed", "error", err.Error())
		writeReaderJSON(w, http.StatusBadGateway, map[string]any{"error": "summary failed: " + err.Error()})
		return
	}
	writeReaderJSON(w, http.StatusOK, map[string]any{"summary": out})
}
