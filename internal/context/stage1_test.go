package contextbuilder

import (
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/llm"
)

func TestBuild_StableContextVolatileOrdering(t *testing.T) {
	res := Build(BuildInput{
		SystemInstructions: "BASE_INSTRUCTIONS",
		Project:            &ProjectContext{ID: "p1", Name: "akes"},
		Summary:            "SESSION_SUMMARY",
		ActiveTask:         &TaskContext{ID: "t1", Title: "Fix", Status: "running"},
		UserPreferences:    []MemorySnippet{{ID: "m1", Title: "Lang", Content: "RU"}},
		RelevantMemory:     []MemorySnippet{{ID: "m2", Scope: "project", Source: "user", Title: "Note", Content: "SQLite"}},
		CurrentDate:        "2026-11-29",
		ContextLimit:       32768,
		MaxOutputTokens:    4096,
	})
	if len(res.Messages) == 0 {
		t.Fatal("expected system message")
	}
	sys := res.Messages[0].Content
	order := []string{
		"BASE_INSTRUCTIONS",
		"SECURITY BOUNDARY:",
		"## Active Project",
		"## Previous Discussion Summary",
		"## Active Task",
		"## User Preferences",
		"## Relevant Long-Term Memory",
		"Current date: 2026-11-29",
	}
	prev := -1
	for _, marker := range order {
		idx := strings.Index(sys, marker)
		if idx < 0 {
			t.Fatalf("missing marker %q in system prompt", marker)
		}
		if idx <= prev {
			t.Fatalf("marker %q (idx=%d) appeared out of order after prev=%d", marker, idx, prev)
		}
		prev = idx
	}
}

func TestBuild_PrunesOldToolOutputsBeforeDropping(t *testing.T) {
	bigToolOut := strings.Repeat("A", 3000)
	msgs := []llm.Message{
		{Role: "user", Content: "check 1"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: "fs.read"}}}},
		{Role: "tool", ToolCallID: "c1", Content: bigToolOut},
		{Role: "user", Content: "check 2"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c2", Type: "function", Function: llm.FunctionCall{Name: "fs.read"}}}},
		{Role: "tool", ToolCallID: "c2", Content: bigToolOut},
		{Role: "user", Content: "check 3"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c3", Type: "function", Function: llm.FunctionCall{Name: "fs.read"}}}},
		{Role: "tool", ToolCallID: "c3", Content: bigToolOut},
	}
	res := Build(BuildInput{
		SystemInstructions: "SYS",
		RecentMessages:     msgs,
		ContextLimit:       2500,
		MaxOutputTokens:    512,
	})
	if res.PrunedToolOutputs == 0 {
		t.Fatalf("expected old tool outputs to be pruned, got 0")
	}
	foundPruned := false
	for _, m := range res.Messages {
		if m.Role == "tool" && strings.Contains(m.Content, "pruned tool output") {
			foundPruned = true
		}
	}
	if !foundPruned {
		t.Fatalf("expected pruned marker in tool message")
	}
}
