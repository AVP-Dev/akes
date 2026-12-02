package hybrid

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/tools"
)

// RegisterTools registers zero-trust Hybrid Mode client tools into the Tool Registry.
func RegisterTools(reg *tools.Registry, mgr *BridgeManager) error {
	if reg == nil || mgr == nil {
		return nil
	}

	invoke := func(ctx context.Context, bridgeID string, req CapabilityRequest) (any, error) {
		u := domain.UserFromContext(ctx)
		if u == nil || u.ID == "" {
			return nil, ErrBridgeUnauthorized
		}
		resp, err := mgr.Invoke(ctx, u.ID, bridgeID, req)
		if err != nil {
			return nil, err
		}
		if !resp.OK {
			msg := resp.Error
			if msg == "" {
				msg = resp.DeniedReason
			}
			if msg == "" {
				msg = "client bridge denied or failed operation"
			}
			return nil, errors.New(msg)
		}
		return resp.Output, nil
	}

	if err := reg.Register(tools.Tool{
		Name:        "client.fs.list",
		Description: "List files inside an explicitly enabled client root directory over the paired Hybrid Mode bridge (requires client fs_read capability).",
		AccessLevel: domain.AccessRead,
		Timeout:     15 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"bridge_id":  map[string]any{"type": "string", "description": "Optional paired client bridge ID"},
				"root_alias": map[string]any{"type": "string", "description": "Allowed client root alias"},
				"rel_path":   map[string]any{"type": "string", "description": "Relative directory path inside root_alias (default '.')"},
			},
			"required":             []string{"root_alias"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			bridgeID, _ := args["bridge_id"].(string)
			rootAlias, _ := args["root_alias"].(string)
			relPath, _ := args["rel_path"].(string)
			return invoke(ctx, bridgeID, CapabilityRequest{
				Operation: "fs.list",
				RootAlias: rootAlias,
				RelPath:   relPath,
			})
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "client.fs.read",
		Description: "Read a bounded text file inside an explicitly enabled client root directory over the paired Hybrid Mode bridge.",
		AccessLevel: domain.AccessRead,
		Timeout:     15 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"bridge_id":  map[string]any{"type": "string", "description": "Optional paired client bridge ID"},
				"root_alias": map[string]any{"type": "string", "description": "Allowed client root alias"},
				"rel_path":   map[string]any{"type": "string", "description": "Relative file path inside root_alias"},
			},
			"required":             []string{"root_alias", "rel_path"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			bridgeID, _ := args["bridge_id"].(string)
			rootAlias, _ := args["root_alias"].(string)
			relPath, _ := args["rel_path"].(string)
			return invoke(ctx, bridgeID, CapabilityRequest{
				Operation: "fs.read",
				RootAlias: rootAlias,
				RelPath:   relPath,
			})
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "client.fs.write",
		Description: "Write a file inside an explicitly enabled client root directory over the paired Hybrid Mode bridge (always requires local Confirmation Gate approval on client).",
		AccessLevel: domain.AccessPrepare,
		Timeout:     60 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"bridge_id":  map[string]any{"type": "string", "description": "Optional paired client bridge ID"},
				"root_alias": map[string]any{"type": "string", "description": "Allowed client root alias"},
				"rel_path":   map[string]any{"type": "string", "description": "Relative file path inside root_alias"},
				"content":    map[string]any{"type": "string", "description": "UTF-8 file contents to write"},
				"reason":     map[string]any{"type": "string", "description": "Short reason shown in local Confirmation Gate"},
			},
			"required":             []string{"root_alias", "rel_path", "content", "reason"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			bridgeID, _ := args["bridge_id"].(string)
			rootAlias, _ := args["root_alias"].(string)
			relPath, _ := args["rel_path"].(string)
			content, _ := args["content"].(string)
			reason, _ := args["reason"].(string)
			return invoke(ctx, bridgeID, CapabilityRequest{
				Operation: "fs.write",
				RootAlias: rootAlias,
				RelPath:   relPath,
				Content:   content,
				Reason:    reason,
			})
		},
	}); err != nil {
		return err
	}

	return reg.Register(tools.Tool{
		Name:        "client.cli.exec",
		Description: "Execute an allowlisted local CLI executable inside an allowed client root over the paired Hybrid Mode bridge (always requires local Confirmation Gate approval on client).",
		AccessLevel: domain.AccessPrepare,
		Timeout:     125 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"bridge_id": map[string]any{"type": "string", "description": "Optional paired client bridge ID"},
				"command":   map[string]any{"type": "string", "description": "Bare executable name present in client allowed_commands"},
				"args": map[string]any{
					"type":  "array",
					"items": map[string]any{"type": "string"},
				},
				"cwd_alias":   map[string]any{"type": "string", "description": "Allowed client root alias used as working directory"},
				"reason":      map[string]any{"type": "string", "description": "Short reason shown in local Confirmation Gate"},
				"timeout_sec": map[string]any{"type": "integer", "description": "Optional timeout in seconds (max 120)"},
			},
			"required":             []string{"command", "cwd_alias", "reason"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			bridgeID, _ := args["bridge_id"].(string)
			cmdStr, _ := args["command"].(string)
			cwdAlias, _ := args["cwd_alias"].(string)
			reason, _ := args["reason"].(string)
			var cmdArgs []string
			if rawArgs, ok := args["args"].([]any); ok {
				for _, item := range rawArgs {
					s, isStr := item.(string)
					if !isStr {
						return nil, fmt.Errorf("args items must be strings")
					}
					cmdArgs = append(cmdArgs, s)
				}
			}
			timeoutSec := 0
			switch v := args["timeout_sec"].(type) {
			case float64:
				timeoutSec = int(v)
			case int:
				timeoutSec = v
			}
			return invoke(ctx, bridgeID, CapabilityRequest{
				Operation:  "cli.exec",
				Command:    cmdStr,
				Args:       cmdArgs,
				CwdAlias:   cwdAlias,
				Reason:     reason,
				TimeoutSec: timeoutSec,
			})
		},
	})
}
