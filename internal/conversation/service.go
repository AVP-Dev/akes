package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	contextbuilder "github.com/AVP-Dev/akes/internal/context"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

// Conversation represents a chat session optionally bound to a project.
type Conversation struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id,omitempty"`
	Title     string `json:"title"`
	Language  string `json:"language"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// StoredMessage represents a persisted message in SQLite.
type StoredMessage struct {
	ID            string         `json:"id"`
	Conversation  string         `json:"conversation_id"`
	Role          string         `json:"role"`
	Content       string         `json:"content"`
	ToolCalls     []llm.ToolCall `json:"tool_calls,omitempty"`
	ToolCallID    string         `json:"tool_call_id,omitempty"`
	ToolName      string         `json:"tool_name,omitempty"`
	AttachmentIDs []string       `json:"attachment_ids,omitempty"`
	ModelID       string         `json:"model_id,omitempty"`
	TokenInput    int            `json:"token_input,omitempty"`
	TokenOutput   int            `json:"token_output,omitempty"`
	CorrelationID string         `json:"correlation_id,omitempty"`
	CreatedAt     string         `json:"created_at"`
}

// StreamEvent is emitted over SSE to connected clients.
type StreamEvent struct {
	Type    string `json:"type"` // "user_saved", "thinking", "delta", "tool_start", "tool_result", "done", "error", "idle"
	Content string `json:"content,omitempty"`
	MsgID   string `json:"msg_id,omitempty"`
	Tool    string `json:"tool,omitempty"`
	Args    string `json:"args,omitempty"`
	OK      bool   `json:"ok,omitempty"`
	Error   string `json:"error,omitempty"`
}

// MemoryHook supplies relevant memory snippets and optional post-turn extraction.
type MemoryHook interface {
	LoadUserPreferences(ctx context.Context) ([]contextbuilder.MemorySnippet, error)
	RetrieveRelevant(ctx context.Context, projectID, query string, limit int) ([]contextbuilder.MemorySnippet, error)
	ProposeFromTurn(ctx context.Context, projectID, convID, userMsg, assistantMsg string)
}

// ProjectHook loads active project context and task context when bound to a conversation.
type ProjectHook interface {
	GetProjectContext(ctx context.Context, projectID string) (*contextbuilder.ProjectContext, error)
}

// AttachmentPartResolver resolves attachment IDs into multimodal ContentParts for vision models.
type AttachmentPartResolver interface {
	ResolveMessageParts(ctx context.Context, text string, attachmentIDs []string) ([]llm.ContentPart, bool, error)
}

// Service manages conversations, persistence, SSE broadcasting, and the Core Agent Loop.
type Service struct {
	store       *storage.Store
	llmManager  *llm.Manager
	registry    *tools.Registry
	logger      *observability.Logger
	redactor    *security.Redactor
	maxIter     int
	loopTimeout time.Duration
	memHook     MemoryHook
	projHook    ProjectHook
	attResolver AttachmentPartResolver
	toolFilter  func(ctx context.Context, defs []llm.ToolDefinition) []llm.ToolDefinition

	mu           sync.Mutex
	activeRuns   map[string]context.CancelFunc
	pendingRuns  map[string]bool
	activeEvents map[string][]StreamEvent
	activeOwners map[string]string
	bgSeq        uint64
	bgCancels    map[string]map[uint64]context.CancelFunc
	subscribers  map[string][]chan StreamEvent
	baseCtx      context.Context
	cancelAll    context.CancelFunc
	wg           sync.WaitGroup
}

// NewService creates a Conversation + Agent Loop service.
func NewService(
	store *storage.Store,
	llmManager *llm.Manager,
	registry *tools.Registry,
	logger *observability.Logger,
	redactor *security.Redactor,
	maxIter int,
	loopTimeoutSec int,
) *Service {
	if maxIter <= 0 {
		maxIter = 15
	}
	if loopTimeoutSec <= 0 {
		loopTimeoutSec = 180
	}
	if redactor == nil {
		redactor = security.NewRedactor()
	}
	baseCtx, cancelAll := context.WithCancel(context.Background())
	return &Service{
		store:        store,
		llmManager:   llmManager,
		registry:     registry,
		logger:       logger,
		redactor:     redactor,
		maxIter:      maxIter,
		loopTimeout:  time.Duration(loopTimeoutSec) * time.Second,
		activeRuns:   make(map[string]context.CancelFunc),
		pendingRuns:  make(map[string]bool),
		activeEvents: make(map[string][]StreamEvent),
		activeOwners: make(map[string]string),
		bgCancels:    make(map[string]map[uint64]context.CancelFunc),
		subscribers:  make(map[string][]chan StreamEvent),
		baseCtx:      baseCtx,
		cancelAll:    cancelAll,
	}
}

// StartTurnAsync launches RunTurn in a tracked background goroutine bound to the service lifecycle,
// preserving the authenticated user identity and correlation ID without inheriting HTTP request cancellation.
func (s *Service) StartTurnAsync(reqCtx context.Context, convID, userText string, attachmentIDs []string) {
	corrID := domain.CorrelationID(reqCtx)
	user := domain.UserFromContext(reqCtx)
	s.mu.Lock()
	s.pendingRuns[convID] = true
	delete(s.activeEvents, convID)
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx := domain.WithCorrelationID(s.baseCtx, corrID)
		if user != nil {
			ctx = domain.WithUser(ctx, user)
		}
		if _, err := s.RunTurn(ctx, convID, userText, attachmentIDs); err != nil {
			s.mu.Lock()
			delete(s.pendingRuns, convID)
			s.mu.Unlock()
		}
	}()
}

func (s *Service) registerBGCancel(userID string, cancel context.CancelFunc) func() {
	if userID == "" || cancel == nil {
		return func() {}
	}
	s.mu.Lock()
	s.bgSeq++
	id := s.bgSeq
	if s.bgCancels[userID] == nil {
		s.bgCancels[userID] = make(map[uint64]context.CancelFunc)
	}
	s.bgCancels[userID][id] = cancel
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		if m, ok := s.bgCancels[userID]; ok {
			delete(m, id)
			if len(m) == 0 {
				delete(s.bgCancels, userID)
			}
		}
		s.mu.Unlock()
	}
}

// Shutdown cancels all active conversation turns, LLM requests, and memory extraction goroutines,
// waiting until they exit or ctx expires.
func (s *Service) Shutdown(ctx context.Context) error {
	if s.cancelAll != nil {
		s.cancelAll()
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) SetHooks(mem MemoryHook, proj ProjectHook, att AttachmentPartResolver) {
	s.memHook = mem
	s.projHook = proj
	s.attResolver = att
}

// SetToolFilter registers an optional per-turn tool filter (e.g. for user web/host tool toggles).
func (s *Service) SetToolFilter(fn func(ctx context.Context, defs []llm.ToolDefinition) []llm.ToolDefinition) {
	s.toolFilter = fn
}

// CreateConversation creates and persists a new conversation.
func (s *Service) CreateConversation(ctx context.Context, projectID, title, language string) (Conversation, error) {
	if strings.TrimSpace(title) == "" {
		title = "New conversation"
	}
	if language != "ru" && language != "en" {
		language = "ru"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	conv := Conversation{
		ID:        domain.NewID("conv"),
		ProjectID: strings.TrimSpace(projectID),
		Title:     strings.TrimSpace(title),
		Language:  language,
		CreatedAt: now,
		UpdatedAt: now,
	}
	var projVal any = nil
	if conv.ProjectID != "" {
		projVal = conv.ProjectID
	}
	userID := domain.UserIDFromContext(ctx)
	_, err := s.store.DB().ExecContext(ctx,
		`INSERT INTO conversations(id, user_id, project_id, title, language, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		conv.ID, userID, projVal, conv.Title, conv.Language, conv.CreatedAt, conv.UpdatedAt,
	)
	return conv, err
}

// ListConversations returns recent conversations optionally filtered by projectID.
func (s *Service) ListConversations(ctx context.Context, projectID string, limit int) ([]Conversation, error) {
	if limit <= 0 {
		limit = 50
	}
	userID := domain.UserIDFromContext(ctx)
	var rows *sql.Rows
	var err error
	if projectID != "" {
		rows, err = s.store.DB().QueryContext(ctx,
			`SELECT id, COALESCE(project_id, ''), title, language, created_at, updated_at FROM conversations WHERE user_id = ? AND project_id = ? ORDER BY updated_at DESC LIMIT ?`,
			userID, projectID, limit,
		)
	} else {
		rows, err = s.store.DB().QueryContext(ctx,
			`SELECT id, COALESCE(project_id, ''), title, language, created_at, updated_at FROM conversations WHERE user_id = ? ORDER BY updated_at DESC LIMIT ?`,
			userID, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Conversation
	for rows.Next() {
		var c Conversation
		if err := rows.Scan(&c.ID, &c.ProjectID, &c.Title, &c.Language, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetConversation fetches a conversation by ID.
func (s *Service) GetConversation(ctx context.Context, id string) (Conversation, error) {
	userID := domain.UserIDFromContext(ctx)
	var c Conversation
	err := s.store.DB().QueryRowContext(ctx,
		`SELECT id, COALESCE(project_id, ''), title, language, created_at, updated_at FROM conversations WHERE id = ? AND user_id = ?`,
		id, userID,
	).Scan(&c.ID, &c.ProjectID, &c.Title, &c.Language, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

// UpdateConversationProject updates the project bound to a conversation.
func (s *Service) UpdateConversationProject(ctx context.Context, convID, projectID string) error {
	userID := domain.UserIDFromContext(ctx)
	var projVal any = nil
	if strings.TrimSpace(projectID) != "" {
		projVal = strings.TrimSpace(projectID)
	}
	_, err := s.store.DB().ExecContext(ctx,
		`UPDATE conversations SET project_id = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
		projVal, time.Now().UTC().Format(time.RFC3339Nano), convID, userID,
	)
	return err
}

// DeleteConversation stops any active run and removes the conversation owned by the current user.
func (s *Service) DeleteConversation(ctx context.Context, convID string) error {
	userID := domain.UserIDFromContext(ctx)
	s.Stop(convID)
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `DELETE FROM conversations WHERE id = ? AND user_id = ?`, convID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	_, _ = tx.ExecContext(ctx, `DELETE FROM messages WHERE conversation_id = ?`, convID)
	_, _ = tx.ExecContext(ctx, `DELETE FROM conversation_summaries WHERE conversation_id = ?`, convID)
	_, _ = tx.ExecContext(ctx, `DELETE FROM role_profiles WHERE user_id = ? AND scope_type = 'conversation' AND scope_id = ?`, userID, convID)
	return tx.Commit()
}

// AppendMessage persists a message and bumps conversation updated_at.
func (s *Service) AppendMessage(ctx context.Context, m StoredMessage) (StoredMessage, error) {
	if m.ID == "" {
		m.ID = domain.NewID("msg")
	}
	if m.CreatedAt == "" {
		m.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if m.CorrelationID == "" {
		m.CorrelationID = domain.CorrelationID(ctx)
	}
	tcJSON := "[]"
	if len(m.ToolCalls) > 0 {
		if b, err := json.Marshal(m.ToolCalls); err == nil {
			tcJSON = string(b)
		}
	}
	attJSON := "[]"
	if len(m.AttachmentIDs) > 0 {
		if b, err := json.Marshal(m.AttachmentIDs); err == nil {
			attJSON = string(b)
		}
	}
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return m, err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO messages(id, conversation_id, role, content, tool_calls_json, tool_call_id, tool_name, attachment_ids_json, model_id, token_input, token_output, correlation_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.Conversation, m.Role, m.Content, tcJSON, m.ToolCallID, m.ToolName, attJSON, m.ModelID, m.TokenInput, m.TokenOutput, m.CorrelationID, m.CreatedAt,
	)
	if err != nil {
		_ = tx.Rollback()
		return m, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE conversations SET updated_at = ? WHERE id = ?`, m.CreatedAt, m.Conversation)
	if err != nil {
		_ = tx.Rollback()
		return m, err
	}
	return m, tx.Commit()
}

// ListMessages returns messages in chronological order scoped to the current user.
func (s *Service) ListMessages(ctx context.Context, convID string, limit int) ([]StoredMessage, error) {
	if limit <= 0 {
		limit = 200
	}
	userID := domain.UserIDFromContext(ctx)
	rows, err := s.store.DB().QueryContext(ctx,
		`SELECT m.id, m.conversation_id, m.role, m.content, m.tool_calls_json, m.tool_call_id, m.tool_name, m.attachment_ids_json, m.model_id, m.token_input, m.token_output, m.correlation_id, m.created_at
		 FROM messages m
		 JOIN conversations c ON c.id = m.conversation_id
		 WHERE m.conversation_id = ? AND c.user_id = ? ORDER BY m.rowid ASC LIMIT ?`,
		convID, userID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredMessage
	for rows.Next() {
		var m StoredMessage
		var tcJSON, attJSON string
		if err := rows.Scan(&m.ID, &m.Conversation, &m.Role, &m.Content, &tcJSON, &m.ToolCallID, &m.ToolName, &attJSON, &m.ModelID, &m.TokenInput, &m.TokenOutput, &m.CorrelationID, &m.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(tcJSON), &m.ToolCalls)
		_ = json.Unmarshal([]byte(attJSON), &m.AttachmentIDs)
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteMessagesFrom stops any active turn and deletes msgID (if inclusive) and all subsequent messages in convID.
func (s *Service) DeleteMessagesFrom(ctx context.Context, convID, msgID string, inclusive bool) error {
	userID := domain.UserIDFromContext(ctx)
	s.Stop(convID)
	var targetRowID int64
	err := s.store.DB().QueryRowContext(ctx,
		`SELECT m.rowid FROM messages m
		 JOIN conversations c ON c.id = m.conversation_id
		 WHERE m.id = ? AND m.conversation_id = ? AND c.user_id = ?`,
		msgID, convID, userID,
	).Scan(&targetRowID)
	if err != nil {
		return err
	}
	op := ">"
	if inclusive {
		op = ">="
	}
	_, err = s.store.DB().ExecContext(ctx,
		`DELETE FROM messages WHERE conversation_id = ? AND rowid `+op+` ?`,
		convID, targetRowID,
	)
	return err
}

// SearchMessagesFTS searches original conversation history via SQLite FTS5 (unicode61 + trigram).
func (s *Service) SearchMessagesFTS(ctx context.Context, query string, projectID string, limit int) ([]StoredMessage, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	tokens := strings.FieldsFunc(q, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' && r != '.'
	})
	var parts []string
	for _, tok := range tokens {
		if len([]rune(tok)) >= 3 {
			parts = append(parts, `"`+strings.ReplaceAll(tok, `"`, `""`)+`"`)
		}
	}
	userID := domain.UserIDFromContext(ctx)
	if len(parts) == 0 {
		like := "%" + strings.ToLower(q) + "%"
		var rows *sql.Rows
		var err error
		if projectID != "" {
			rows, err = s.store.DB().QueryContext(ctx, `
				SELECT m.id, m.conversation_id, m.role, m.content, m.created_at
				FROM messages m
				JOIN conversations c ON c.id = m.conversation_id
				WHERE c.user_id = ? AND LOWER(m.content) LIKE ? AND c.project_id = ?
				ORDER BY m.rowid DESC LIMIT ?`, userID, like, projectID, limit)
		} else {
			rows, err = s.store.DB().QueryContext(ctx, `
				SELECT m.id, m.conversation_id, m.role, m.content, m.created_at
				FROM messages m
				JOIN conversations c ON c.id = m.conversation_id
				WHERE c.user_id = ? AND LOWER(m.content) LIKE ?
				ORDER BY m.rowid DESC LIMIT ?`, userID, like, limit)
		}
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []StoredMessage
		for rows.Next() {
			var m StoredMessage
			if err := rows.Scan(&m.ID, &m.Conversation, &m.Role, &m.Content, &m.CreatedAt); err != nil {
				return nil, err
			}
			out = append(out, m)
		}
		return out, rows.Err()
	}
	safeQ := strings.Join(parts, " OR ")
	var rows *sql.Rows
	var err error
	if projectID != "" {
		rows, err = s.store.DB().QueryContext(ctx, `
			SELECT m.id, m.conversation_id, m.role, m.content, m.created_at
			FROM messages_trigram_fts f
			JOIN messages m ON m.id = f.message_id
			JOIN conversations c ON c.id = m.conversation_id
			WHERE messages_trigram_fts MATCH ? AND c.user_id = ? AND c.project_id = ?
			ORDER BY bm25(messages_trigram_fts) LIMIT ?`,
			safeQ, userID, projectID, limit,
		)
	} else {
		rows, err = s.store.DB().QueryContext(ctx, `
			SELECT m.id, m.conversation_id, m.role, m.content, m.created_at
			FROM messages_trigram_fts f
			JOIN messages m ON m.id = f.message_id
			JOIN conversations c ON c.id = m.conversation_id
			WHERE messages_trigram_fts MATCH ? AND c.user_id = ?
			ORDER BY bm25(messages_trigram_fts) LIMIT ?`,
			safeQ, userID, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredMessage
	for rows.Next() {
		var m StoredMessage
		if err := rows.Scan(&m.ID, &m.Conversation, &m.Role, &m.Content, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SaveSummary stores a conversation summary without modifying original messages.
func (s *Service) SaveSummary(ctx context.Context, convID, summary string, coveredRowID int64) error {
	_, err := s.store.DB().ExecContext(ctx,
		`INSERT INTO conversation_summaries(id, conversation_id, summary_text, covered_until_rowid, created_at) VALUES (?, ?, ?, ?, ?)`,
		domain.NewID("sum"), convID, summary, coveredRowID, time.Now().UTC().Format(time.RFC3339Nano),
	)
	return err
}

// GetLatestSummary fetches the latest summary for a conversation.
func (s *Service) GetLatestSummary(ctx context.Context, convID string) (string, error) {
	var text string
	err := s.store.DB().QueryRowContext(ctx,
		`SELECT summary_text FROM conversation_summaries WHERE conversation_id = ? ORDER BY rowid DESC LIMIT 1`,
		convID,
	).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return text, err
}

// Subscribe creates an SSE event channel for convID.
func (s *Service) Subscribe(convID string) (<-chan StreamEvent, func()) {
	_, ch, unsub := s.SubscribeWithReplay(convID)
	return ch, unsub
}

// SubscribeWithReplay atomically returns any buffered events for the currently active turn along with a live channel.
func (s *Service) SubscribeWithReplay(convID string) ([]StreamEvent, <-chan StreamEvent, func()) {
	ch := make(chan StreamEvent, 256)
	s.mu.Lock()
	var replay []StreamEvent
	if _, running := s.activeRuns[convID]; running || s.pendingRuns[convID] {
		replay = append([]StreamEvent(nil), s.activeEvents[convID]...)
	}
	s.subscribers[convID] = append(s.subscribers[convID], ch)
	s.mu.Unlock()
	unsub := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		subs := s.subscribers[convID]
		for i, sub := range subs {
			if sub == ch {
				s.subscribers[convID] = append(subs[:i], subs[i+1:]...)
				close(ch)
				break
			}
		}
	}
	return replay, ch, unsub
}

func (s *Service) emit(convID string, evt StreamEvent) {
	s.mu.Lock()
	if _, running := s.activeRuns[convID]; running || s.pendingRuns[convID] {
		buf := s.activeEvents[convID]
		if len(buf) < 4096 {
			s.activeEvents[convID] = append(buf, evt)
		}
	}
	subs := append([]chan StreamEvent(nil), s.subscribers[convID]...)
	s.mu.Unlock()
	isTerminal := evt.Type == "done" || evt.Type == "error"
	for _, ch := range subs {
		select {
		case ch <- evt:
		default:
			if isTerminal {
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- evt:
				default:
				}
			}
		}
	}
}

// Stop cancels an active Agent Loop run for convID.
func (s *Service) Stop(convID string) bool {
	s.mu.Lock()
	cancel, ok := s.activeRuns[convID]
	s.mu.Unlock()
	if ok && cancel != nil {
		cancel()
		return true
	}
	return false
}

// StopByUser cancels all active Agent Loop runs owned by userID and notifies subscribers.
func (s *Service) StopByUser(userID string) int {
	if userID == "" {
		return 0
	}
	s.mu.Lock()
	var targets []struct {
		convID string
		cancel context.CancelFunc
	}
	for cid, owner := range s.activeOwners {
		if owner == userID {
			if c, ok := s.activeRuns[cid]; ok && c != nil {
				targets = append(targets, struct {
					convID string
					cancel context.CancelFunc
				}{cid, c})
			}
		}
	}
	var bgTargets []context.CancelFunc
	if m, ok := s.bgCancels[userID]; ok {
		for _, c := range m {
			bgTargets = append(bgTargets, c)
		}
		delete(s.bgCancels, userID)
	}
	s.mu.Unlock()
	for _, c := range bgTargets {
		c()
	}
	for _, t := range targets {
		t.cancel()
		s.emit(t.convID, StreamEvent{Type: "error", Error: "session revoked or account blocked"})
	}
	return len(targets)
}

// IsRunning reports whether an Agent Loop turn is active for convID.
func (s *Service) IsRunning(convID string) bool {
	if convID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.activeRuns[convID]
	return ok || s.pendingRuns[convID]
}

// RunTurn executes a full user turn through the Core Agent Loop.
func (s *Service) RunTurn(ctx context.Context, convID, userText string, attachmentIDs []string) (StoredMessage, error) {
	conv, err := s.GetConversation(ctx, convID)
	if err != nil {
		return StoredMessage{}, fmt.Errorf("load conversation: %w", err)
	}

	userText = strings.TrimSpace(userText)
	if userText == "" && len(attachmentIDs) == 0 {
		return StoredMessage{}, errors.New("message text or attachment is required")
	}

	// Persist user message immediately so original history is never lost.
	userMsg, err := s.AppendMessage(ctx, StoredMessage{
		Conversation:  convID,
		Role:          "user",
		Content:       userText,
		AttachmentIDs: attachmentIDs,
	})
	if err != nil {
		return StoredMessage{}, err
	}

	// Update title from first message if still generic.
	if (conv.Title == "New conversation" || conv.Title == "Новый диалог") && userText != "" {
		title := userText
		if len([]rune(title)) > 60 {
			title = string([]rune(title)[:60]) + "..."
		}
		_, _ = s.store.DB().ExecContext(ctx, `UPDATE conversations SET title = ? WHERE id = ?`, title, convID)
	}

	runCtx, cancel := context.WithTimeout(ctx, s.loopTimeout)
	defer cancel()

	s.mu.Lock()
	if prev, running := s.activeRuns[convID]; running && prev != nil {
		prev()
	}
	delete(s.pendingRuns, convID)
	s.activeRuns[convID] = cancel
	s.activeEvents[convID] = nil
	s.activeOwners[convID] = domain.UserIDFromContext(ctx)
	s.mu.Unlock()
	s.emit(convID, StreamEvent{Type: "user_saved", MsgID: userMsg.ID})

	defer func() {
		s.mu.Lock()
		delete(s.activeRuns, convID)
		delete(s.pendingRuns, convID)
		delete(s.activeEvents, convID)
		delete(s.activeOwners, convID)
		s.mu.Unlock()
	}()

	roleName := "conversation"
	if conv.ProjectID != "" {
		roleName = "supervisor"
	}
	resolved, err := s.llmManager.ResolveForRole(runCtx, llm.RoleTarget{
		Role:           roleName,
		ProjectID:      conv.ProjectID,
		ConversationID: convID,
	})
	if err != nil || resolved.Provider == nil {
		if err == nil {
			err = errors.New("LLM provider is not configured")
		}
		s.emit(convID, StreamEvent{Type: "error", Error: err.Error()})
		return StoredMessage{}, err
	}
	provider := resolved.Provider

	// Resolve attachments and switch to Vision provider only when images are present.
	hasImages := false
	var lastMsgParts []llm.ContentPart
	if len(attachmentIDs) > 0 && s.attResolver != nil {
		parts, imgs, rErr := s.attResolver.ResolveMessageParts(runCtx, userText, attachmentIDs)
		if rErr != nil {
			s.emit(convID, StreamEvent{Type: "error", Error: rErr.Error()})
			return StoredMessage{}, rErr
		}
		hasImages = imgs
		lastMsgParts = parts
	}
	if hasImages {
		vpRes, vErr := s.llmManager.ResolveForRole(runCtx, llm.RoleTarget{
			Role:           "vision",
			ProjectID:      conv.ProjectID,
			ConversationID: convID,
		})
		if vErr != nil {
			msg := vErr.Error()
			s.emit(convID, StreamEvent{Type: "error", Error: msg})
			return StoredMessage{}, vErr
		}
		provider = vpRes.Provider
	}

	var toolDefs []llm.ToolDefinition
	if s.registry != nil {
		// Strictly exclude EXECUTE/PUBLISH/DESTRUCTIVE tools from conversational Supervisor Agent Loop.
		toolDefs = s.registry.DefinitionsForAccess(domain.AccessRead, domain.AccessPrepare)
		if s.toolFilter != nil {
			toolDefs = s.toolFilter(runCtx, toolDefs)
		}
	}

	var userPrefs, relMem []contextbuilder.MemorySnippet
	if s.memHook != nil {
		userPrefs, _ = s.memHook.LoadUserPreferences(runCtx)
		relMem, _ = s.memHook.RetrieveRelevant(runCtx, conv.ProjectID, userText, 8)
	}

	var projCtx *contextbuilder.ProjectContext
	if s.projHook != nil && conv.ProjectID != "" {
		projCtx, _ = s.projHook.GetProjectContext(runCtx, conv.ProjectID)
	}

	summary, _ := s.GetLatestSummary(runCtx, convID)

	seenCalls := make(map[string]int)
	var finalMsg StoredMessage

	for iter := 0; iter < s.maxIter; iter++ {
		if runCtx.Err() != nil {
			s.emit(convID, StreamEvent{Type: "error", Error: runCtx.Err().Error()})
			return finalMsg, runCtx.Err()
		}

		storedMsgs, err := s.ListMessages(runCtx, convID, 200)
		if err != nil {
			return finalMsg, err
		}
		llmMsgs := toLLMMessages(storedMsgs, lastMsgParts)
		lastMsgParts = nil // already attached to the latest user message in storedMsgs on iter 0

		built := contextbuilder.Build(contextbuilder.BuildInput{
			SystemInstructions: systemPromptForLang(conv.Language),
			UserPreferences:    userPrefs,
			Project:            projCtx,
			RelevantMemory:     relMem,
			Summary:            summary,
			RecentMessages:     llmMsgs,
			Tools:              toolDefs,
			ContextLimit:       provider.Profile().ContextLimit,
			MaxOutputTokens:    provider.Profile().MaxOutputTokens,
		})

		if built.NeedsSummary && summary == "" && len(storedMsgs) > 6 {
			s.trySummarize(runCtx, convID, storedMsgs[:len(storedMsgs)-4])
			summary, _ = s.GetLatestSummary(runCtx, convID)
		}
		if built.BudgetExceeded {
			err := errors.New("message and system context exceed model context_limit; shorten message or remove large attachments")
			s.emit(convID, StreamEvent{Type: "error", Error: err.Error()})
			return finalMsg, err
		}

		resp, err := provider.Stream(runCtx, llm.ChatRequest{
			Messages: built.Messages,
			Tools:    toolDefs,
		}, func(d llm.StreamDelta) {
			if d.Reasoning != "" {
				s.emit(convID, StreamEvent{Type: "thinking", Content: d.Reasoning})
			}
			if d.Content != "" {
				s.emit(convID, StreamEvent{Type: "delta", Content: d.Content})
			}
		})
		if err != nil {
			safeErr := s.redactor.Redact(err.Error())
			s.emit(convID, StreamEvent{Type: "error", Error: safeErr})
			if !errors.Is(err, context.Canceled) {
				if errMsg, aErr := s.AppendMessage(context.Background(), StoredMessage{
					Conversation: convID,
					Role:         "assistant",
					Content:      "⚠️ Ошибка модели: " + safeErr,
				}); aErr == nil {
					finalMsg = errMsg
				}
			}
			return finalMsg, errors.New(safeErr)
		}

		storedContent := resp.Content
		if strings.TrimSpace(resp.Reasoning) != "" {
			storedContent = "<think>\n" + strings.TrimSpace(resp.Reasoning) + "\n</think>\n" + resp.Content
		}
		assistantMsg, err := s.AppendMessage(runCtx, StoredMessage{
			Conversation: convID,
			Role:         "assistant",
			Content:      storedContent,
			ToolCalls:    resp.ToolCalls,
			ModelID:      resp.Model,
			TokenInput:   resp.Usage.PromptTokens,
			TokenOutput:  resp.Usage.CompletionTokens,
		})
		if err != nil {
			return finalMsg, err
		}
		finalMsg = assistantMsg

		if len(resp.ToolCalls) == 0 {
			s.emit(convID, StreamEvent{Type: "done", Content: resp.Content, MsgID: assistantMsg.ID})
			if s.memHook != nil {
				bgUser := domain.UserFromContext(ctx)
				bgCorr := domain.CorrelationID(ctx)
				s.wg.Add(1)
				go func() {
					defer s.wg.Done()
					mCtx := domain.WithCorrelationID(s.baseCtx, bgCorr)
					if bgUser != nil {
						mCtx = domain.WithUser(mCtx, bgUser)
					}
					mCtx, mCancel := context.WithTimeout(mCtx, 45*time.Second)
					defer mCancel()
					unreg := s.registerBGCancel(domain.UserIDFromContext(mCtx), mCancel)
					defer unreg()
					s.memHook.ProposeFromTurn(mCtx, conv.ProjectID, convID, userText, resp.Content)
				}()
			}
			return finalMsg, nil
		}

		if s.registry == nil {
			break
		}

		// Execute tool calls, checking for repeated identical calls to stop infinite loops.
		repeatBlocked := false
		for _, tc := range resp.ToolCalls {
			sig := tc.Function.Name + ":" + strings.TrimSpace(tc.Function.Arguments)
			seenCalls[sig]++
			if seenCalls[sig] > 2 {
				repeatBlocked = true
				errText := fmt.Sprintf("Loop guard: repeated identical tool call %s blocked after 2 attempts.", tc.Function.Name)
				_, _ = s.AppendMessage(runCtx, StoredMessage{
					Conversation: convID,
					Role:         "tool",
					ToolCallID:   tc.ID,
					ToolName:     tc.Function.Name,
					Content:      errText,
				})
				continue
			}

			s.emit(convID, StreamEvent{Type: "tool_start", Tool: tc.Function.Name, Args: s.redactor.Redact(tc.Function.Arguments)})
			res := s.registry.Execute(runCtx, tc.Function.Name, tc.Function.Arguments)
			outContent := res.Output
			if !res.OK {
				outContent = "ERROR: " + res.Error
			}
			s.emit(convID, StreamEvent{Type: "tool_result", Tool: tc.Function.Name, OK: res.OK, Content: truncatePreview(outContent, 400)})
			_, _ = s.AppendMessage(runCtx, StoredMessage{
				Conversation: convID,
				Role:         "tool",
				ToolCallID:   tc.ID,
				ToolName:     tc.Function.Name,
				Content:      outContent,
			})
		}

		if repeatBlocked {
			stopNote := "Остановлено защитой от бесконечного цикла: модель повторила одинаковый вызов инструмента."
			if conv.Language == "en" {
				stopNote = "Stopped by loop guard: the model repeated an identical tool call."
			}
			finalMsg, _ = s.AppendMessage(runCtx, StoredMessage{
				Conversation: convID,
				Role:         "assistant",
				Content:      stopNote,
			})
			s.emit(convID, StreamEvent{Type: "done", Content: stopNote})
			return finalMsg, nil
		}
	}

	limitNote := fmt.Sprintf("Достигнут лимит итераций цикла (%d).", s.maxIter)
	if conv.Language == "en" {
		limitNote = fmt.Sprintf("Reached maximum agent loop iterations (%d).", s.maxIter)
	}
	finalMsg, _ = s.AppendMessage(runCtx, StoredMessage{
		Conversation: convID,
		Role:         "assistant",
		Content:      limitNote,
	})
	s.emit(convID, StreamEvent{Type: "done", Content: limitNote})
	return finalMsg, nil
}

func (s *Service) trySummarize(ctx context.Context, convID string, oldMsgs []StoredMessage) {
	res, err := s.llmManager.ResolveForRole(ctx, llm.RoleTarget{
		Role:           "memory",
		ConversationID: convID,
	})
	if err != nil || res.Provider == nil || len(oldMsgs) == 0 {
		return
	}
	prov := res.Provider
	var sb strings.Builder
	for _, m := range oldMsgs {
		if m.Content == "" {
			continue
		}
		fmt.Fprintf(&sb, "[%s]: %s\n", m.Role, truncatePreview(m.Content, 500))
	}
	resp, err := prov.Chat(ctx, llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: "Summarize the conversation concisely: key topics, decisions made, open questions, and current stage. Keep facts accurate."},
			{Role: "user", Content: sb.String()},
		},
		MaxOutputTokens: 600,
	})
	if err == nil && strings.TrimSpace(resp.Content) != "" {
		_ = s.SaveSummary(ctx, convID, strings.TrimSpace(resp.Content), int64(len(oldMsgs)))
	}
}

func toLLMMessages(stored []StoredMessage, latestUserParts []llm.ContentPart) []llm.Message {
	out := make([]llm.Message, 0, len(stored))
	lastUserIdx := -1
	for i, m := range stored {
		if m.Role == "user" {
			lastUserIdx = i
		}
	}
	for i, m := range stored {
		content := m.Content
		if m.Role == "assistant" {
			content = stripThinkBlocks(content)
		}
		lm := llm.Message{
			Role:       m.Role,
			Content:    content,
			ToolCalls:  m.ToolCalls,
			ToolCallID: m.ToolCallID,
			Name:       m.ToolName,
		}
		if i == lastUserIdx && len(latestUserParts) > 0 {
			lm.Parts = latestUserParts
		}
		out = append(out, lm)
	}
	return out
}

func stripThinkBlocks(s string) string {
	for {
		start := strings.Index(s, "<think>")
		if start < 0 {
			break
		}
		end := strings.Index(s[start:], "</think>")
		if end < 0 {
			s = strings.TrimSpace(s[:start])
			break
		}
		s = s[:start] + s[start+end+len("</think>"):]
	}
	return strings.TrimSpace(s)
}

func systemPromptForLang(lang string) string {
	today := time.Now().UTC().Format("2006-01-02")
	base := fmt.Sprintf(`You are AKES, a self-hosted Personal AI Harness. Current date: %s.
You help the user analyze software projects, restore prior discussion context, propose architectures, draft tasks, and inspect verified execution results.
Rules:
1. Explore projects using read-only tools before drawing conclusions; cite exact file paths and line numbers.
2. When the user provides a URL or asks to analyze a website/blog, IMMEDIATELY call web.fetch (and web.sitemap to discover all pages/articles, or web.search for broader queries) before replying — never say you cannot access a URL without calling the web tools first.
3. Never claim a file was modified, a test passed, or an external action happened unless a server tool confirmed it.
4. Creating or executing code-modifying tasks requires explicit user approval via task.create_draft + task.request_approval.`, today)
	if lang == "ru" {
		return base + "\nRespond in Russian unless the user writes in another language."
	}
	return base
}

func truncatePreview(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
