package contextbuilder

import (
	"strings"
	"testing"
	"unicode/utf8"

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
	if len(res.Messages) < 2 {
		t.Fatal("expected stable + volatile system messages")
	}
	if res.Messages[0].Role != "system" || res.Messages[1].Role != "system" {
		t.Fatalf("expected two leading system messages, got %+v", res.Messages[:2])
	}
	stable := res.Messages[0].Content
	volatile := res.Messages[1].Content
	order := []string{
		"BASE_INSTRUCTIONS",
		"SECURITY BOUNDARY:",
		"## Active Project",
	}
	prev := -1
	for _, marker := range order {
		idx := strings.Index(stable, marker)
		if idx < 0 {
			t.Fatalf("missing marker %q in stable system prompt", marker)
		}
		if idx <= prev {
			t.Fatalf("marker %q (idx=%d) appeared out of order after prev=%d", marker, idx, prev)
		}
		prev = idx
	}
	for _, marker := range []string{
		"## Previous Discussion Summary",
		"## Active Task",
		"## User Preferences",
		"## Relevant Long-Term Memory",
		"Current date: 2026-11-29",
	} {
		if !strings.Contains(volatile, marker) {
			t.Fatalf("missing marker %q in volatile system prompt", marker)
		}
	}
	for _, marker := range []string{
		"## Previous Discussion Summary",
		"## Active Task",
		"## User Preferences",
		"## Relevant Long-Term Memory",
		"Current date:",
	} {
		if strings.Contains(stable, marker) {
			t.Fatalf("volatile marker %q leaked into stable system prompt", marker)
		}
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

func TestBuild_PruneStaleToolOutputsWithoutBudgetPressure(t *testing.T) {
	head := "STDOUT-START diagnostics ok\n"
	middle := ""
	for i := 0; i < 200; i++ {
		middle += "metric line with filler payload for pruning coverage\n"
	}
	tail := "FINAL-STATUS: all checks passed, error_count=0\n"
	bigToolOut := head + middle + tail
	oldGroup := []llm.Message{
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "old", Type: "function", Function: llm.FunctionCall{Name: "host.diagnostics"}}}},
		{Role: "tool", ToolCallID: "old", Content: bigToolOut},
	}
	mkGroup := func(id, body string) []llm.Message {
		return []llm.Message{
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: id, Type: "function", Function: llm.FunctionCall{Name: "host.diagnostics"}}}},
			{Role: "tool", ToolCallID: id, Content: body},
		}
	}
	msgs := []llm.Message{{Role: "user", Content: "check history"}}
	msgs = append(msgs, oldGroup...)
	msgs = append(msgs, mkGroup("n1", "fresh result one")...)
	msgs = append(msgs, mkGroup("n2", "fresh result two")...)
	msgs = append(msgs, []llm.Message{{Role: "user", Content: "current question"}}...)
	res := Build(BuildInput{
		SystemInstructions: "SYS",
		RecentMessages:     msgs,
		ContextLimit:       32768,
		MaxOutputTokens:    4096,
	})
	if res.PrunedToolOutputs == 0 {
		t.Fatal("expected stale tool output to be pruned even with free budget")
	}
	for _, m := range res.Messages {
		if m.Role != "tool" || m.ToolCallID != "old" {
			continue
		}
		if !strings.Contains(m.Content, "pruned tool output") {
			t.Fatalf("expected pruned marker, got %q", m.Content)
		}
		if !strings.Contains(m.Content, "STDOUT-START") || !strings.Contains(m.Content, "FINAL-STATUS") {
			t.Fatalf("expected head+tail to survive pruning, got %q", m.Content)
		}
		if got := utf8.RuneCountInString(m.Content); got > 900 {
			t.Fatalf("expected stale output bounded, got %d runes", got)
		}
		return
	}
	t.Fatal("stale tool message missing from result")
}

func TestBuild_StablePrefixByteIdenticalAcrossVolatileChanges(t *testing.T) {
	base := BuildInput{
		SystemInstructions: "BASE",
		Project:            &ProjectContext{ID: "p1", Name: "akes"},
		Summary:            "old summary",
		CurrentDate:        "2026-12-12 12:00",
		RecentMessages:     []llm.Message{{Role: "user", Content: "hi"}},
		ContextLimit:       32768,
		MaxOutputTokens:    4096,
	}
	changed := base
	changed.Summary = "new summary with different words"
	changed.CurrentDate = "2026-12-12 12:01"
	changed.RelevantHistory = "fresh history block"
	first := Build(base)
	second := Build(changed)
	if len(first.Messages) == 0 || len(second.Messages) == 0 {
		t.Fatal("expected messages in both builds")
	}
	if first.Messages[0].Role != "system" || second.Messages[0].Role != "system" {
		t.Fatal("expected stable system message first")
	}
	if first.Messages[0].Content != second.Messages[0].Content {
		t.Fatal("stable system core changed despite only volatile inputs differing")
	}
	if len(second.Messages) < 2 || second.Messages[1].Role != "system" {
		t.Fatal("expected volatile system message second")
	}
}
