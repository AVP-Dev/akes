package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

var (
	ErrUnknownTool      = errors.New("unknown tool")
	ErrInvalidArguments = errors.New("invalid tool arguments")
	ErrPermissionDenied = errors.New("tool execution denied by server permission policy")
	ErrDuplicateTool    = errors.New("duplicate tool registration")
)

// Tool defines an executable capability exposed to the Agent Loop.
type Tool struct {
	Name        string
	Description string
	AccessLevel domain.AccessLevel
	Timeout     time.Duration
	Parameters  map[string]any // JSON Schema object with properties + required
	Handler     func(ctx context.Context, args map[string]any) (any, error)
}

// Result is the structured, bounded, redacted outcome of a tool call.
type Result struct {
	ToolName  string `json:"tool_name"`
	OK        bool   `json:"ok"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated,omitempty"`
	Error     string `json:"error,omitempty"`
	Duration  int64  `json:"duration_ms"`
}

// PermissionPolicy decides whether an invocation at a given access level is authorized on the server.
type PermissionPolicy interface {
	AuthorizeTool(ctx context.Context, toolName string, level domain.AccessLevel, args map[string]any) error
}

type progressKey struct{}
type turnRequestKey struct{}
type directUserIntentKey struct{}

// WithTurnRequest makes the latest user request available to policy-aware tools without
// adding it to tool arguments or persisting it in action records.
func WithTurnRequest(ctx context.Context, request string) context.Context {
	return context.WithValue(ctx, turnRequestKey{}, request)
}

// WithDirectUserIntent marks whether the current request came from an attended user turn.
// Background schedulers and delegated execution must explicitly set false; their prompts are
// not new grants of authority even when they originated from an earlier user message.
func WithDirectUserIntent(ctx context.Context, allowed bool) context.Context {
	return context.WithValue(ctx, directUserIntentKey{}, allowed)
}

func DirectUserIntentAllowed(ctx context.Context) bool {
	allowed, ok := ctx.Value(directUserIntentKey{}).(bool)
	return ok && allowed
}

func DirectUserIntentSet(ctx context.Context) bool {
	_, ok := ctx.Value(directUserIntentKey{}).(bool)
	return ok
}

func TurnRequest(ctx context.Context) string {
	value, _ := ctx.Value(turnRequestKey{}).(string)
	return value
}

// WithProgress lets long-running tools stream factual process output into the current chat run.
func WithProgress(ctx context.Context, emit func(string)) context.Context {
	return context.WithValue(ctx, progressKey{}, emit)
}

// EmitProgress forwards a bounded process output chunk when the caller is streaming a turn.
func EmitProgress(ctx context.Context, chunk string) {
	if emit, ok := ctx.Value(progressKey{}).(func(string)); ok && emit != nil {
		emit(chunk)
	}
}

// DefaultPolicy allows READ and PREPARE tools by default and blocks EXECUTE/PUBLISH/DESTRUCTIVE
// unless explicitly implemented/approved by a higher-level approval checker.
type DefaultPolicy struct{}

func (DefaultPolicy) AuthorizeTool(_ context.Context, toolName string, level domain.AccessLevel, _ map[string]any) error {
	switch level {
	case domain.AccessRead, domain.AccessPrepare:
		return nil
	default:
		return fmt.Errorf("%w: tool %s requires explicit user approval for level %s", ErrPermissionDenied, toolName, level)
	}
}

// HostToolAdminGate is a PermissionPolicy decorator that restricts host tools
// (fs.*, host.*, terminal_*, file.*) to users with the admin role. It wraps the
// registry's base policy so level checks still apply after the role check.
type HostToolAdminGate struct {
	Next PermissionPolicy
}

func (g HostToolAdminGate) AuthorizeTool(ctx context.Context, toolName string, level domain.AccessLevel, args map[string]any) error {
	if IsHostTool(toolName) {
		u := domain.UserFromContext(ctx)
		if u == nil || u.Role != domain.RoleAdmin {
			return fmt.Errorf("%w: host tool %s requires admin role", ErrPermissionDenied, toolName)
		}
	}
	next := g.Next
	if next == nil {
		next = DefaultPolicy{}
	}
	return next.AuthorizeTool(ctx, toolName, level, args)
}

// IsHostTool reports whether a tool name belongs to the trusted-operator host tool surface.
func IsHostTool(toolName string) bool {
	switch {
	case strings.HasPrefix(toolName, "fs."):
		return true
	case strings.HasPrefix(toolName, "host."):
		return true
	case strings.HasPrefix(toolName, "terminal_"):
		return true
	case strings.HasPrefix(toolName, "file."):
		return true
	default:
		return false
	}
}

// Registry validates, authorizes, executes, truncates, redacts, and audits tool invocations.
type Registry struct {
	mu        sync.RWMutex
	tools     map[string]Tool
	order     []string
	maxOutput int
	policy    PermissionPolicy
	redactor  *security.Redactor
	store     *storage.Store
}

// NewRegistry creates a Tool Registry.
func NewRegistry(maxOutputBytes int, policy PermissionPolicy, redactor *security.Redactor, store *storage.Store) *Registry {
	if maxOutputBytes <= 0 {
		maxOutputBytes = 64 * 1024
	}
	if policy == nil {
		policy = DefaultPolicy{}
	}
	if redactor == nil {
		redactor = security.NewRedactor()
	}
	return &Registry{
		tools:     make(map[string]Tool),
		maxOutput: maxOutputBytes,
		policy:    policy,
		redactor:  redactor,
		store:     store,
	}
}

// Register adds a tool definition. Registering a duplicate name panics (fail-fast at startup):
// a silent overwrite would hide which tool actually serves a name after a merge.
func (r *Registry) Register(t Tool) error {
	if strings.TrimSpace(t.Name) == "" {
		return errors.New("tool name is required")
	}
	if t.Handler == nil {
		return fmt.Errorf("tool %s requires a handler", t.Name)
	}
	normalized, err := r.normalizeTool(t)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[normalized.Name]; exists {
		panic(fmt.Sprintf("%v: %s", ErrDuplicateTool, normalized.Name))
	}
	r.order = append(r.order, normalized.Name)
	r.tools[normalized.Name] = normalized
	return nil
}

// RegisterDynamic adds a tool definition discovered at runtime (e.g. MCP server tools).
// A duplicate name is rejected with ErrDuplicateTool instead of panicking, so the caller
// can log the collision and keep the already-registered tool.
func (r *Registry) RegisterDynamic(t Tool) error {
	if strings.TrimSpace(t.Name) == "" {
		return errors.New("tool name is required")
	}
	if t.Handler == nil {
		return fmt.Errorf("tool %s requires a handler", t.Name)
	}
	normalized, err := r.normalizeTool(t)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[normalized.Name]; exists {
		return fmt.Errorf("%w: %s", ErrDuplicateTool, normalized.Name)
	}
	r.order = append(r.order, normalized.Name)
	r.tools[normalized.Name] = normalized
	return nil
}

func (r *Registry) normalizeTool(t Tool) (Tool, error) {
	if t.Timeout <= 0 {
		t.Timeout = 30 * time.Second
	}
	if t.Parameters == nil {
		t.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	if t.Parameters != nil {
		sanitized, _ := llm.SanitizeToolSchema(llm.ToolDefinition{
			Type: "function",
			Function: llm.FunctionSchema{
				Name:       t.Name,
				Parameters: t.Parameters,
			},
		})
		if err := llm.ValidateToolSchema(llm.ToolDefinition{
			Type: "function",
			Function: llm.FunctionSchema{
				Name:       t.Name,
				Parameters: sanitized.Function.Parameters,
			},
		}); err != nil {
			return Tool{}, err
		}
		t.Parameters = sanitized.Function.Parameters
	}
	return t, nil
}

// Definitions returns OpenAI-compatible tool definitions in registration order.
func (r *Registry) Definitions() []llm.ToolDefinition {
	return r.DefinitionsForAccess()
}

// DefinitionsForAccess returns tool definitions filtered to the specified AccessLevels
// (or all registered tools if no levels are passed). Used to strictly isolate Conversation
// Agent Loop (READ+PREPARE only) from Writer execution tools (EXECUTE).
func (r *Registry) DefinitionsForAccess(levels ...domain.AccessLevel) []llm.ToolDefinition {
	var allowed map[domain.AccessLevel]bool
	if len(levels) > 0 {
		allowed = make(map[domain.AccessLevel]bool, len(levels))
		for _, lv := range levels {
			allowed[lv] = true
		}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	defs := make([]llm.ToolDefinition, 0, len(r.order))
	for _, name := range r.order {
		t := r.tools[name]
		if allowed != nil && !allowed[t.AccessLevel] {
			continue
		}
		defs = append(defs, llm.ToolDefinition{
			Type: "function",
			Function: llm.FunctionSchema{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.Parameters,
			},
		})
	}
	return defs
}

// Execute validates argsJSON, enforces server permissions and timeouts, redacts/truncates output, and audits.
func (r *Registry) Execute(ctx context.Context, name string, argsJSON string) Result {
	start := time.Now()
	r.mu.RLock()
	t, ok := r.tools[name]
	if !ok {
		for k, cand := range r.tools {
			if strings.ReplaceAll(k, ".", "_") == name {
				t = cand
				ok = true
				break
			}
		}
	}
	r.mu.RUnlock()
	if !ok {
		return r.finishAudit(ctx, name, "denied", Result{
			ToolName: name,
			OK:       false,
			Error:    fmt.Sprintf("%v: %s", ErrUnknownTool, name),
			Duration: time.Since(start).Milliseconds(),
		})
	}

	args, err := parseAndValidateArgs(argsJSON, t.Parameters)
	if err != nil {
		return r.finishAudit(ctx, name, "invalid_args", Result{
			ToolName: name,
			OK:       false,
			Error:    r.redactor.Redact(err.Error()),
			Duration: time.Since(start).Milliseconds(),
		})
	}

	if err := r.policy.AuthorizeTool(ctx, name, t.AccessLevel, args); err != nil {
		return r.finishAudit(ctx, name, "denied", Result{
			ToolName: name,
			OK:       false,
			Error:    r.redactor.Redact(err.Error()),
			Duration: time.Since(start).Milliseconds(),
		})
	}

	execCtx, cancel := context.WithTimeout(ctx, t.Timeout)
	defer cancel()

	rawOut, execErr := t.Handler(execCtx, args)
	dur := time.Since(start).Milliseconds()
	if execErr != nil {
		errMsg := r.redactor.Redact(execErr.Error())
		return r.finishAudit(ctx, name, "error", Result{
			ToolName: name,
			OK:       false,
			Error:    errMsg,
			Duration: dur,
		})
	}

	encoded := encodeOutput(rawOut)
	encoded = r.redactor.Redact(encoded)
	truncated := false
	if len(encoded) > r.maxOutput {
		encoded = encoded[:r.maxOutput] + "\n...[truncated]"
		truncated = true
	}
	return r.finishAudit(ctx, name, "ok", Result{
		ToolName:  name,
		OK:        true,
		Output:    encoded,
		Truncated: truncated,
		Duration:  dur,
	})
}

func (r *Registry) finishAudit(ctx context.Context, name, outcome string, res Result) Result {
	if r.store != nil {
		r.store.RecordAudit(ctx, "tool", name, "agent_loop", "tool", name, outcome, map[string]any{
			"duration_ms": res.Duration,
			"truncated":   res.Truncated,
			"error":       res.Error,
		})
	}
	return res
}

func encodeOutput(v any) string {
	switch val := v.(type) {
	case nil:
		return "{}"
	case string:
		return val
	default:
		b, err := json.MarshalIndent(val, "", "  ")
		if err != nil {
			return fmt.Sprintf("%v", val)
		}
		return string(b)
	}
}

func parseAndValidateArgs(argsJSON string, schema map[string]any) (map[string]any, error) {
	trimmed := strings.TrimSpace(argsJSON)
	if trimmed == "" {
		trimmed = "{}"
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
		return nil, fmt.Errorf("%w: malformed JSON: %v", ErrInvalidArguments, err)
	}
	if args == nil {
		args = map[string]any{}
	}

	if reqList, ok := toStringSlice(schema["required"]); ok {
		for _, reqKey := range reqList {
			val, exists := args[reqKey]
			if !exists || val == nil {
				return nil, fmt.Errorf("%w: missing required field %q", ErrInvalidArguments, reqKey)
			}
			if s, ok := val.(string); ok && strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("%w: required field %q must not be empty", ErrInvalidArguments, reqKey)
			}
		}
	}

	props, _ := schema["properties"].(map[string]any)
	if props != nil {
		for k, v := range args {
			propRaw, known := props[k]
			if !known {
				return nil, fmt.Errorf("%w: unexpected parameter %q", ErrInvalidArguments, k)
			}
			propMap, _ := propRaw.(map[string]any)
			if err := validateValueType(k, v, propMap); err != nil {
				return nil, err
			}
		}
	}
	return args, nil
}

func validateValueType(key string, val any, prop map[string]any) error {
	if prop == nil || val == nil {
		return nil
	}
	expectedType, _ := prop["type"].(string)
	switch expectedType {
	case "string":
		s, ok := val.(string)
		if !ok {
			return fmt.Errorf("%w: %q must be a string", ErrInvalidArguments, key)
		}
		if enumVals, ok := toStringSlice(prop["enum"]); ok && len(enumVals) > 0 {
			found := false
			for _, e := range enumVals {
				if e == s {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("%w: %q must be one of %v", ErrInvalidArguments, key, enumVals)
			}
		}
	case "boolean":
		if _, ok := val.(bool); !ok {
			return fmt.Errorf("%w: %q must be a boolean", ErrInvalidArguments, key)
		}
	case "integer":
		f, ok := val.(float64)
		if !ok || f != float64(int64(f)) {
			return fmt.Errorf("%w: %q must be an integer", ErrInvalidArguments, key)
		}
	case "number":
		if _, ok := val.(float64); !ok {
			return fmt.Errorf("%w: %q must be a number", ErrInvalidArguments, key)
		}
	case "array":
		if _, ok := val.([]any); !ok {
			return fmt.Errorf("%w: %q must be an array", ErrInvalidArguments, key)
		}
	case "object":
		if _, ok := val.(map[string]any); !ok {
			return fmt.Errorf("%w: %q must be an object", ErrInvalidArguments, key)
		}
	}
	return nil
}

func toStringSlice(v any) ([]string, bool) {
	switch s := v.(type) {
	case []string:
		return s, true
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out, true
	default:
		return nil, false
	}
}
