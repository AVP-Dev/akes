package policy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/tools"
)

type ServiceResolver func() *Service

func RegisterTools(reg *tools.Registry, resolver ServiceResolver) error {
	if reg == nil {
		return errors.New("tool registry is required")
	}
	return reg.Register(tools.Tool{
		Name:        "policy.grant_path",
		Description: "Create a one-shot path grant after the user explicitly confirmed a specific path candidate. Use only when the user clearly asked to allow that exact path/operation once. The grant is scoped to the current user and expires quickly.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     5 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":      map[string]any{"type": "string", "description": "Exact target path to grant."},
				"impact":    map[string]any{"type": "string", "enum": []string{"inspect", "additive", "modify", "destructive"}},
				"operation": map[string]any{"type": "string", "description": "Optional operation name (mkdir, git, rm, etc.)."},
				"reason":    map[string]any{"type": "string", "description": "Why the user granted this path."},
				"minutes":   map[string]any{"type": "integer", "description": "Expiry in minutes (default 15, max 60)."},
			},
			"required":             []string{"path", "impact", "reason"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			svc := resolver()
			if svc == nil || svc.Store() == nil {
				return nil, errors.New("policy service unavailable")
			}
			if !tools.DirectUserIntentAllowed(ctx) {
				return nil, errors.New("path grants require an explicit user request in the current turn")
			}
			rawPath, _ := args["path"].(string)
			impact := Impact(strings.ToLower(strings.TrimSpace(fmt.Sprint(args["impact"]))))
			op, _ := args["operation"].(string)
			reason, _ := args["reason"].(string)
			minutes := 15
			if v, ok := args["minutes"].(float64); ok && v > 0 {
				minutes = int(v)
			}
			if minutes > 60 {
				minutes = 60
			}
			if impact != ImpactInspect && impact != ImpactAdditive && impact != ImpactModify && impact != ImpactDestructive {
				return nil, errors.New("invalid impact")
			}
			canonical, err := CanonicalizePath(rawPath, PathAny)
			if err != nil {
				return nil, err
			}
			// Never create grants for hard-denied paths.
			if rule, why := HardDenyReason(canonical); rule != "" {
				return nil, fmt.Errorf("cannot grant hard-denied path: %s (%s)", why, rule)
			}
			// The LLM cannot grant authority: the user must have named this exact path in the
			// current turn. This blocks prompt-injection from minting grants for unnamed paths.
			if !PathNamedInText(tools.TurnRequest(ctx), canonical) && !PathNamedInText(tools.TurnRequest(ctx), rawPath) {
				return nil, fmt.Errorf("path grant requires the user to name the exact path %q in the current request; ask the user to confirm it explicitly", rawPath)
			}
			grant, err := svc.Store().CreateGrant(ctx, Grant{
				ConversationID: domain.ConversationID(ctx),
				TaskID:         domain.TaskID(ctx),
				ExecutionScope: domain.ExecutionScopeID(ctx),
				Mode:           svc.Evaluator().Mode(),
				Impact:         impact,
				Operation:      strings.TrimSpace(op),
				Path:           rawPath,
				CanonicalPath:  canonical,
				Reason:         strings.TrimSpace(reason),
				MaxUses:        1,
				ExpiresAt:      NowUTC().Add(time.Duration(minutes) * time.Minute),
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"status":         "granted",
				"grant_id":       grant.ID,
				"path":           grant.Path,
				"canonical_path": grant.CanonicalPath,
				"impact":         grant.Impact,
				"operation":      grant.Operation,
				"expires_at":     grant.ExpiresAt.Format(time.RFC3339),
				"max_uses":       grant.MaxUses,
				"message":        fmt.Sprintf("One-shot %s grant created for %s. Retry the original operation once.", strings.ToUpper(string(grant.Impact)), grant.CanonicalPath),
			}, nil
		},
	})
}
