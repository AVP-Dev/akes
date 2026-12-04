package tasks

import (
	"context"
	"errors"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/tools"
)

// ReviewReader allows task.status/result inspection tools to surface immutable Critic reviews
// without introducing a package import cycle.
type ReviewReader func(ctx context.Context, taskID string) (any, error)

// RegisterTools exposes task.* tools to the Agent Loop (approval granting itself remains UI/human-only!).
func RegisterTools(reg *tools.Registry, svc *Service, reviewReader ...ReviewReader) error {
	var readReviews ReviewReader
	if len(reviewReader) > 0 {
		readReviews = reviewReader[0]
	}
	toStrings := func(v any) []string {
		arr, ok := v.([]any)
		if !ok {
			return nil
		}
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}

	list := []tools.Tool{
		{
			Name: "task.acceptance_gate", Description: "Inspect per-criterion acceptance status and current evidence. A task is not complete until every mandatory criterion has current, criterion-specific artifact evidence.",
			AccessLevel: domain.AccessRead, Timeout: 5 * time.Second,
			Parameters: map[string]any{"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"}, "additionalProperties": false},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return svc.AcceptanceReadiness(ctx, args["task_id"].(string))
			},
		},
		{
			Name: "task.verification_gate", Description: "Inspect the latest execution's saved deterministic check evidence. Missing or failed checks cannot be treated as verified.",
			AccessLevel: domain.AccessRead, Timeout: 5 * time.Second,
			Parameters: map[string]any{"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"}, "additionalProperties": false},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return svc.VerificationGate(ctx, args["task_id"].(string))
			},
		},
		{
			Name:        "task.create_draft",
			Description: "Create a tracked implementation task when the user directly requests a code change or asks to track work. Do not use for ordinary discussion, questions, brainstorming, or an in-chat plan. This creates a draft only; it does not approve or execute it.",
			AccessLevel: domain.AccessPrepare,
			Timeout:     10 * time.Second,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id":          map[string]any{"type": "string"},
					"conversation_id":     map[string]any{"type": "string"},
					"title":               map[string]any{"type": "string"},
					"description":         map[string]any{"type": "string"},
					"requirements":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"constraints":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"forbidden_actions":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"acceptance_criteria": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"allowed_scope":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"linked_decisions":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"base_commit_sha":     map[string]any{"type": "string"},
					"assigned_agent":      map[string]any{"type": "string"},
				},
				"required":             []string{"title", "description"},
				"additionalProperties": false,
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				pid, _ := args["project_id"].(string)
				cid, _ := args["conversation_id"].(string)
				if currentConversation := domain.ConversationID(ctx); currentConversation != "" {
					if cid != "" && cid != currentConversation {
						return nil, errors.New("task conversation_id must match the authenticated current conversation")
					}
					cid = currentConversation
				}
				sha, _ := args["base_commit_sha"].(string)
				ag, _ := args["assigned_agent"].(string)
				return svc.CreateDraft(ctx, DraftInput{
					ProjectID:          pid,
					ConversationID:     cid,
					Title:              args["title"].(string),
					Description:        args["description"].(string),
					Requirements:       toStrings(args["requirements"]),
					Constraints:        toStrings(args["constraints"]),
					ForbiddenActions:   toStrings(args["forbidden_actions"]),
					AcceptanceCriteria: toStrings(args["acceptance_criteria"]),
					AllowedScope:       toStrings(args["allowed_scope"]),
					LinkedDecisions:    toStrings(args["linked_decisions"]),
					BaseCommitSHA:      sha,
					AssignedAgent:      ag,
				})
			},
		},
		{
			Name:        "task.update_draft",
			Description: "Update a tracked task draft when the user asks to revise that task. Do not use to continue ordinary discussion. A specification change resets prior approval.",
			AccessLevel: domain.AccessPrepare,
			Timeout:     10 * time.Second,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id":             map[string]any{"type": "string"},
					"title":               map[string]any{"type": "string"},
					"description":         map[string]any{"type": "string"},
					"requirements":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"constraints":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"forbidden_actions":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"acceptance_criteria": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"allowed_scope":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"linked_decisions":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"assigned_agent":      map[string]any{"type": "string"},
				},
				"required":             []string{"task_id"},
				"additionalProperties": false,
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				title, _ := args["title"].(string)
				desc, _ := args["description"].(string)
				ag, _ := args["assigned_agent"].(string)
				return svc.UpdateDraft(ctx, args["task_id"].(string), DraftInput{
					Title:              title,
					Description:        desc,
					Requirements:       toStrings(args["requirements"]),
					Constraints:        toStrings(args["constraints"]),
					ForbiddenActions:   toStrings(args["forbidden_actions"]),
					AcceptanceCriteria: toStrings(args["acceptance_criteria"]),
					AllowedScope:       toStrings(args["allowed_scope"]),
					LinkedDecisions:    toStrings(args["linked_decisions"]),
					AssignedAgent:      ag,
				})
			},
		},
		{
			Name:        "task.request_approval",
			Description: "Submit a tracked task. A direct current user implementation request may authorize one exact task only when it is owned by that user, bound to this conversation/project/base commit/spec hash, has explicit allowed_scope and acceptance criteria, and remains sandboxed. The server records the user-intent source, grants EXECUTE for that exact spec, and queues it; it never enables unisolated execution or publication. If any condition is missing, submit for ordinary user review. Never call for discussion, questions, or an in-chat plan.",
			AccessLevel: domain.AccessPrepare,
			Timeout:     5 * time.Second,
			Parameters: map[string]any{
				"type":                 "object",
				"properties":           map[string]any{"task_id": map[string]any{"type": "string"}},
				"required":             []string{"task_id"},
				"additionalProperties": false,
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				taskID := args["task_id"].(string)
				task, err := svc.Get(ctx, taskID)
				if err != nil {
					return nil, err
				}
				binding, bindErr := tools.BindDirectIntent(ctx, "task.execute", append([]string{task.ID, task.SpecHash, task.ProjectID, task.BaseCommitSHA}, task.AllowedScope...))
				if bindErr == nil && canAutoApproveDirectTask(domain.UserIDFromContext(ctx), domain.ConversationID(ctx), domain.ExecutionScopeID(ctx), task, tools.TurnRequest(ctx)) {
					queued, err := svc.ApproveAndEnqueue(ctx, task.ID, domain.UserIDFromContext(ctx), directTaskGrantNote(binding), false)
					if err != nil {
						return nil, err
					}
					return map[string]any{"status": "queued", "authorization_source": "direct_user_request", "task": queued, "approved_spec_hash": task.SpecHash, "sandbox_required": true, "publication_authorized": false}, nil
				}
				return svc.RequestApproval(ctx, taskID)
			},
		},
		{
			Name:        "task.status",
			Description: "Inspect task status, executions, and recent lifecycle events.",
			AccessLevel: domain.AccessRead,
			Timeout:     5 * time.Second,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": map[string]any{"type": "string"}},
				"required":   []string{"task_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				t, err := svc.Get(ctx, args["task_id"].(string))
				if err != nil {
					return nil, err
				}
				execs, _ := svc.ListExecutions(ctx, t.ID)
				evts, _ := svc.ListEvents(ctx, t.ID)
				var revs any
				if readReviews != nil {
					revs, _ = readReviews(ctx, t.ID)
				}
				acceptance, _ := svc.AcceptanceReadiness(ctx, t.ID)
				verification, _ := svc.VerificationGate(ctx, t.ID)
				return map[string]any{
					"task":              t,
					"executions":        execs,
					"events":            evts,
					"reviews":           revs,
					"acceptance_gate":   acceptance,
					"verification_gate": verification,
				}, nil
			},
		},
		{
			Name:        "task.list",
			Description: "List tasks optionally filtered by project_id or status.",
			AccessLevel: domain.AccessRead,
			Timeout:     5 * time.Second,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"status":     map[string]any{"type": "string"},
				},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				pid, _ := args["project_id"].(string)
				st, _ := args["status"].(string)
				return svc.List(ctx, pid, domain.TaskStatus(st), 30)
			},
		},
		{
			Name:        "task.result",
			Description: "Inspect verified execution results, changed files, checks, and Critic reviews for a task.",
			AccessLevel: domain.AccessRead,
			Timeout:     5 * time.Second,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": map[string]any{"type": "string"}},
				"required":   []string{"task_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				t, err := svc.Get(ctx, args["task_id"].(string))
				if err != nil {
					return nil, err
				}
				execs, _ := svc.ListExecutions(ctx, t.ID)
				var revs any
				if readReviews != nil {
					revs, _ = readReviews(ctx, t.ID)
				}
				return map[string]any{"task": t, "executions": execs, "reviews": revs}, nil
			},
		},
		{
			Name:        "task.switch_executor",
			Description: "Switch assigned executor on an interrupted, blocked, failed, or draft task while preserving spec, worktree, diff, findings, and correction budget. Requires explicit user approval before resuming.",
			AccessLevel: domain.AccessPrepare,
			Timeout:     5 * time.Second,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id":        map[string]any{"type": "string"},
					"assigned_agent": map[string]any{"type": "string"},
				},
				"required": []string{"task_id", "assigned_agent"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return svc.SwitchExecutor(ctx, args["task_id"].(string), args["assigned_agent"].(string))
			},
		},
		{
			Name:        "task.cancel",
			Description: "Cancel a draft, pending, or queued task.",
			AccessLevel: domain.AccessPrepare,
			Timeout:     5 * time.Second,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": map[string]any{"type": "string"}},
				"required":   []string{"task_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return svc.Transition(ctx, args["task_id"].(string), domain.TaskCancelled, "cancelled via tool")
			},
		},
	}

	for _, t := range list {
		if err := reg.Register(t); err != nil {
			return err
		}
	}
	return nil
}
