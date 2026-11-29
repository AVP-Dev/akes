package conversation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/tools"
)

// RunReadOnlySubagent executes a bounded, isolated read-only subagent turn.
// It inherits the parent's user/toolFilter restrictions, never expands permissions,
// and never allows recursive delegation.
func (s *Service) RunReadOnlySubagent(ctx context.Context, goal, projectID string) (string, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return "", errors.New("subagent goal is required")
	}
	if domain.UserIDFromContext(ctx) == "" && s.llmManager == nil {
		return "", errors.New("llm manager not configured")
	}

	subCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	res, err := s.llmManager.ResolveForRole(subCtx, llm.RoleTarget{
		Role:      "conversation",
		ProjectID: projectID,
	})
	if err != nil {
		return "", err
	}
	prov := res.Provider

	// Strictly read-only tools, intersected with parent toolFilter and excluding recursive delegation.
	defs := s.registry.DefinitionsForAccess(domain.AccessRead)
	if s.toolFilter != nil {
		defs = s.toolFilter(subCtx, defs)
	}
	filtered := make([]llm.ToolDefinition, 0, len(defs))
	allowedNames := make(map[string]bool, len(defs))
	for _, d := range defs {
		if d.Function.Name == "conversation.delegate_readonly" {
			continue
		}
		filtered = append(filtered, d)
		allowedNames[d.Function.Name] = true
	}

	msgs := []llm.Message{
		{
			Role:    "system",
			Content: "You are a read-only research subagent. Gather facts using the provided read-only tools and return a concise, factual summary with exact file paths/IDs. Never fabricate tool results.",
		},
		{Role: "user", Content: goal},
	}

	const maxSubIter = 4
	for i := 0; i < maxSubIter; i++ {
		resp, err := prov.Chat(subCtx, llm.ChatRequest{
			Messages:        msgs,
			Tools:           filtered,
			MaxOutputTokens: 1200,
		})
		if err != nil {
			return "", err
		}
		if len(resp.ToolCalls) == 0 {
			return strings.TrimSpace(resp.Content), nil
		}
		msgs = append(msgs, llm.Message{
			Role:      "assistant",
			Content:   resp.Content,
			ToolCalls: resp.ToolCalls,
		})
		for _, tc := range resp.ToolCalls {
			if !allowedNames[tc.Function.Name] {
				msgs = append(msgs, llm.Message{
					Role:       "tool",
					ToolCallID: tc.ID,
					Content:    fmt.Sprintf(`{"error": "tool %q is not permitted in read-only subagent"}`, tc.Function.Name),
				})
				continue
			}
			tRes := s.registry.Execute(subCtx, tc.Function.Name, tc.Function.Arguments)
			out := tRes.Output
			if tRes.Error != "" {
				out = fmt.Sprintf(`{"error": %q}`, tRes.Error)
			}
			msgs = append(msgs, llm.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    truncatePreview(out, 4000),
			})
		}
	}
	return "Subagent reached max iterations without final summary.", nil
}

// RegisterSubagentTool registers conversation.delegate_readonly in the Tool Registry.
func RegisterSubagentTool(reg *tools.Registry, svc *Service) error {
	return reg.Register(tools.Tool{
		Name:        "conversation.delegate_readonly",
		Description: "Delegate a focused read-only research/exploration subtask to an isolated subagent that inherits current restrictions and returns a concise summary.",
		AccessLevel: domain.AccessRead,
		Timeout:     50 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"goal":       map[string]any{"type": "string"},
				"project_id": map[string]any{"type": "string"},
			},
			"required": []string{"goal"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			goal, _ := args["goal"].(string)
			pid, _ := args["project_id"].(string)
			summary, err := svc.RunReadOnlySubagent(ctx, goal, pid)
			if err != nil {
				return nil, err
			}
			return map[string]any{"summary": summary}, nil
		},
	})
}
