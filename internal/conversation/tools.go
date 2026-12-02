package conversation

import (
	"context"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/tools"
)

// RegisterTools registers conversation.search, conversation.list, conversation.read, conversation.clarify, and conversation.todo_update in the Tool Registry.
func RegisterTools(reg *tools.Registry, svc *Service) error {
	if err := reg.Register(tools.Tool{
		Name:        "conversation.tool_result",
		Description: "Retrieve the exact original output of a previously executed tool from this user's saved conversation history. Use this when asked to show an original fetched page or tool result; never recreate it from a summary.",
		AccessLevel: domain.AccessRead,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"query":           map[string]any{"type": "string", "description": "URL, title, or distinctive text identifying the saved tool result"},
			"conversation_id": map[string]any{"type": "string", "description": "Optional conversation to restrict the search"},
		}, "required": []string{"query"}, "additionalProperties": false},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			query, _ := args["query"].(string)
			convID, _ := args["conversation_id"].(string)
			messages, err := svc.SearchMessagesFTS(ctx, query, "", 30)
			if err != nil {
				return nil, err
			}
			for _, m := range messages {
				if m.Role == "tool" && (convID == "" || m.Conversation == convID) {
					return map[string]any{"message_id": m.ID, "tool": m.ToolName, "original_output": m.Content, "created_at": m.CreatedAt}, nil
				}
			}
			return map[string]any{"found": false, "message": "No matching saved tool output was found. Fetch the source again if it is a web document."}, nil
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "conversation.search",
		Description: "Search past conversation transcripts, titles, and uploaded attachment filenames scoped to the current user.",
		AccessLevel: domain.AccessRead,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query":      map[string]any{"type": "string", "description": "Search query in Russian or English"},
				"project_id": map[string]any{"type": "string", "description": "Optional project ID filter"},
				"limit":      map[string]any{"type": "integer", "description": "Maximum results (1-20, default 10)"},
			},
			"required": []string{"query"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			q, _ := args["query"].(string)
			q = strings.TrimSpace(q)
			if q == "" {
				return map[string]any{"results": []any{}, "conversations": []any{}, "count": 0}, nil
			}
			projectID, _ := args["project_id"].(string)
			limit := 10
			if l, ok := args["limit"].(float64); ok && l > 0 {
				limit = int(l)
			}
			if limit > 20 {
				limit = 20
			}
			msgs, err := svc.SearchMessagesFTS(ctx, q, strings.TrimSpace(projectID), limit)
			if err != nil {
				return nil, err
			}
			type searchHit struct {
				MessageID      string `json:"message_id"`
				ConversationID string `json:"conversation_id"`
				Role           string `json:"role"`
				Snippet        string `json:"snippet"`
				CreatedAt      string `json:"created_at"`
			}
			hits := make([]searchHit, 0, len(msgs))
			for _, m := range msgs {
				hits = append(hits, searchHit{
					MessageID:      m.ID,
					ConversationID: m.Conversation,
					Role:           m.Role,
					Snippet:        truncatePreview(m.Content, 500),
					CreatedAt:      m.CreatedAt,
				})
			}
			type convMatch struct {
				ConversationID string   `json:"conversation_id"`
				Title          string   `json:"title"`
				Attachments    []string `json:"attachments,omitempty"`
				UpdatedAt      string   `json:"updated_at"`
			}
			metaConvs := svc.SearchConversationsByMeta(ctx, q, strings.TrimSpace(projectID), limit)
			matchedConvs := make([]convMatch, 0, len(metaConvs))
			for _, c := range metaConvs {
				matchedConvs = append(matchedConvs, convMatch{
					ConversationID: c.ID,
					Title:          c.Title,
					Attachments:    svc.ListConversationAttachments(ctx, c.ID),
					UpdatedAt:      c.UpdatedAt,
				})
			}
			return map[string]any{
				"results":       hits,
				"conversations": matchedConvs,
				"count":         len(hits) + len(matchedConvs),
			}, nil
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "conversation.list",
		Description: "List recent conversations for the current user including titles and uploaded attachment filenames. Use this to find past discussions (e.g. a resume, bio, or file discussion) before calling conversation.read.",
		AccessLevel: domain.AccessRead,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"project_id": map[string]any{"type": "string", "description": "Optional project ID filter"},
				"limit":      map[string]any{"type": "integer", "description": "Maximum conversations (1-40, default 20)"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			projectID, _ := args["project_id"].(string)
			limit := 20
			if l, ok := args["limit"].(float64); ok && l > 0 {
				limit = int(l)
			}
			if limit > 40 {
				limit = 40
			}
			convs, err := svc.ListConversations(ctx, strings.TrimSpace(projectID), limit)
			if err != nil {
				return nil, err
			}
			type convItem struct {
				ConversationID string   `json:"conversation_id"`
				Title          string   `json:"title"`
				Attachments    []string `json:"attachments,omitempty"`
				UpdatedAt      string   `json:"updated_at"`
			}
			items := make([]convItem, 0, len(convs))
			for _, c := range convs {
				items = append(items, convItem{
					ConversationID: c.ID,
					Title:          c.Title,
					Attachments:    svc.ListConversationAttachments(ctx, c.ID),
					UpdatedAt:      c.UpdatedAt,
				})
			}
			return map[string]any{"conversations": items, "count": len(items)}, nil
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "conversation.read",
		Description: "Read messages and attachment filenames from a specific past conversation owned by the current user.",
		AccessLevel: domain.AccessRead,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"conversation_id": map[string]any{"type": "string", "description": "Target conversation ID from conversation.list or conversation.search"},
				"limit":           map[string]any{"type": "integer", "description": "Maximum messages to return (1-50, default 20)"},
			},
			"required": []string{"conversation_id"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			convID, _ := args["conversation_id"].(string)
			convID = strings.TrimSpace(convID)
			conv, err := svc.GetConversation(ctx, convID)
			if err != nil {
				return nil, err
			}
			limit := 20
			if l, ok := args["limit"].(float64); ok && l > 0 {
				limit = int(l)
			}
			if limit > 50 {
				limit = 50
			}
			msgs, err := svc.ListMessages(ctx, conv.ID, limit)
			if err != nil {
				return nil, err
			}
			type msgView struct {
				Role      string `json:"role"`
				Content   string `json:"content"`
				CreatedAt string `json:"created_at"`
			}
			outMsgs := make([]msgView, 0, len(msgs))
			for _, m := range msgs {
				if m.Role != "user" && m.Role != "assistant" {
					continue
				}
				content := stripThinkBlocks(m.Content)
				if strings.TrimSpace(content) == "" {
					continue
				}
				outMsgs = append(outMsgs, msgView{
					Role:      m.Role,
					Content:   truncatePreview(content, 4000),
					CreatedAt: m.CreatedAt,
				})
			}
			return map[string]any{
				"conversation_id": conv.ID,
				"title":           conv.Title,
				"attachments":     svc.ListConversationAttachments(ctx, conv.ID),
				"messages":        outMsgs,
				"count":           len(outMsgs),
			}, nil
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "conversation.clarify",
		Description: "Ask for clarification only when a missing detail prevents a useful answer or safe action. Do not use for minor ambiguity, answerable questions, or to replace a reasonable assumption.",
		AccessLevel: domain.AccessRead,
		Timeout:     5 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"question": map[string]any{"type": "string"},
				"options":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
			"required": []string{"question"},
		},
		Handler: func(_ context.Context, args map[string]any) (any, error) {
			q, _ := args["question"].(string)
			var opts []string
			if rawOpts, ok := args["options"].([]any); ok {
				for _, o := range rawOpts {
					if s, ok := o.(string); ok && strings.TrimSpace(s) != "" {
						opts = append(opts, strings.TrimSpace(s))
					}
				}
			}
			return map[string]any{
				"status":   "awaiting_user_clarification",
				"question": strings.TrimSpace(q),
				"options":  opts,
			}, nil
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "conversation.todo_update",
		Description: "Update a tracked checklist only when the user asks for a checklist or wants a multi-step plan tracked in the conversation. Do not use for ordinary discussion, a simple answer, or a plan requested only as chat text.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     5 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"conversation_id": map[string]any{"type": "string"},
				"items": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"title":  map[string]any{"type": "string"},
							"status": map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "done", "skipped"}},
						},
						"required":             []string{"title", "status"},
						"additionalProperties": false,
					},
				},
			},
			"required": []string{"conversation_id", "items"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			convID, _ := args["conversation_id"].(string)
			convID = strings.TrimSpace(convID)
			rawItems, _ := args["items"].([]any)
			items := make([]TodoItem, 0, len(rawItems))
			for _, r := range rawItems {
				m, ok := r.(map[string]any)
				if !ok {
					continue
				}
				title, _ := m["title"].(string)
				status, _ := m["status"].(string)
				if strings.TrimSpace(title) == "" {
					continue
				}
				switch status {
				case "pending", "in_progress", "done", "skipped":
				default:
					status = "pending"
				}
				items = append(items, TodoItem{Title: strings.TrimSpace(title), Status: status})
			}
			if err := svc.SaveTodos(ctx, convID, items); err != nil {
				return nil, err
			}
			return map[string]any{"conversation_id": convID, "count": len(items), "items": items}, nil
		},
	}); err != nil {
		return err
	}

	return reg.Register(tools.Tool{
		Name:        "conversation.bind_project",
		Description: "Bind the current conversation to a registered project only when the user asks to associate this conversation with that project. Merely discussing or inspecting a project does not request binding.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     5 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"conversation_id": map[string]any{"type": "string"},
				"project_id":      map[string]any{"type": "string"},
			},
			"required": []string{"conversation_id", "project_id"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			convID, _ := args["conversation_id"].(string)
			projID, _ := args["project_id"].(string)
			convID = strings.TrimSpace(convID)
			projID = strings.TrimSpace(projID)
			if err := svc.UpdateConversationProject(ctx, convID, projID); err != nil {
				return nil, err
			}
			return map[string]any{"conversation_id": convID, "project_id": projID, "bound": true}, nil
		},
	})
}
