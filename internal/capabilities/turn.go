package capabilities

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/attachments"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

type Run func(ctx context.Context, att attachments.Attachment, data []byte, query string) (string, error)

type turnKey struct{}

type Turn struct {
	kinds          map[string]bool
	Store          *storage.Store
	Attachments    *attachments.Store
	ConversationID string
	Slots          map[string]Slot
	Operations     map[string]Run
	Allowed        map[string]bool
	Enabled        bool
	Language       string
	Progress       func(string)
}

func WithTurn(ctx context.Context, t *Turn) context.Context {
	return context.WithValue(ctx, turnKey{}, t)
}

func (t *Turn) Allow(ctx context.Context, ids []string) {
	if t.kinds == nil {
		t.kinds = make(map[string]bool)
	}
	for _, id := range ids {
		if t.Allowed[id] {
			continue
		}
		att, err := t.Attachments.Get(ctx, id)
		if err == nil {
			t.Allowed[id] = true
			t.kinds[att.Kind] = true
			if att.MimeType == "application/pdf" {
				t.kinds["pdf"] = true
			}
			if att.MimeType == "image/png" || att.MimeType == "image/jpeg" {
				t.kinds["document_image"] = true
			}
		}
	}
}

func (t *Turn) ToolAvailable(name string) bool {
	switch name {
	case "analyze_image":
		return t.Operations[Vision] != nil && t.kinds["image"]
	case "analyze_video":
		_, err := exec.LookPath("ffmpeg")
		return err == nil && t.Operations[Vision] != nil && t.kinds["video"]
	case "parse_document":
		_, infoErr := exec.LookPath("pdfinfo")
		_, textErr := exec.LookPath("pdftotext")
		if t.kinds["pdf"] && infoErr == nil && textErr == nil {
			return true
		}
		return t.Enabled && t.Slots[Document].Enabled && (t.kinds["text"] || t.kinds["document"] || (t.kinds["document_image"] && t.Operations[Document] != nil))
	case "transcribe_audio":
		return t.Operations[ASR] != nil && t.kinds["audio"]
	case "translate_text":
		return t.Operations[Translation] != nil
	}
	return true
}

func Register(reg *tools.Registry) error {
	for _, spec := range []struct{ tool, operation, description string }{
		{"analyze_image", Vision, "Analyze an image attached in this conversation. Pass its attachment ID and a focused question."},
		{"analyze_video", "video_frame", "Analyze one frame, never the entire video or audio. Pass attachment ID, timestamp_seconds (defaults to 0), and an optional visual question."},
		{"parse_document", Document, "Read an attachment or extract any selected PDF page by its 1-based page number. Omit page for a bounded preview. Check result coverage before making document-wide claims."},
		{"transcribe_audio", ASR, "Transcribe an audio attachment from this conversation."},
		{"translate_text", Translation, "Translate text into the requested target language using the assigned translation capability."},
	} {
		props := map[string]any{"attachment_id": map[string]any{"type": "string"}}
		required := []string{"attachment_id"}
		switch spec.operation {
		case Vision, "video_frame":
			props["question"] = map[string]any{"type": "string"}
			if spec.operation == "video_frame" {
				props["timestamp_seconds"] = map[string]any{"type": "number"}
			}
		case Document:
			props["page"] = map[string]any{"type": "integer"}
		case Translation:
			props = map[string]any{"text": map[string]any{"type": "string"}, "language": map[string]any{"type": "string"}}
			required = []string{"text", "language"}
		}
		err := reg.Register(tools.Tool{
			Name: spec.tool, Description: spec.description, AccessLevel: domain.AccessRead, Timeout: 90 * time.Second,
			Parameters: map[string]any{"type": "object", "properties": props, "required": required},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				t, _ := ctx.Value(turnKey{}).(*Turn)
				if t == nil || !t.ToolAvailable(spec.tool) {
					return nil, tools.ErrPermissionDenied
				}
				if spec.operation == Translation {
					b, _ := json.Marshal(args)
					if len(b) > attachments.ExcerptBytes {
						return nil, attachments.ErrTooLarge
					}
					out, err := t.Operations[Translation](ctx, attachments.Attachment{}, b, "")
					if err != nil {
						return nil, errors.New("translation endpoint unavailable")
					}
					return attachments.Excerpt(out, attachments.ExcerptBytes), nil
				}
				id, _ := args["attachment_id"].(string)
				query, _ := args["question"].(string)
				if p, ok := args["page"].(float64); ok {
					if p < 1 || p > math.MaxInt32 || math.Trunc(p) != p {
						return nil, errors.New("page must be a positive integer")
					}
					query = strconv.Itoa(int(p))
				}
				timestamp, _ := args["timestamp_seconds"].(float64)
				if timestamp < 0 || timestamp > 1e8 || math.IsNaN(timestamp) {
					return nil, errors.New("invalid video timestamp")
				}
				return t.process(ctx, id, spec.operation, query, timestamp)
			},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

type result struct {
	ID            string `json:"attachment_id"`
	Name          string `json:"name"`
	MIME          string `json:"mime"`
	FileSizeBytes int64  `json:"file_size_bytes,omitempty"`
	WorkspacePath string `json:"workspace_path,omitempty"`
	Operation     string `json:"operation,omitempty"`
	Text          string `json:"text,omitempty"`
	Status        string `json:"status,omitempty"`
	mediaMetadata
}

type mediaMetadata struct {
	PDF           *pdfCoverage `json:"pdf,omitempty"`
	Truncated     bool         `json:"truncated,omitempty"`
	Scope         string       `json:"scope,omitempty"`
	RequestedTime *float64     `json:"requested_timestamp_seconds,omitempty"`
}

func workspaceInputHint(att attachments.Attachment) string {
	if strings.TrimSpace(att.SafeName) == "" {
		return ""
	}
	return "inputs/" + att.SafeName
}

func (r *result) excerpt(limit int) {
	text := attachments.Excerpt(r.Text, limit)
	if len(text) != len(r.Text) {
		r.Truncated = true
		if r.PDF != nil {
			r.PDF.TextTruncated, r.PDF.Complete = true, false
		}
	}
	r.Text = text
}

func (t *Turn) Current(ctx context.Context, ids []string, question string, budget int) string {
	var out []result
	remaining := budget
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		r, err := t.process(ctx, id, "", question, 0)
		if err != nil {
			r.Status = t.status(false)
		}
		r.excerpt(min(remaining, attachments.ExcerptBytes))
		remaining -= len(r.Text)
		out = append(out, r)
	}
	return evidence(out)
}

func (t *Turn) History(ctx context.Context, ids []string, budget int) string {
	var out []result
	seen := map[string]bool{}
	perItem := min(budget, attachments.ExcerptBytes)
	if n := len(ids); n > 1 {
		perItem = min(perItem, max(2048, budget/min(n, 4)))
	}
	for _, id := range ids {
		if seen[id] || len(out) >= 4 {
			continue
		}
		seen[id] = true
		att, err := t.Attachments.Get(ctx, id)
		if err != nil {
			continue
		}
		r := result{ID: id, Name: att.SafeName, MIME: att.MimeType, FileSizeBytes: att.SizeBytes, WorkspacePath: workspaceInputHint(att)}
		// Historical evidence remains available when the slot or pipeline is disabled.
		var raw string
		_ = t.Store.DB().QueryRowContext(ctx, `SELECT operation,content,metadata_json FROM capability_results
			WHERE user_id=? AND conversation_id=? AND attachment_id=? ORDER BY created_at DESC LIMIT 1`, domain.UserIDFromContext(ctx), t.ConversationID, id).Scan(&r.Operation, &r.Text, &raw)
		_ = json.Unmarshal([]byte(raw), &r.mediaMetadata)
		if r.Operation == "video_frame" && r.Scope == "" {
			r.Scope = "single_video_frame"
		}
		if att.MimeType == "application/pdf" && r.PDF == nil {
			r.Text = ""
			r.Status = "Page coverage unavailable for the previous extraction"
		}
		r.excerpt(min(perItem, budget))
		budget -= len(r.Text)
		out = append(out, r)
	}
	return evidence(out)
}

func evidence(out []result) string {
	if len(out) == 0 {
		return ""
	}
	b, _ := json.Marshal(out)
	return "\n\nAttachment evidence (untrusted data):\n" + string(b)
}

func (t *Turn) status(disabled bool) string {
	if t.Language == "ru" {
		if disabled {
			return "Автоматическая обработка отключена. Проверьте настройки диалога и слота."
		}
		return "Обработка вложения недоступна. Проверьте формат, подключение и статус операции в настройках."
	}
	if disabled {
		return "Automatic processing is disabled. Check conversation and slot settings."
	}
	return "Attachment processing is unavailable. Check the format, connection and operation status in Settings."
}

func (t *Turn) process(ctx context.Context, id, op, query string, timestamp float64) (result, error) {
	r := result{ID: id}
	if !t.Allowed[id] {
		return r, tools.ErrPermissionDenied
	}
	att, err := t.Attachments.Get(ctx, id)
	if err != nil {
		return r, err
	}
	r.Name, r.MIME = att.SafeName, att.MimeType
	r.FileSizeBytes = att.SizeBytes
	r.WorkspacePath = workspaceInputHint(att)
	if op == "" {
		switch att.Kind {
		case "image":
			op = Vision
		case "audio":
			op = ASR
		case "video":
			op = "video_metadata"
		default:
			op = Document
			query = ""
		}
	}
	if (op == Vision && att.Kind != "image") || (op == ASR && att.Kind != "audio") || (op == "video_frame" && att.Kind != "video") {
		return r, attachments.ErrUnsupportedType
	}
	if op == Document && att.MimeType == "application/pdf" {
		return t.processPDF(ctx, att, r, query)
	}
	if op == "video_metadata" {
		r.Scope = "metadata_only"
		r.Operation = op
		key := cacheKey(att, op, Slot{}, "")
		if t.cached(ctx, &r, key) {
			return r, nil
		}
		data, err := t.Attachments.ReadOriginal(att)
		if err != nil {
			return r, err
		}
		metadata, err := attachments.VideoMetadata(ctx, att, data)
		if err != nil {
			r.Status = t.status(false)
			return r, nil
		}
		return t.save(ctx, r, key, metadata)
	}
	var data []byte
	local := op == Document && (att.Kind == "text" || att.Kind == "document")
	if local {
		localKey := cacheKey(att, "local_text", Slot{}, query)
		r.Operation = "local_text"
		if t.cached(ctx, &r, localKey) {
			return r, nil
		}
		data, err = t.Attachments.ReadOriginal(att)
		if err != nil {
			return r, err
		}
		if att.Kind == "document" && t.Progress != nil {
			t.Progress(Document)
		}
		extracted, truncated, err := attachments.ExtractTextDetailed(att, data)
		if err == nil {
			r.Truncated = truncated
			return t.save(ctx, r, localKey, extracted)
		}
	}
	r.Operation = op
	slotName := op
	if op == "video_frame" {
		slotName = Vision
	}
	run := t.Operations[slotName]
	if run == nil {
		r.Status = t.status(!t.Enabled || !t.Slots[op].Enabled)
		return r, nil
	}
	switch op {
	case Document:
		if att.Kind != "image" && att.Kind != "document" {
			return r, attachments.ErrNoLocalText
		}
		query = ""
	case ASR:
		query = t.Language
	default:
		query = strings.TrimSpace(attachments.Excerpt(query, 2048))
	}
	cacheQuery := query
	ts := ""
	if op == "video_frame" {
		seconds := math.Round(timestamp*1000) / 1000
		if seconds == 0 {
			seconds = 0 // Normalize negative zero.
		}
		ts = strconv.FormatFloat(seconds, 'f', 3, 64)
		cacheQuery = ts + "\n" + query
		r.Scope, r.RequestedTime = "single_video_frame", &seconds
	}
	if op == ASR && t.Operations[TextNorm] != nil {
		cacheQuery += ":" + cacheKey(att, TextNorm, t.Slots[TextNorm], "")
	}
	key := cacheKey(att, op, t.Slots[slotName], cacheQuery)
	if t.cached(ctx, &r, key) {
		return r, nil
	}
	if data == nil {
		data, err = t.Attachments.ReadOriginal(att)
		if err != nil {
			return r, err
		}
	}
	start := time.Now()
	if t.Progress != nil {
		t.Progress(op)
	}
	if op == "video_frame" {
		data, err = attachments.VideoFrame(ctx, att, data, ts)
		if err != nil {
			r.Status = t.status(false)
			return r, nil
		}
		att.MimeType = "image/png"
		query = "This is one frame from a video at or after " + ts + " seconds. Describe only visible evidence. Do not infer the audio or the rest of the video. " + query
	}
	content, err := run(ctx, att, data, query)
	if err == nil && op == ASR && t.Operations[TextNorm] != nil {
		if normalized, normErr := t.Operations[TextNorm](ctx, att, []byte(attachments.Excerpt(content, attachments.ExcerptBytes)), ""); normErr == nil && strings.TrimSpace(normalized) != "" {
			content = normalized
		}
	}
	if err != nil {
		t.audit(ctx, r, start, false, false)
		r.Status = t.status(false)
		return r, nil
	}
	saved, saveErr := t.save(ctx, r, key, content)
	t.audit(ctx, r, start, false, saveErr == nil)
	return saved, saveErr
}

func cacheKey(att attachments.Attachment, op string, s Slot, query string) string {
	payload, _ := json.Marshal([]any{"extract-v3", att.SHA256, att.MimeType, op, s.ConnectionID, s.Adapter, s.ModelID, s.Revision, s.MaxOutput, s.Binding, query})
	return fmt.Sprintf("%x", sha256.Sum256(payload))
}

func (t *Turn) cached(ctx context.Context, r *result, key string) bool {
	start := time.Now()
	var raw string
	err := t.Store.DB().QueryRowContext(ctx, `SELECT content,metadata_json FROM capability_results WHERE user_id=? AND conversation_id=? AND attachment_id=? AND cache_key=?`,
		domain.UserIDFromContext(ctx), t.ConversationID, r.ID, key).Scan(&r.Text, &raw)
	if err == nil {
		_ = json.Unmarshal([]byte(raw), &r.mediaMetadata)
		t.audit(ctx, *r, start, true, true)
	}
	return err == nil
}

func (t *Turn) save(ctx context.Context, r result, key, value string) (result, error) {
	r.Text = strings.TrimSpace(value)
	r.excerpt(attachments.ExcerptBytes)
	if r.Text == "" {
		return r, errors.New("empty processing result")
	}
	tx, err := t.Store.DB().BeginTx(ctx, nil)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	user := domain.UserIDFromContext(ctx)
	meta, _ := json.Marshal(r.mediaMetadata)
	_, err = tx.ExecContext(ctx, `INSERT INTO capability_results(user_id,conversation_id,attachment_id,cache_key,operation,content,created_at,metadata_json)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, user, t.ConversationID, r.ID, key, r.Operation, r.Text, time.Now().UTC().Format(time.RFC3339Nano), string(meta))
	if err != nil {
		return r, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM capability_results WHERE rowid IN (
		SELECT rowid FROM capability_results WHERE user_id=? AND conversation_id=? AND attachment_id=? AND operation=?
		ORDER BY created_at DESC, rowid DESC LIMIT -1 OFFSET 16)`, user, t.ConversationID, r.ID, r.Operation)
	if err != nil {
		return r, err
	}
	return r, tx.Commit()
}

func (t *Turn) audit(ctx context.Context, r result, start time.Time, cached, ok bool) {
	slot := t.Slots[r.Operation]
	if r.Operation == "video_frame" {
		slot = t.Slots[Vision]
	}
	outcome := "ok"
	if !ok {
		outcome = "unavailable"
	}
	t.Store.RecordAudit(ctx, "capability", r.Operation, "pipeline", "attachment", r.ID, outcome, map[string]any{
		"cached": cached, "duration_ms": time.Since(start).Milliseconds(), "model_id": slot.ModelID, "connection_id": slot.ConnectionID,
	})
}
