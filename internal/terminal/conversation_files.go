package terminal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/tools"
)

const maxConversationFileBytes = 256 << 10

var conversationFileOperations = []string{"file.create", "file.write", "file.read", "file.delete", "file.list", "file.finish"}

type FileScopeDecision struct {
	Status     string                   `json:"status"`
	Choice     string                   `json:"choice"`
	Provider   string                   `json:"provider,omitempty"`
	Model      string                   `json:"model,omitempty"`
	Confidence float64                  `json:"confidence"`
	Threshold  float64                  `json:"threshold"`
	LatencyMS  int64                    `json:"latency_ms"`
	Profiles   []FileScopeProfileResult `json:"profiles,omitempty"`
}

type FileScopeProfileResult struct {
	Profile    string  `json:"profile"`
	Choice     string  `json:"choice,omitempty"`
	Confidence float64 `json:"confidence"`
	Threshold  float64 `json:"threshold"`
	Status     string  `json:"status"`
	Applied    bool    `json:"applied"`
	Provider   string  `json:"provider,omitempty"`
	Model      string  `json:"model,omitempty"`
	LatencyMS  int64   `json:"latency_ms"`
}

type FileScopeGuard func(context.Context, string) (FileScopeDecision, error)

// IsSelfContainedTemporaryFileRequest identifies a complete, isolated file CRUD task.
// It is used only to avoid exposing unrelated tool schemas and historical context.
func IsSelfContainedTemporaryFileRequest(request string) bool {
	_, ok := deriveTemporaryFileOperations(request)
	return ok
}

func deriveTemporaryFileOperations(request string) ([]string, bool) {
	text := normalizeFileIntentText(request)
	contains := func(phrases ...string) bool {
		for _, phrase := range phrases {
			if strings.Contains(text, phrase) {
				return true
			}
		}
		return false
	}
	russian := contains("файл") && contains("каталог", "папк")
	temporary := (contains("временн") && contains("каталог", "папк")) ||
		(contains("temporary") && contains("directory", "folder", "dir"))
	create := (contains("созда") && contains("файл")) ||
		(contains("create", "make") && contains("file"))
	read := (contains("проверь", "провер", "прочитай", "прочитать") && contains("содержим", "файл")) ||
		(contains("verify", "check", "read") && contains("content", "file"))
	remove := (contains("удал", "убери") && contains("файл")) ||
		(contains("delete", "remove") && contains("file"))
	empty := (contains("пуст") && contains("каталог", "папк")) ||
		(contains("empty") && contains("directory", "folder", "dir"))
	if !temporary || !create || !read || !remove || !empty {
		return nil, false
	}
	if contains("не созда", "не провер", "не читай", "не удал", "не убирай", "don't create", "do not create", "don't read", "do not read", "don't delete", "do not delete", "don't remove", "do not remove", "search", "web", "website", "browser", "project", "repository", "terminal", "shell", "поиск", "сайт", "браузер", "проект", "репозитор", "терминал", "команд") {
		return nil, false
	}
	if !russian && !contains("file") {
		return nil, false
	}
	// file.finish verifies the actual final directory state, so listing the same
	// directory first would duplicate work without strengthening the proof.
	return []string{"file.create", "file.read", "file.delete"}, true
}

// hasDirectBoundedFileIntent treats a complete, affirmative file workflow in the current
// user turn as one-shot authorization for the exact generated temporary-directory scope.
// The action adapter derives the operation set from that same request; no model output or
// Decision Service recommendation can widen the grant.
func hasDirectBoundedFileIntent(request string) bool {
	text := normalizeFileIntentText(request)
	_, completeFileTask := deriveTemporaryFileOperations(request)
	if !completeFileTask || strings.Contains(text, "не разрешаю") || strings.Contains(text, "не даю разреш") ||
		strings.Contains(text, "не создавай") || strings.Contains(text, "не удаляй") ||
		strings.Contains(text, "do not authorize") || strings.Contains(text, "don t authorize") ||
		strings.Contains(text, "do not create") || strings.Contains(text, "don t create") ||
		strings.Contains(text, "do not delete") || strings.Contains(text, "don t delete") ||
		strings.Contains(text, "только после подтверж") || strings.Contains(text, "сначала подтверди") ||
		strings.Contains(text, "after confirmation") || strings.Contains(text, "only after approval") ||
		strings.Contains(text, "только после одобр") || strings.Contains(text, "кроме") || strings.Contains(text, "except") ||
		strings.Contains(text, "how to ") || strings.Contains(text, "how do i ") || strings.Contains(text, "should i ") ||
		strings.Contains(text, "пример") || strings.Contains(text, "цитат") || strings.Contains(text, "объясни") ||
		strings.Contains(text, "расскажи") || strings.Contains(text, "можно ли") || strings.Contains(text, "стоит ли") ||
		strings.Contains(text, "quoted text") || strings.Contains(text, "example of") || strings.Contains(text, "explain how") {
		return false
	}
	return true
}

func normalizeFileIntentText(value string) string {
	fields := strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	return strings.Join(fields, " ")
}

func guardRequiresHumanReview(decision FileScopeDecision) bool {
	for _, profile := range decision.Profiles {
		if profile.Applied && (profile.Choice == "deny" || profile.Choice == "require_approval") {
			return true
		}
	}
	return len(decision.Profiles) == 0 && decision.Status == "ok" && !decisionUncertain(decision) && decision.Confidence >= decision.Threshold &&
		(decision.Choice == "deny" || decision.Choice == "require_approval")
}

func decisionUncertain(decision FileScopeDecision) bool {
	return decision.Status == "uncertain" || decision.Choice == "uncertain" || decision.Choice == "fallback_policy"
}

// RegisterConversationFileTools exposes typed, shell-free file operations. Every mutation is
// checked against the existing ActionStore grant bound to the current execution scope.
func RegisterConversationFileTools(reg *tools.Registry, store *ActionStore, guards ...FileScopeGuard) error {
	if store == nil {
		return errors.New("terminal action store is required")
	}
	if err := reg.Register(tools.Tool{
		Name: "file.prepare", Description: "Prepare one grouped file scope for this task, listing only operations explicitly required by the user. Omit root unless the user named a directory; the server will choose a fresh temporary directory. A complete, affirmative request to create, verify, and remove temporary files authorizes only those derived operations inside the generated task directory; the Go Policy Engine activates that exact one-task scope without a duplicate approval. Ambiguous, negated, or explicitly approval-gated requests remain pending for the user. This tool performs no file CRUD.", AccessLevel: domain.AccessPrepare,
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"operations": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"file.create", "file.write", "file.read", "file.delete", "file.list"}}}, "root": map[string]any{"type": "string", "description": "Optional exact directory explicitly named by the user"}, "reason": map[string]any{"type": "string"}}, "required": []string{"operations", "reason"}, "additionalProperties": false},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			if domain.UserIDFromContext(ctx) == "" {
				return nil, errors.New("authenticated user required")
			}
			requested, ok := args["operations"].([]any)
			if !ok || len(requested) == 0 || len(requested) > 5 {
				return nil, errors.New("operations must contain 1 to 5 supported file operations")
			}
			ops := make([]string, 0, len(requested)+1)
			seen := map[string]bool{}
			for _, v := range requested {
				op, ok := v.(string)
				if !ok || !isConversationFileOperation(op) || op == "file.finish" || seen[op] {
					return nil, fmt.Errorf("unsupported or duplicate file operation %q", v)
				}
				seen[op] = true
				ops = append(ops, op)
			}
			root, _ := args["root"].(string)
			root = strings.TrimSpace(root)
			userRequest := tools.TurnRequest(ctx)
			derivedOps, recognized := deriveTemporaryFileOperations(userRequest)
			if root == "" && recognized {
				ops = derivedOps
				seen = make(map[string]bool, len(ops))
				for _, op := range ops {
					seen[op] = true
				}
			}
			ops = append(ops, "file.finish")
			rootWasGenerated := root == ""
			tempDir, tempErr := conversationTempDir()
			if tempErr != nil {
				return nil, tempErr
			}
			if root == "" {
				root = filepath.Join(tempDir, "akes-"+domain.NewID("scope"))
			}
			if !filepath.IsAbs(root) || filepath.Clean(root) != root || filepath.Dir(root) != tempDir || strings.ContainsAny(filepath.Base(root), "/\\\x00") {
				return nil, errors.New("file scope root must be a new direct child of the system temporary directory")
			}
			if _, err := os.Lstat(root); err == nil {
				return nil, errors.New("file scope root already exists")
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			reason, _ := args["reason"].(string)
			level := "medium"
			riskText := "Creates a new, empty temporary directory and limits approved file operations to that directory."
			if seen["file.delete"] {
				level = "high"
				riskText = "Allows file deletion, limited to a new temporary directory generated for this task."
			}
			stored := append([]string{root}, ops...)
			guardInfo := FileScopeDecision{Status: "not_configured", Choice: "fallback_policy"}
			if len(guards) > 0 && guards[0] != nil {
				state := fmt.Sprintf("User request: %s\nProposed operations: %s\nProposed root: %s\nReason: %s", truncateGuardText(tools.TurnRequest(ctx), 1200), strings.Join(ops, ", "), root, truncateGuardText(reason, 400))
				decision, guardErr := guards[0](ctx, state)
				if guardErr != nil {
					guardInfo = FileScopeDecision{Status: "unavailable", Choice: "fallback_policy"}
				} else {
					guardInfo = decision
				}
			}
			if guardRequiresHumanReview(guardInfo) {
				level = "high"
				riskText = "Decision Service raised an advisory risk concern. The Go Policy Engine still decides authorization from the user's direct request and the exact temporary-directory scope."
			}
			directAuthorization := rootWasGenerated && recognized && hasDirectBoundedFileIntent(userRequest)
			var intentBinding tools.DirectIntentBinding
			if directAuthorization {
				resources := append([]string{root}, ops...)
				intentBinding, tempErr = tools.BindDirectIntent(ctx, "conversation.file.workflow", resources)
				directAuthorization = tempErr == nil && (intentBinding.ExecutionScopeID != "" || intentBinding.TaskID != "")
				if directAuthorization {
					reason = strings.TrimSpace(reason + " [" + intentBinding.AuditMarker() + "]")
				}
			}
			act, createErr := store.CreateInScopeChecked(domain.UserIDFromContext(ctx), domain.ConversationID(ctx), domain.ExecutionScopeID(ctx), domain.TaskID(ctx), "file.scope", stored, reason, RiskAssessment{Level: level, Risks: riskText}, nil)
			if createErr != nil {
				return nil, createErr
			}
			act.ScopeSummary = "Operations: " + strings.Join(ops, ", ") + "; resource: " + root + "; expires when this task finishes"
			act.SuggestedCommands = append([]string(nil), ops...)
			act.SuggestedRoots = []string{root}
			act.AllowAlwaysEligible = false
			act.AlwaysReason = "Temporary file scopes are limited to the current task."
			if directAuthorization {
				approved, grant, approveErr := store.ApproveWithScope(ctx, act.ID, GrantRequest{GrantMode: "task"})
				if approveErr != nil {
					return nil, fmt.Errorf("activate directly requested temporary file scope: %w", approveErr)
				}
				return map[string]any{"status": "authorized", "authorization_source": "direct_user_request", "action_id": approved.ID, "grant_mode": grant.GrantMode, "scope_summary": approved.ScopeSummary, "operations": grant.AllowedCommands, "resource_root": grant.ResourceRoots[0], "expires_at": grant.ExpiresAt, "decision_guard": guardInfo}, nil
			}
			return map[string]any{"status": "awaiting_user_approval", "action_id": act.ID, "command": act.Command, "args": act.Args, "risk": act.Risk, "risks": act.Risks, "reason": act.Reason, "scope_summary": act.ScopeSummary, "suggested_commands": act.SuggestedCommands, "suggested_resource_roots": act.SuggestedRoots, "allow_always_eligible": false, "always_reason": act.AlwaysReason, "decision_guard": guardInfo}, nil
		},
	}); err != nil {
		return err
	}

	register := func(name, description string, properties map[string]any, required []string, fn func(context.Context, map[string]any) (any, error)) error {
		return reg.Register(tools.Tool{Name: name, Description: description, AccessLevel: domain.AccessPrepare, Parameters: map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}, Handler: fn})
	}
	pathProp := map[string]any{"type": "string", "description": "A relative path inside the approved root; never pass an absolute path or .."}
	contentProp := map[string]any{"type": "string", "description": "UTF-8 file content (maximum 256 KiB)"}
	if err := register("file.create", "Create a new regular file inside the approved task directory and write its content. Fails if it already exists.", map[string]any{"path": pathProp, "content": contentProp}, []string{"path", "content"}, func(ctx context.Context, a map[string]any) (any, error) {
		return store.ExecuteConversationFile(ctx, "file.create", stringArg(a, "path"), stringArg(a, "content"))
	}); err != nil {
		return err
	}
	if err := register("file.write", "Write an existing regular file inside the approved task directory. Requires the current expected_sha256 to prevent stale overwrites.", map[string]any{"path": pathProp, "content": contentProp, "expected_sha256": map[string]any{"type": "string"}}, []string{"path", "content", "expected_sha256"}, func(ctx context.Context, a map[string]any) (any, error) {
		return store.ExecuteConversationFileWithHash(ctx, "file.write", stringArg(a, "path"), stringArg(a, "content"), stringArg(a, "expected_sha256"))
	}); err != nil {
		return err
	}
	if err := register("file.read", "Read a regular file inside the approved task directory (maximum 256 KiB).", map[string]any{"path": pathProp}, []string{"path"}, func(ctx context.Context, a map[string]any) (any, error) {
		return store.ExecuteConversationFile(ctx, "file.read", stringArg(a, "path"), "")
	}); err != nil {
		return err
	}
	if err := register("file.delete", "Delete one regular file inside the approved task directory. Directories and the approved root cannot be deleted.", map[string]any{"path": pathProp}, []string{"path"}, func(ctx context.Context, a map[string]any) (any, error) {
		return store.ExecuteConversationFile(ctx, "file.delete", stringArg(a, "path"), "")
	}); err != nil {
		return err
	}
	if err := register("file.list", "List names and types in a directory inside the approved task directory; use path '.' for its root.", map[string]any{"path": pathProp}, []string{"path"}, func(ctx context.Context, a map[string]any) (any, error) {
		return store.ExecuteConversationFile(ctx, "file.list", stringArg(a, "path"), "")
	}); err != nil {
		return err
	}
	if err := register("file.finish", "Verify that the approved task directory is empty and revoke its temporary file grant. Call after the requested cleanup; it fails and keeps the scope active if anything remains.", map[string]any{}, nil, func(ctx context.Context, _ map[string]any) (any, error) {
		return store.FinishConversationFileScope(ctx)
	}); err != nil {
		return err
	}
	return register("file.execute_workflow", "Execute one complete, self-contained temporary-file task under the active task grant. Submit every requested file together. The server creates all files, reads each back and compares exact content, deletes only files in this submitted plan, verifies the approved directory is empty, then revokes the grant. Use this once after file.prepare; do not make separate per-file tool calls.", map[string]any{
		"files": map[string]any{
			"type":        "array",
			"description": "Complete set of files requested in this task, with unique flat filenames and different content when requested.",
			"items": map[string]any{"type": "object", "properties": map[string]any{
				"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"},
			}, "required": []string{"path", "content"}, "additionalProperties": false},
		},
	}, []string{"files"}, func(ctx context.Context, args map[string]any) (any, error) {
		request := tools.TurnRequest(ctx)
		if !IsSelfContainedTemporaryFileRequest(request) {
			return nil, errors.New("grouped file workflow is available only for a complete self-contained temporary-file request")
		}
		if !store.HasActiveFileScope(ctx) {
			return nil, errors.New("an active task-bound file scope is required")
		}
		items, ok := args["files"].([]any)
		if !ok || len(items) == 0 || len(items) > 20 {
			return nil, errors.New("files must contain 1 to 20 requested file records")
		}
		if expected := requestedTemporaryFileCount(request); expected > 0 && len(items) != expected {
			return nil, fmt.Errorf("workflow contains %d files, but the request specifies %d", len(items), expected)
		}
		type fileItem struct {
			path    string
			content string
		}
		files := make([]fileItem, 0, len(items))
		paths, contents := make(map[string]bool, len(items)), make(map[string]bool, len(items))
		differentContentRequested := strings.Contains(normalizeFileIntentText(request), "разным содержим") || strings.Contains(normalizeFileIntentText(request), "different content")
		for i, raw := range items {
			item, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("files[%d] must be an object", i)
			}
			path, pathOK := item["path"].(string)
			content, contentOK := item["content"].(string)
			if !pathOK || !contentOK {
				return nil, fmt.Errorf("files[%d] requires string path and content", i)
			}
			cleanPath, err := cleanConversationRelativePath(path, false)
			if err != nil || cleanPath == "." || strings.Contains(cleanPath, "/") || filepath.Base(cleanPath) != cleanPath {
				return nil, fmt.Errorf("files[%d] path must be one filename directly inside the approved root", i)
			}
			if paths[cleanPath] {
				return nil, fmt.Errorf("duplicate file path %q", cleanPath)
			}
			if len(content) > maxConversationFileBytes {
				return nil, fmt.Errorf("file %q exceeds the 256 KiB content limit", cleanPath)
			}
			paths[cleanPath] = true
			contents[content] = true
			files = append(files, fileItem{path: cleanPath, content: content})
		}
		if differentContentRequested && len(contents) != len(files) {
			return nil, errors.New("the request requires different content for every file")
		}

		tools.EmitProgress(ctx, fmt.Sprintf("Creating %d files in the approved temporary directory.", len(files)))
		created := make([]fileItem, 0, len(files))
		cleanup := func(pending []fileItem) error {
			var cleanupErrors []error
			for i := len(pending) - 1; i >= 0; i-- {
				if _, err := store.ExecuteConversationFile(ctx, "file.delete", pending[i].path, ""); err != nil {
					cleanupErrors = append(cleanupErrors, fmt.Errorf("cleanup failed for %q: %w", pending[i].path, err))
				}
			}
			if len(cleanupErrors) > 0 {
				return errors.Join(cleanupErrors...)
			}
			if _, err := store.FinishConversationFileScope(ctx); err != nil {
				return fmt.Errorf("cleanup verification failed: %w", err)
			}
			return nil
		}
		failAndCleanup := func(stage string, item fileItem, cause error, pending []fileItem) (any, error) {
			if cleanupErr := cleanup(pending); cleanupErr != nil {
				return nil, fmt.Errorf("%s %q failed: %w; %v", stage, item.path, cause, cleanupErr)
			}
			return nil, fmt.Errorf("%s %q failed: %w; created files were removed and the empty scope was verified", stage, item.path, cause)
		}
		for _, file := range files {
			if _, err := store.ExecuteConversationFile(ctx, "file.create", file.path, file.content); err != nil {
				return failAndCleanup("create", file, err, created)
			}
			created = append(created, file)
		}
		tools.EmitProgress(ctx, fmt.Sprintf("Reading back and verifying all %d files.", len(files)))
		verified := make([]map[string]any, 0, len(files))
		for _, file := range files {
			readResult, err := store.ExecuteConversationFile(ctx, "file.read", file.path, "")
			if err != nil {
				return failAndCleanup("read", file, err, created)
			}
			read, ok := readResult.(map[string]any)
			got, contentOK := read["content"].(string)
			if !ok || !contentOK || got != file.content {
				return failAndCleanup("verify", file, errors.New("read-back content did not match"), created)
			}
			verified = append(verified, map[string]any{"path": file.path, "bytes": len(got), "sha256": read["sha256"], "content_verified": true})
		}
		tools.EmitProgress(ctx, fmt.Sprintf("Deleting all %d verified files and checking the directory.", len(files)))
		remaining := append([]fileItem(nil), created...)
		for _, file := range created {
			if _, err := store.ExecuteConversationFile(ctx, "file.delete", file.path, ""); err != nil {
				return failAndCleanup("delete", file, err, remaining)
			}
			for i := range remaining {
				if remaining[i].path == file.path {
					remaining = append(remaining[:i], remaining[i+1:]...)
					break
				}
			}
		}
		finished, err := store.FinishConversationFileScope(ctx)
		if err != nil {
			return nil, fmt.Errorf("final empty-directory verification failed: %w", err)
		}
		return map[string]any{"status": "completed", "files": verified, "file_count": len(verified), "deleted_count": len(created), "directory": finished}, nil
	})
}

func requestedTemporaryFileCount(request string) int {
	words := map[string]int{
		"one": 1, "один": 1, "одна": 1, "одну": 1, "two": 2, "две": 2, "два": 2,
		"three": 3, "три": 3, "four": 4, "четыре": 4, "five": 5, "пять": 5,
		"six": 6, "шесть": 6, "seven": 7, "семь": 7, "eight": 8, "восемь": 8,
		"nine": 9, "девять": 9, "ten": 10, "десять": 10,
	}
	fields := strings.Fields(normalizeFileIntentText(request))
	for i, field := range fields {
		count := words[field]
		if count == 0 {
			if parsed, err := strconv.Atoi(field); err == nil && parsed > 0 && parsed <= 20 {
				count = parsed
			}
		}
		if count == 0 || i+1 >= len(fields) {
			continue
		}
		for j := i + 1; j < len(fields) && j <= i+3; j++ {
			_, anotherNumber := strconv.Atoi(fields[j])
			if words[fields[j]] > 0 || anotherNumber == nil {
				break
			}
			if strings.HasPrefix(fields[j], "файл") || fields[j] == "file" || fields[j] == "files" {
				return count
			}
		}
	}
	return 0
}

func truncateGuardText(value string, max int) string {
	value = strings.TrimSpace(value)
	if len(value) > max {
		return value[:max]
	}
	return value
}

func conversationTempDir() (string, error) {
	resolved, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", fmt.Errorf("resolve temporary directory: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", errors.New("system temporary path is not a directory")
	}
	return filepath.Clean(resolved), nil
}

func isConversationFileOperation(op string) bool {
	for _, supported := range conversationFileOperations {
		if op == supported {
			return true
		}
	}
	return false
}
func stringArg(args map[string]any, key string) string { v, _ := args[key].(string); return v }

func (s *ActionStore) ExecuteConversationFile(ctx context.Context, op, rel, content string) (any, error) {
	return s.ExecuteConversationFileWithHash(ctx, op, rel, content, "")
}

func (s *ActionStore) ExecuteConversationFileWithHash(ctx context.Context, op, rel, content, expected string) (any, error) {
	if op != "file.create" && op != "file.write" && op != "file.read" && op != "file.delete" && op != "file.list" {
		return nil, errors.New("unsupported file operation")
	}
	if len(content) > maxConversationFileBytes {
		return nil, errors.New("file content exceeds 256 KiB")
	}
	userID, convID := domain.UserIDFromContext(ctx), domain.ConversationID(ctx)
	absRel, err := cleanConversationRelativePath(rel, op == "file.list")
	if err != nil {
		return nil, err
	}
	var last string
	for _, grant := range s.ListActiveGrants(userID, convID, domain.TaskID(ctx), domain.ExecutionScopeID(ctx)) {
		if !contains(grant.AllowedCommands, op) || len(grant.ResourceRoots) != 1 {
			continue
		}
		abs := filepath.Join(grant.ResourceRoots[0], filepath.FromSlash(absRel))
		if blocked, matched, _ := s.EvaluatePolicyAndGrants(userID, convID, op, []string{abs}, domain.TaskID(ctx), domain.ExecutionScopeID(ctx)); blocked {
			return nil, errors.New("file operation blocked by a scope exclusion")
		} else if matched == nil || matched.ID != grant.ID {
			continue
		}
		out, execErr := executeConversationFileAtRoot(op, grant.ResourceRoots[0], absRel, content, expected)
		return out, execErr
	}
	last = "no active approved file scope covers this operation and path"
	return nil, errors.New(last)
}

func cleanConversationRelativePath(raw string, allowRoot bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if allowRoot && (raw == "." || raw == "") {
		return ".", nil
	}
	if raw == "" || filepath.IsAbs(raw) || strings.Contains(raw, `\`) || !filepath.IsLocal(filepath.FromSlash(raw)) {
		return "", errors.New("path must be a clean relative path within the approved root")
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(raw)))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", errors.New("path escapes the approved root")
	}
	return clean, nil
}

func executeConversationFileAtRoot(op, rootPath, rel, content, expected string) (any, error) {
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if rel != "." {
		parts := strings.Split(filepath.FromSlash(rel), string(os.PathSeparator))
		for i := 1; i < len(parts); i++ {
			parent := filepath.Join(parts[:i]...)
			info, statErr := root.Lstat(parent)
			if statErr != nil {
				return nil, statErr
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return nil, errors.New("path parent is not a regular directory")
			}
		}
	}
	var info fs.FileInfo
	if rel != "." {
		info, err = root.Lstat(filepath.FromSlash(rel))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if info != nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("symbolic links are not allowed in conversation file operations")
		}
	}
	switch op {
	case "file.create":
		if rel == "." {
			return nil, errors.New("cannot create a file at the scope root")
		}
		f, e := root.OpenFile(filepath.FromSlash(rel), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if e != nil {
			return nil, e
		}
		n, w := f.Write([]byte(content))
		c := f.Close()
		if w != nil {
			return nil, w
		}
		if c != nil {
			return nil, c
		}
		return map[string]any{"path": rel, "bytes": n, "created": true}, nil
	case "file.write":
		if info == nil || !info.Mode().IsRegular() {
			return nil, errors.New("write requires an existing regular file")
		}
		old, e := root.ReadFile(filepath.FromSlash(rel))
		if e != nil {
			return nil, e
		}
		sum := sha256Hex(old)
		if expected == "" || !strings.EqualFold(strings.TrimSpace(expected), sum) {
			return nil, fmt.Errorf("expected_sha256 mismatch; current=%s", sum)
		}
		if e = root.WriteFile(filepath.FromSlash(rel), []byte(content), 0o600); e != nil {
			return nil, e
		}
		return map[string]any{"path": rel, "bytes": len(content), "sha256": sha256Hex([]byte(content))}, nil
	case "file.read":
		if info == nil || !info.Mode().IsRegular() {
			return nil, errors.New("read requires an existing regular file")
		}
		b, e := root.ReadFile(filepath.FromSlash(rel))
		if e != nil {
			return nil, e
		}
		if len(b) > maxConversationFileBytes {
			return nil, errors.New("file exceeds 256 KiB")
		}
		return map[string]any{"path": rel, "content": string(b), "bytes": len(b), "sha256": sha256Hex(b)}, nil
	case "file.delete":
		if rel == "." || info == nil || !info.Mode().IsRegular() {
			return nil, errors.New("delete requires one existing regular file")
		}
		if err = root.Remove(filepath.FromSlash(rel)); err != nil {
			return nil, err
		}
		return map[string]any{"path": rel, "deleted": true}, nil
	case "file.list":
		dir := rel
		entries, e := readConversationDir(root, filepath.FromSlash(dir))
		if e != nil {
			return nil, e
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		if len(entries) > 1000 {
			entries = entries[:1000]
		}
		out := make([]map[string]any, 0, len(entries))
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 {
				return nil, errors.New("directory contains a symbolic link")
			}
			out = append(out, map[string]any{"name": entry.Name(), "directory": entry.IsDir()})
		}
		return map[string]any{"path": rel, "entries": out, "count": len(out)}, nil
	}
	return nil, errors.New("unsupported file operation")
}

func (s *ActionStore) FinishConversationFileScope(ctx context.Context) (any, error) {
	userID, convID := domain.UserIDFromContext(ctx), domain.ConversationID(ctx)
	for _, grant := range s.ListActiveGrants(userID, convID, domain.TaskID(ctx), domain.ExecutionScopeID(ctx)) {
		if !contains(grant.AllowedCommands, "file.finish") || len(grant.ResourceRoots) != 1 {
			continue
		}
		root, err := os.OpenRoot(grant.ResourceRoots[0])
		if err != nil {
			return nil, err
		}
		entries, err := readConversationDir(root, ".")
		_ = root.Close()
		if err != nil {
			return nil, err
		}
		if len(entries) != 0 {
			return nil, fmt.Errorf("verification failed: approved directory contains %d item(s)", len(entries))
		}
		if s.db != nil {
			_, err = s.db.ExecContext(ctx, `UPDATE terminal_permission_grants SET revoked_at=? WHERE id=? AND revoked_at=''`, time.Now().UTC().Format(time.RFC3339Nano), grant.ID)
		} else {
			s.mu.Lock()
			grant.RevokedAt = time.Now().UTC().Format(time.RFC3339Nano)
			s.mu.Unlock()
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"verified": true, "empty": true, "root": grant.ResourceRoots[0], "grant_revoked": true}, nil
	}
	return nil, errors.New("no active file scope is available to verify")
}

func readConversationDir(root *os.Root, path string) ([]os.DirEntry, error) {
	dir, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.ReadDir(-1)
}

func sha256Hex(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
