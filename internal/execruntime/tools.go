package execruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/tools"
)

// RegisterTools exposes workspace_create, file_read, file_write, code_execute, and workspace_list
// through AKES's existing Tool Registry.
func RegisterTools(reg *tools.Registry, svc *Service) error {
	if svc == nil {
		return errors.New("execution runtime service is required")
	}

	if err := reg.Register(tools.Tool{
		Name:        "workspace_create",
		Description: "Create or reuse an isolated execution workspace (temporary, conversation, or project). Conversation and project workspaces persist across turns and stage uploaded conversation files under inputs/.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     15 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"type":            map[string]any{"type": "string", "enum": []string{"temporary", "conversation", "project"}, "description": "Workspace lifecycle type"},
				"conversation_id": map[string]any{"type": "string", "description": "Optional conversation ID (defaults to active conversation)"},
				"project_id":      map[string]any{"type": "string", "description": "Project ID (required when type is project)"},
			},
			"required":             []string{"type"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			wsType := WorkspaceType(strings.TrimSpace(strArg(args, "type")))
			convID := strArg(args, "conversation_id")
			projID := strArg(args, "project_id")
			ws, err := svc.CreateWorkspace(ctx, wsType, convID, projID)
			if err != nil {
				return nil, err
			}
			out := map[string]any{
				"workspace_id":     ws.ID,
				"workspace_type":   ws.Type,
				"workspace_status": ws.Status,
			}
			if ws.ConversationID != "" {
				out["conversation_id"] = ws.ConversationID
			}
			if ws.ProjectID != "" {
				out["project_id"] = ws.ProjectID
			}
			if len(ws.StagedFiles) > 0 {
				out["staged_files"] = ws.StagedFiles
			}
			return out, nil
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "file_read",
		Description: "Read a file inside an authorized execution workspace with optional line offset and limit.",
		AccessLevel: domain.AccessRead,
		Timeout:     15 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id": map[string]any{"type": "string", "description": "Authorized workspace ID"},
				"path":         map[string]any{"type": "string", "description": "Relative path inside the workspace"},
				"offset":       map[string]any{"type": "integer", "description": "Optional 1-based starting line number"},
				"limit":        map[string]any{"type": "integer", "description": "Optional maximum lines to read (default 500, max 2000)"},
			},
			"required":             []string{"workspace_id", "path"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return svc.ReadFile(ctx, strArg(args, "workspace_id"), strArg(args, "path"), intArg(args, "offset"), intArg(args, "limit"))
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "file_write",
		Description: "Create or update a file inside an authorized execution workspace. Supports utf-8 (default) or base64 encoding.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     15 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id": map[string]any{"type": "string", "description": "Authorized workspace ID"},
				"path":         map[string]any{"type": "string", "description": "Relative path inside the workspace"},
				"content":      map[string]any{"type": "string", "description": "File contents"},
				"encoding":     map[string]any{"type": "string", "enum": []string{"utf-8", "base64"}, "description": "Optional encoding (utf-8 or base64)"},
			},
			"required":             []string{"workspace_id", "path", "content"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return svc.WriteFile(ctx, strArg(args, "workspace_id"), strArg(args, "path"), strArg(args, "content"), strArg(args, "encoding"))
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "code_execute",
		Description: "Execute a Python 3, Go, or Bash program locally inside a sandboxed workspace without extra LLM calls. Provide either inline code or a workspace-relative script_path. Generated files are automatically registered as downloadable artifacts.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     codeExecuteTimeout(svc),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id":    map[string]any{"type": "string", "description": "Authorized workspace ID"},
				"language":        map[string]any{"type": "string", "enum": []string{"python", "go", "bash"}, "description": "Execution runtime language"},
				"code":            map[string]any{"type": "string", "description": "Inline source code (mutually exclusive with script_path)"},
				"script_path":     map[string]any{"type": "string", "description": "Relative script path inside the workspace (mutually exclusive with code)"},
				"timeout_seconds": map[string]any{"type": "integer", "description": "Optional timeout in seconds"},
				"arguments":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional command-line arguments passed to the script/program"},
			},
			"required":             []string{"workspace_id", "language"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			res, err := svc.ExecuteCode(ctx, ExecuteRequest{
				WorkspaceID:    strArg(args, "workspace_id"),
				Language:       Language(strings.ToLower(strings.TrimSpace(strArg(args, "language")))),
				Code:           strArg(args, "code"),
				ScriptPath:     strArg(args, "script_path"),
				TimeoutSeconds: intArg(args, "timeout_seconds"),
				Arguments:      strSliceArg(args, "arguments"),
			})
			if err != nil {
				return nil, err
			}
			if res.Status == ExecBlocked {
				return nil, fmt.Errorf("%s", res.Error)
			}
			return res, nil
		},
	}); err != nil {
		return err
	}

	// prototype.create_html
	if err := reg.Register(tools.Tool{
		Name:        "prototype.create_html",
		Description: "Create a quick HTML prototype/dashboard in a conversation workspace and return a downloadable artifact URL the user can open in a browser.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     15 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"conversation_id": map[string]any{"type": "string", "description": "Conversation ID (defaults to active conversation)"},
				"title":           map[string]any{"type": "string", "description": "Optional prototype title"},
				"html":            map[string]any{"type": "string", "description": "Full HTML document content"},
			},
			"required":             []string{"html"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			convID := strArg(args, "conversation_id")
			if convID == "" {
				convID = domain.ConversationID(ctx)
			}
			return svc.SavePrototypeHTML(ctx, convID, strArg(args, "title"), strArg(args, "html"))
		},
	}); err != nil {
		return err
	}

	return reg.Register(tools.Tool{
		Name:        "workspace_list",
		Description: "List files and directories inside an authorized execution workspace.",
		AccessLevel: domain.AccessRead,
		Timeout:     15 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspace_id": map[string]any{"type": "string", "description": "Authorized workspace ID"},
				"path":         map[string]any{"type": "string", "description": "Optional relative subdirectory path"},
				"recursive":    map[string]any{"type": "boolean", "description": "Optional recursive listing"},
			},
			"required":             []string{"workspace_id"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			entries, err := svc.ListFiles(ctx, strArg(args, "workspace_id"), strArg(args, "path"), boolArg(args, "recursive"))
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"workspace_id": strArg(args, "workspace_id"),
				"entries":      entries,
				"count":        len(entries),
			}, nil
		},
	})
}

func codeExecuteTimeout(svc *Service) time.Duration {
	if svc != nil && svc.cfg != nil && svc.cfg.Execution.MaxTimeoutSeconds > 0 {
		// Give SandboxRunner headroom to emit a structured ExecTimedOut before Registry cancels ctx.
		return time.Duration(svc.cfg.Execution.MaxTimeoutSeconds)*time.Second + 5*time.Second
	}
	return 5 * time.Minute
}

func strArg(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return v
}

func intArg(args map[string]any, key string) int {
	if f, ok := args[key].(float64); ok {
		return int(f)
	}
	return 0
}

func boolArg(args map[string]any, key string) bool {
	b, _ := args[key].(bool)
	return b
}

func strSliceArg(args map[string]any, key string) []string {
	raw, ok := args[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
