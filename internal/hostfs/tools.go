package hostfs

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/policy"
	"github.com/AVP-Dev/akes/internal/tools"
)

// PolicyResolver returns the active policy service (may be nil when not configured).
type PolicyResolver func() *policy.Service

// ApprovalSink queues a policy-denied filesystem mutation as a pending approval so the
// standard confirmation card is shown. Implemented by terminal.ActionStore.
type ApprovalSink interface {
	QueueFSMutation(ctx context.Context, command string, args []string, reason string) (string, error)
}

// RegisterTools mounts typed host filesystem tools (fs.*) that enforce the managed-autonomy
// policy: allowed operations inside trusted roots run silently; explicitly user-named paths
// outside trusted roots are authorized with a one-shot grant; agent-proposed changes on
// unnamed paths surface an approval request.
func RegisterTools(reg *tools.Registry, policyFn PolicyResolver, sink ApprovalSink) error {
	if reg == nil {
		return errors.New("tool registry is required")
	}
	svc := NewService()

	getPolicy := func() *policy.Service {
		if policyFn == nil {
			return nil
		}
		return policyFn()
	}

	ops := []tools.Tool{
		{
			Name:        "fs.mkdir",
			Description: "Create a directory at an absolute or ~ path. Inside trusted roots runs silently in autonomous mode; an explicitly user-named path elsewhere is authorized with a one-shot grant; otherwise an approval is requested. Use parents=true to create missing parents.",
			AccessLevel: domain.AccessPrepare,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string", "description": "Directory path to create."},
					"parents": map[string]any{"type": "boolean", "description": "Create missing parent directories (default false)."},
				},
				"required":             []string{"path"},
				"additionalProperties": false,
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				path := strArg(args, "path")
				parents := boolArg(args, "parents")
				return runMutation(ctx, getPolicy(), sink, mutationSpec{
					impact: policy.ImpactAdditive, operation: "fs.mkdir", pathKind: policy.PathMayCreate,
					targets: []string{path}, command: "mkdir",
					commandArgs: func(canon []string) []string {
						if parents {
							return []string{"-p", canon[0]}
						}
						return []string{canon[0]}
					},
				}, func(canon []string) (any, error) {
					if err := svc.Mkdir(canon[0], parents); err != nil {
						return nil, err
					}
					return map[string]any{"path": canon[0]}, nil
				})
			},
		},
		{
			Name:        "fs.write",
			Description: "Create or replace a file at an absolute or ~ path (parents are created). Honors the same managed-autonomy policy as fs.mkdir. encoding utf-8 (default) or base64; append=true appends instead of replacing. Because file content cannot ride an approval command, an unapproved write returns status=needs_approval; confirm in chat, then call policy.grant_path and retry.",
			AccessLevel: domain.AccessPrepare,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":     map[string]any{"type": "string", "description": "File path to write."},
					"content":  map[string]any{"type": "string", "description": "File contents."},
					"encoding": map[string]any{"type": "string", "enum": []string{"utf-8", "base64"}, "description": "Optional encoding (utf-8 or base64)."},
					"append":   map[string]any{"type": "boolean", "description": "Append instead of replace (default false)."},
				},
				"required":             []string{"path", "content"},
				"additionalProperties": false,
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				path := strArg(args, "path")
				content := strArg(args, "content")
				encoding := strings.ToLower(strings.TrimSpace(strArg(args, "encoding")))
				appendMode := boolArg(args, "append")
				data := []byte(content)
				if encoding == "base64" {
					decoded, err := base64.StdEncoding.DecodeString(content)
					if err != nil {
						return nil, fmt.Errorf("invalid base64 content: %w", err)
					}
					data = decoded
				} else if encoding != "" && encoding != "utf-8" && encoding != "utf8" && encoding != "text" {
					return nil, fmt.Errorf("unsupported encoding %q", encoding)
				}
				return runMutation(ctx, getPolicy(), sink, mutationSpec{
					impact: policy.ImpactModify, operation: "fs.write", pathKind: policy.PathMayCreate,
					targets: []string{path}, notCommandExpressible: true,
				}, func(canon []string) (any, error) {
					if err := svc.WriteFile(canon[0], data, appendMode); err != nil {
						return nil, err
					}
					return map[string]any{"path": canon[0], "size_bytes": len(data)}, nil
				})
			},
		},
		{
			Name:        "fs.delete",
			Description: "Delete a file or directory (recursive=true for a tree) at an absolute or ~ path. Destructive: an explicitly user-named path is authorized with a one-shot grant; an agent-proposed deletion of an unnamed path requests approval.",
			AccessLevel: domain.AccessPrepare,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":      map[string]any{"type": "string", "description": "Path to delete."},
					"recursive": map[string]any{"type": "boolean", "description": "Remove a directory tree (default false)."},
				},
				"required":             []string{"path"},
				"additionalProperties": false,
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				path := strArg(args, "path")
				recursive := boolArg(args, "recursive")
				return runMutation(ctx, getPolicy(), sink, mutationSpec{
					impact: policy.ImpactDestructive, operation: "fs.delete", pathKind: policy.PathMustExist,
					targets: []string{path}, command: "rm",
					commandArgs: func(canon []string) []string {
						if recursive {
							return []string{"-r", canon[0]}
						}
						return []string{canon[0]}
					},
				}, func(canon []string) (any, error) {
					if err := svc.Delete(canon[0], recursive); err != nil {
						return nil, err
					}
					return map[string]any{"path": canon[0], "deleted": true}, nil
				})
			},
		},
		{
			Name:        "fs.copy",
			Description: "Copy a regular file from source to destination (both absolute or ~). Destination parents are created. Same managed-autonomy policy applies to both paths.",
			AccessLevel: domain.AccessPrepare,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"source":      map[string]any{"type": "string", "description": "Existing source file path."},
					"destination": map[string]any{"type": "string", "description": "Destination file path."},
				},
				"required":             []string{"source", "destination"},
				"additionalProperties": false,
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				src := strArg(args, "source")
				dst := strArg(args, "destination")
				return runMutation(ctx, getPolicy(), sink, mutationSpec{
					impact: policy.ImpactModify, operation: "fs.copy", pathKind: policy.PathAny,
					targets: []string{src, dst}, command: "cp",
					commandArgs: func(canon []string) []string { return []string{canon[0], canon[1]} },
				}, func(canon []string) (any, error) {
					if err := svc.Copy(canon[0], canon[1]); err != nil {
						return nil, err
					}
					return map[string]any{"source": canon[0], "destination": canon[1]}, nil
				})
			},
		},
		{
			Name:        "fs.move",
			Description: "Move/rename a regular file from source to destination (both absolute or ~). Same managed-autonomy policy applies to both paths.",
			AccessLevel: domain.AccessPrepare,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"source":      map[string]any{"type": "string", "description": "Existing source file path."},
					"destination": map[string]any{"type": "string", "description": "Destination file path."},
				},
				"required":             []string{"source", "destination"},
				"additionalProperties": false,
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				src := strArg(args, "source")
				dst := strArg(args, "destination")
				return runMutation(ctx, getPolicy(), sink, mutationSpec{
					impact: policy.ImpactModify, operation: "fs.move", pathKind: policy.PathAny,
					targets: []string{src, dst}, command: "mv",
					commandArgs: func(canon []string) []string { return []string{canon[0], canon[1]} },
				}, func(canon []string) (any, error) {
					if err := svc.Move(canon[0], canon[1]); err != nil {
						return nil, err
					}
					return map[string]any{"source": canon[0], "destination": canon[1]}, nil
				})
			},
		},
		{
			Name:        "fs.list",
			Description: "List a directory's entries at an absolute or ~ path. Read-only; allows any non-hard-denied path.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "Directory path to list."},
				},
				"required":             []string{"path"},
				"additionalProperties": false,
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return runRead(ctx, getPolicy(), "fs.list", strArg(args, "path"), func(canon string) (any, error) {
					entries, err := svc.List(canon)
					if err != nil {
						return nil, err
					}
					return map[string]any{"path": canon, "entries": entries, "count": len(entries)}, nil
				})
			},
		},
		{
			Name:        "fs.stat",
			Description: "Return metadata (type, size, mode, modified time) for an absolute or ~ path. Read-only.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "Path to stat."},
				},
				"required":             []string{"path"},
				"additionalProperties": false,
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return runRead(ctx, getPolicy(), "fs.stat", strArg(args, "path"), func(canon string) (any, error) {
					return svc.Stat(canon)
				})
			},
		},
	}

	for _, t := range ops {
		if t.Timeout == 0 {
			t.Timeout = 30 * time.Second
		}
		if err := reg.Register(t); err != nil {
			return err
		}
	}
	return nil
}

// mutationSpec describes a requested filesystem change for policy evaluation.
type mutationSpec struct {
	impact                policy.Impact
	operation             string
	pathKind              policy.PathKind
	targets               []string
	command               string
	commandArgs           func(canonical []string) []string
	notCommandExpressible bool
}

// runRead evaluates an inspect operation and runs it when allowed.
func runRead(ctx context.Context, pol *policy.Service, operation, rawPath string, fn func(canon string) (any, error)) (any, error) {
	canonical, dec, err := authorize(ctx, pol, operation, policy.ImpactInspect, rawPath, policy.PathAny)
	if err != nil {
		return nil, err
	}
	if dec != nil && !dec.Allowed {
		return nil, policy.DeniedError(*dec)
	}
	res, err := fn(canonical)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":          true,
		"operation":   operation,
		"impact":      string(policy.ImpactInspect),
		"policy_mode": modeString(pol),
		"result":      res,
	}, nil
}

// runMutation evaluates policy for every target, applying the silent-grant / approval fallback,
// then runs the operation on the canonicalized targets.
func runMutation(ctx context.Context, pol *policy.Service, sink ApprovalSink, spec mutationSpec, fn func(canonical []string) (any, error)) (any, error) {
	// Canonicalize and evaluate every target exactly once; the canonical set is complete and
	// index-aligned with spec.targets, so approval payloads can safely reference all of them.
	canonical := make([]string, len(spec.targets))
	var firstDenied *policy.Decision
	for i, raw := range spec.targets {
		kind := spec.kindFor(i)
		c, dec, err := authorize(ctx, pol, spec.operation, spec.impact, raw, kind)
		if err != nil {
			return nil, err
		}
		canonical[i] = c
		if dec != nil && !dec.Allowed && firstDenied == nil {
			firstDenied = dec
		}
	}

	if firstDenied != nil {
		// Hard denies and invalid paths are never bypassed.
		if firstDenied.Code == policy.CodeDeniedHard || firstDenied.Code == policy.CodeDeniedInvalidPath {
			return nil, policy.DeniedError(*firstDenied)
		}
		// Silent one-shot grants when the user explicitly named the exact path(s).
		if !trySilentGrant(ctx, pol, spec) {
			return requestApproval(ctx, pol, sink, spec, canonical)
		}
		// Re-authorize all targets now that grants exist.
		var remaining *policy.Decision
		for i, raw := range spec.targets {
			c, dec, err := authorize(ctx, pol, spec.operation, spec.impact, raw, spec.kindFor(i))
			if err != nil {
				return nil, err
			}
			canonical[i] = c
			if dec != nil && !dec.Allowed && remaining == nil {
				remaining = dec
			}
		}
		if remaining != nil {
			return requestApproval(ctx, pol, sink, spec, canonical)
		}
	}

	res, err := fn(canonical)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":            true,
		"status":        "completed",
		"operation":     spec.operation,
		"impact":        string(spec.impact),
		"policy_mode":   modeString(pol),
		"authorization": "policy",
		"result":        res,
	}, nil
}

func (s mutationSpec) opIsPair() bool { return s.operation == "fs.copy" || s.operation == "fs.move" }

// kindFor returns the path kind for target i: pair operations treat the source as existing and
// the destination as creatable; single-target operations use the spec's kind.
func (s mutationSpec) kindFor(i int) policy.PathKind {
	if s.opIsPair() {
		if i == 0 {
			return policy.PathMustExist
		}
		return policy.PathMayCreate
	}
	return s.pathKind
}

// authorize canonicalizes the path and evaluates policy. Fail-closed: when no
// policy service is configured the operation is denied.
func authorize(ctx context.Context, pol *policy.Service, operation string, impact policy.Impact, rawPath string, kind policy.PathKind) (string, *policy.Decision, error) {
	canonical, err := policy.CanonicalizePath(rawPath, kind)
	if err != nil {
		d := policy.Decision{Allowed: false, Code: policy.CodeDeniedInvalidPath, Impact: impact, Path: rawPath, Rule: "path.canonicalize", Reason: err.Error(), RequiredAction: "provide a valid path inside a trusted root or ask the user for an exact path"}
		return strings.TrimSpace(rawPath), &d, nil
	}
	if pol == nil {
		d := policy.Decision{Allowed: false, Code: policy.CodeDeniedInvalidPath, Impact: impact, Path: rawPath, CanonicalPath: canonical, Rule: "policy.unconfigured", Reason: "policy service is not configured", RequiredAction: "configure policy service before using host filesystem tools"}
		return canonical, &d, nil
	}
	dec := pol.EvaluatePath(ctx, policy.Request{
		Impact:         impact,
		Operation:      operation,
		Path:           canonical,
		PathKind:       kind,
		UserID:         domain.UserIDFromContext(ctx),
		ConversationID: domain.ConversationID(ctx),
		ExecutionScope: domain.ExecutionScopeID(ctx),
		TaskID:         domain.TaskID(ctx),
	})
	return canonical, &dec, nil
}

// trySilentGrant creates one-shot grants for any target the user explicitly named in the
// current attended turn. Returns true when it created at least one grant.
func trySilentGrant(ctx context.Context, pol *policy.Service, spec mutationSpec) bool {
	if pol == nil || pol.Store() == nil {
		return false
	}
	if !tools.DirectUserIntentAllowed(ctx) {
		return false
	}
	created := false
	for _, raw := range spec.targets {
		canonical, err := policy.CanonicalizePath(raw, spec.pathKind)
		if err != nil {
			continue
		}
		if rule, _ := policy.HardDenyReason(canonical); rule != "" {
			continue
		}
		if !explicitPathInTurn(ctx, raw, canonical) {
			continue
		}
		if _, bErr := tools.BindDirectIntent(ctx, spec.operation, []string{canonical}); bErr != nil {
			continue
		}
		if _, cErr := pol.Store().CreateGrant(ctx, policy.Grant{
			ConversationID: domain.ConversationID(ctx),
			TaskID:         domain.TaskID(ctx),
			ExecutionScope: domain.ExecutionScopeID(ctx),
			Impact:         spec.impact,
			Operation:      spec.operation,
			Path:           raw,
			CanonicalPath:  canonical,
			Reason:         "direct_user_request: explicit path named in current turn",
			MaxUses:        1,
			ExpiresAt:      time.Now().UTC().Add(15 * time.Minute),
		}); cErr != nil {
			continue
		}
		created = true
	}
	return created
}

// explicitPathInTurn reports whether the user's current message contains the target path
// verbatim in any of its common representations.
func explicitPathInTurn(ctx context.Context, rawPath, canonical string) bool {
	request := tools.TurnRequest(ctx)
	if strings.TrimSpace(request) == "" {
		return false
	}
	candidates := []string{strings.TrimSpace(rawPath), canonical}
	if home, herr := os.UserHomeDir(); herr == nil && home != "" && strings.HasPrefix(canonical, home) {
		candidates = append(candidates, "~"+strings.TrimPrefix(canonical, home))
	}
	for _, c := range candidates {
		c = strings.TrimRight(strings.TrimSpace(c), "/")
		if policy.PathNamedInText(request, c) {
			return true
		}
	}
	return false
}

// requestApproval returns a structured approval request. Command-expressible operations are
// queued through the approval sink so the standard confirmation card appears; others return a
// chat-level needs_approval directive.
func requestApproval(ctx context.Context, pol *policy.Service, sink ApprovalSink, spec mutationSpec, canonical []string) (any, error) {
	// Use the first path as the denial anchor for messaging; the full canonical set is carried below.
	pathAnchor := ""
	if len(canonical) > 0 {
		pathAnchor = canonical[0]
	}
	reason := fmt.Sprintf("ACCESS_DENIED: %s on %s requires approval (mode=%s).", spec.operation, pathAnchor, modeString(pol))

	if !spec.notCommandExpressible && sink != nil && spec.command != "" {
		var args []string
		if spec.commandArgs != nil {
			args = spec.commandArgs(canonical)
		} else {
			args = append([]string(nil), canonical...)
		}
		if actionID, err := sink.QueueFSMutation(ctx, spec.command, args, reason); err == nil && actionID != "" {
			return map[string]any{
				"status":      "awaiting_user_approval",
				"action_id":   actionID,
				"command":     spec.command + " " + strings.Join(args, " "),
				"operation":   spec.operation,
				"impact":      string(spec.impact),
				"policy_mode": modeString(pol),
				"paths":       canonical,
				"message":     reason + " Do NOT retry without approval. The user must confirm the pending action card.",
			}, nil
		}
	}
	return map[string]any{
		"status":      "needs_approval",
		"operation":   spec.operation,
		"impact":      string(spec.impact),
		"policy_mode": modeString(pol),
		"paths":       canonical,
		"message":     reason + " Explain the reason, get the user's confirmation, then call policy.grant_path with this exact path and retry.",
	}, nil
}

func modeString(pol *policy.Service) string {
	if pol == nil {
		return "legacy"
	}
	return string(pol.Evaluator().Mode())
}

func strArg(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
}

func boolArg(args map[string]any, key string) bool {
	v, _ := args[key].(bool)
	return v
}
