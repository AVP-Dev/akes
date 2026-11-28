package domain

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"
)

type ctxKey string

const correlationIDKey ctxKey = "correlation_id"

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
