package domain

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"
)

type ctxKey string

const (
	correlationIDKey ctxKey = "correlation_id"
	userContextKey   ctxKey = "auth_user"
	convContextKey   ctxKey = "conversation_id"
	taskContextKey   ctxKey = "task_id"
	execScopeKey     ctxKey = "execution_scope_id"
	uiFocusKey       ctxKey = "ui_focus"
)

// UserRole defines the two human account roles in AKES.
type UserRole string

const (
	RoleAdmin UserRole = "admin"
	RoleUser  UserRole = "user"
)

// UserStatus defines the account lifecycle state.
type UserStatus string

const (
	UserStatusActive  UserStatus = "active"
	UserStatusBlocked UserStatus = "blocked"
)

// User represents an authenticated human account (never includes password hash in API/UI responses).
type User struct {
	ID                 string     `json:"id"`
	Username           string     `json:"username"`
	Role               UserRole   `json:"role"`
	Status             UserStatus `json:"status"`
	MustChangePassword bool       `json:"must_change_password"`
	Language           string     `json:"language"`
	Theme              string     `json:"theme"`
	MaxConcurrentTasks int        `json:"max_concurrent_tasks"`
	MaxStorageBytes    int64      `json:"max_storage_bytes"`
	LastLoginAt        string     `json:"last_login_at,omitempty"`
	CreatedAt          string     `json:"created_at"`
	UpdatedAt          string     `json:"updated_at"`
}

// WithUser attaches an authenticated User to a context.
func WithUser(ctx context.Context, u *User) context.Context {
	if u == nil {
		return ctx
	}
	return context.WithValue(ctx, userContextKey, u)
}

// UserFromContext extracts the authenticated User from context or returns nil.
func UserFromContext(ctx context.Context) *User {
	if ctx == nil {
		return nil
	}
	if u, ok := ctx.Value(userContextKey).(*User); ok {
		return u
	}
	return nil
}

// UserIDFromContext extracts the authenticated user's ID from context or returns empty string.
func UserIDFromContext(ctx context.Context) string {
	if u := UserFromContext(ctx); u != nil {
		return u.ID
	}
	return ""
}

// NewID generates a random 16-byte hex identifier.
func NewID(prefix string) string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return prefix + "_" + hex.EncodeToString([]byte(time.Now().Format("150405.000000")))
	}
	if prefix == "" {
		return hex.EncodeToString(b[:])
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}

// WithCorrelationID attaches a correlation ID to a context.
func WithCorrelationID(ctx context.Context, id string) context.Context {
	if id == "" {
		id = NewID("cor")
	}
	return context.WithValue(ctx, correlationIDKey, id)
}

// WithConversationID attaches a conversation ID to a context.
func WithConversationID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, convContextKey, id)
}

// ConversationID extracts the conversation ID from context or returns empty string.
func ConversationID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(convContextKey).(string); ok {
		return v
	}
	return ""
}

// WithTaskID binds a request to an actual task state-machine identity.
func WithTaskID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, taskContextKey, id)
}

func TaskID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(taskContextKey).(string)
	return id
}

// WithExecutionScopeID binds ordinary conversational work to one bounded agent-loop scope.
func WithExecutionScopeID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, execScopeKey, id)
}

func ExecutionScopeID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(execScopeKey).(string)
	return id
}

// WithUIFocus attaches the user-visible UI focus (open article, digest list)
// to a context so the agent loop can resolve references like "this article".
// The value is display metadata (titles, URLs, short text) — never secrets.
func WithUIFocus(ctx context.Context, focus string) context.Context {
	if focus == "" {
		return ctx
	}
	return context.WithValue(ctx, uiFocusKey, focus)
}

// UIFocus extracts the UI focus payload from context or returns empty string.
func UIFocus(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(uiFocusKey).(string)
	return s
}

// CorrelationID extracts the correlation ID from context or returns empty string.
func CorrelationID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(correlationIDKey).(string); ok {
		return v
	}
	return ""
}

// AccessLevel defines the security tier of a tool or operation.
type AccessLevel string

const (
	AccessRead        AccessLevel = "READ"
	AccessPrepare     AccessLevel = "PREPARE"
	AccessExecute     AccessLevel = "EXECUTE"
	AccessPublish     AccessLevel = "PUBLISH"
	AccessDestructive AccessLevel = "DESTRUCTIVE"
)

// TaskStatus defines the finite-state-machine states for tasks.
type TaskStatus string

const (
	TaskDraft            TaskStatus = "draft"
	TaskAwaitingApproval TaskStatus = "awaiting_approval"
	TaskApproved         TaskStatus = "approved"
	TaskQueued           TaskStatus = "queued"
	TaskRunning          TaskStatus = "running"
	TaskVerifying        TaskStatus = "verifying"
	TaskCompleted        TaskStatus = "completed"
	TaskBlocked          TaskStatus = "blocked"
	TaskFailed           TaskStatus = "failed"
	TaskCancelled        TaskStatus = "cancelled"
	TaskInterrupted      TaskStatus = "interrupted"
)

// MemoryScope classifies long-term memory records.
type MemoryScope string

const (
	MemoryScopeUser       MemoryScope = "user"
	MemoryScopeProject    MemoryScope = "project"
	MemoryScopeEpisodic   MemoryScope = "episodic"
	MemoryScopeDecision   MemoryScope = "decision"
	MemoryScopeIdea       MemoryScope = "idea"
	MemoryScopeExperience MemoryScope = "experience"
)

// MemoryStatus represents the lifecycle state of a memory record.
type MemoryStatus string

const (
	MemoryStatusCandidate  MemoryStatus = "candidate"
	MemoryStatusActive     MemoryStatus = "active"
	MemoryStatusSuperseded MemoryStatus = "superseded"
	MemoryStatusArchived   MemoryStatus = "archived"
)

// Language represents supported UI/system languages.
type Language string

const (
	LangRU Language = "ru"
	LangEN Language = "en"
)
