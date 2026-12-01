package app

import (
	"fmt"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/conversation"
)

func TestDynamicToolRoutingUsesAvailableRelevantTools(t *testing.T) {
	available := make([]conversation.DecisionTool, 0, 32)
	for i := 0; i < 30; i++ {
		available = append(available, conversation.DecisionTool{
			Name:        fmt.Sprintf("mcp.server_%02d", i),
			Description: "Search and inspect general project resources",
		})
	}
	available = append(available, conversation.DecisionTool{
		Name:        "mcp.linear.create_issue",
		Description: "Create a Linear issue from the user's request",
	})

	candidates := dynamicToolRoutingCandidates("Create a Linear issue for this bug", available)
	if len(candidates) > 20 {
		t.Fatalf("dynamic candidates exceed provider option bound: %d", len(candidates))
	}
	foundLinear := false
	foundFallback := false
	for _, candidate := range candidates {
		if candidate.ID == "mcp.linear.create_issue" {
			foundLinear = true
		}
		if candidate.ID == "primary_model" {
			foundFallback = true
		}
	}
	if !foundLinear {
		t.Fatalf("relevant dynamically registered integration was not shortlisted: %+v", candidates)
	}
	if !foundFallback {
		t.Fatal("large tool inventory has no explicit full-registry fallback")
	}
	state := dynamicToolRoutingState("Current user request: create issue", conversation.DecisionContext{
		AvailableTools:    []conversation.DecisionTool{{Name: "mcp.linear.create_issue", Description: "Create issue"}},
		PermissionSummary: "[session] mcp.linear.create_issue",
	})
	if !containsAll(state, "mcp.linear.create_issue", "permission scope", "Go policy remains authoritative") {
		t.Fatalf("routing context omitted current tool or permission constraints: %q", state)
	}
}

func containsAll(value string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(value, part) {
			return false
		}
	}
	return true
}
