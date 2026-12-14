package execution

import (
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/llm"
)

func TestAlignNativeTailStartPullsBackToOwningAssistant(t *testing.T) {
	msgs := []llm.Message{
		{Role: "system"},
		{Role: "user"},
		{Role: "assistant", Content: "old"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "c1"}, {ID: "c2"}}},
		{Role: "tool", ToolCallID: "c1"},
		{Role: "tool", ToolCallID: "c2"},
	}
	if got := alignNativeTailStart(msgs, 4); got != 3 {
		t.Fatalf("expected cut pulled back to owning assistant index 3, got %d", got)
	}
	if got := alignNativeTailStart(msgs, 3); got != 3 {
		t.Fatalf("a non-tool cut must be unchanged, got %d", got)
	}
}

func TestCompactNativeMessagesKeepsToolCallGroups(t *testing.T) {
	msgs := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "immutable task spec"},
	}
	for i := 0; i < 12; i++ {
		msgs = append(msgs,
			llm.Message{Role: "assistant", Content: strings.Repeat("a", 200)},
			llm.Message{Role: "user", Content: strings.Repeat("b", 200)},
		)
	}
	calls := []llm.ToolCall{
		{ID: "call_1", Type: "function", Function: llm.FunctionCall{Name: "fs.read", Arguments: `{}`}},
		{ID: "call_2", Type: "function", Function: llm.FunctionCall{Name: "fs.search", Arguments: `{}`}},
	}
	msgs = append(msgs,
		llm.Message{Role: "assistant", ToolCalls: calls},
		llm.Message{Role: "tool", ToolCallID: "call_1", Name: "fs.read", Content: "one"},
		llm.Message{Role: "tool", ToolCallID: "call_2", Name: "fs.search", Content: "two"},
	)

	out := compactNativeMessages(msgs, 40)

	available := map[string]bool{}
	for _, m := range out {
		if m.Role == "assistant" {
			for _, tc := range m.ToolCalls {
				available[tc.ID] = true
			}
		}
		if m.Role == "tool" && !available[m.ToolCallID] {
			t.Fatalf("orphaned tool result %q without preceding assistant tool_calls", m.ToolCallID)
		}
	}

	var assistant, t1, t2 bool
	for _, m := range out {
		if m.Role == "assistant" && len(m.ToolCalls) == 2 {
			assistant = true
		}
		if m.Role == "tool" && m.ToolCallID == "call_1" {
			t1 = true
		}
		if m.Role == "tool" && m.ToolCallID == "call_2" {
			t2 = true
		}
	}
	if !assistant || !t1 || !t2 {
		t.Fatalf("final tool batch not retained intact: assistant=%v t1=%v t2=%v", assistant, t1, t2)
	}
}
