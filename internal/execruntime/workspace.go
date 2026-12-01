package execruntime

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/attachments"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

const (
	defaultReadLineLimit = 500
	maxReadLineLimit     = 2000
	maxReadResponseBytes = 256 * 1024
	maxWorkspaceListRows = 500
)

// WorkspaceManager manages isolated execution workspaces, file operations, and lifecycle cleanup.
type WorkspaceManager struct {
	store             *storage.Store
	workspacesDir     string
	projects          *projects.Service
	attachments       *attachments.Store
	maxWorkspaceBytes int64
	tempTTL           time.Duration
	storageQuotaFn    func(ctx context.Context, userID string) error
	mu                sync.Mutex
}

// WorkspaceManagerConfig configures WorkspaceManager behavior.
type WorkspaceManagerConfig struct {
	Store             *storage.Store
	WorkspacesDir     string
	Projects          *projects.Service
	Attachments       *attachments.Store
	MaxWorkspaceBytes int64
	TemporaryTTL      time.Duration
	StorageQuotaCheck func(ctx context.Context, userID string) error
}

// NewWorkspaceManager constructs a WorkspaceManager.
func NewWorkspaceManager(cfg WorkspaceManagerConfig) (*WorkspaceManager, error) {
	if cfg.Store == nil {
		return nil, errors.New("storage store is required")
	}
	if strings.TrimSpace(cfg.WorkspacesDir) == "" {
		return nil, errors.New("workspaces directory is required")
	}
	absWS, err := filepath.Abs(cfg.WorkspacesDir)
	if err != nil {
		return nil, fmt.Errorf("resolve workspaces dir: %w", err)
	}
	if err := os.MkdirAll(absWS, 0o750); err != nil {
		return nil, fmt.Errorf("create workspaces dir: %w", err)
	}
	if realWS, err := filepath.EvalSymlinks(absWS); err == nil {
		absWS = realWS
	}
	for _, sub := range []string{"temporary", "conversations", "projects"} {
		if err := os.MkdirAll(filepath.Join(absWS, sub), 0o750); err != nil {
			return nil, fmt.Errorf("create workspace category dir %s: %w", sub, err)
		}
	}
	maxBytes := cfg.MaxWorkspaceBytes
	if maxBytes <= 0 {
		maxBytes = 100 * 1024 * 1024
	}
	ttl := cfg.TemporaryTTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return &WorkspaceManager{
		store:             cfg.Store,
		workspacesDir:     absWS,
		projects:          cfg.Projects,
		attachments:       cfg.Attachments,
		maxWorkspaceBytes: maxBytes,
		tempTTL:           ttl,
		storageQuotaFn:    cfg.StorageQuotaCheck,
	}, nil
}

// CreateWorkspace creates or reuses an authorized workspace of the given type.
func (m *WorkspaceManager) CreateWorkspace(ctx context.Context, wsType WorkspaceType, conversationID, projectID string) (Workspace, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return Workspace{}, errors.New("authenticated user required")
	}
	convID := strings.TrimSpace(conversationID)
	if convID == "" {
		convID = domain.ConversationID(ctx)
	}
	projID := strings.TrimSpace(projectID)

	switch wsType {
	case WorkspaceTemporary, WorkspaceConversation, WorkspaceProject:
	default:
		return Workspace{}, fmt.Errorf("%w: %q (must be temporary, conversation, or project)", ErrInvalidWorkspaceType, wsType)
	}

	if convID != "" {
		var owner string
		err := m.store.DB().QueryRowContext(ctx, `SELECT user_id FROM conversations WHERE id = ?`, convID).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != userID) {
			return Workspace{}, errors.New("conversation not found or access denied")
		}
		if err != nil {
			return Workspace{}, err
		}
	}

	if wsType == WorkspaceConversation && convID == "" {
		return Workspace{}, errors.New("conversation_id is required for conversation workspace")
	}

	if wsType == WorkspaceProject {
		if projID == "" {
			return Workspace{}, errors.New("project_id is required for project workspace")
		}
		if m.projects == nil {
			return Workspace{}, errors.New("project service unavailable")
		}
		proj, err := m.projects.Get(ctx, projID)
		if err != nil {
			return Workspace{}, fmt.Errorf("project access denied: %w", err)
		}
		if strings.TrimSpace(proj.LocalPath) != "" {
			if _, err := m.projects.ValidateUserLocalPath(ctx, proj.LocalPath); err != nil {
				return Workspace{}, fmt.Errorf("project boundary check failed: %w", err)
			}
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Reuse active conversation or project workspace for the same owner.
	if wsType == WorkspaceConversation {
		if existing, ok := m.findActiveByScope(ctx, userID, WorkspaceConversation, convID, ""); ok {
			if staged, sErr := m.stageConversationAttachmentsLocked(ctx, existing, convID); sErr == nil && len(staged) > 0 {
				existing.StagedFiles = staged
			}
			return existing, nil
		}
	} else if wsType == WorkspaceProject {
		if existing, ok := m.findActiveByScope(ctx, userID, WorkspaceProject, "", projID); ok {
			return existing, nil
		}
	}

	if m.storageQuotaFn != nil {
		if err := m.storageQuotaFn(ctx, userID); err != nil {
			return Workspace{}, err
		}
	}

	id := domain.NewID("ws")
	categoryDir := "temporary"
	if wsType == WorkspaceConversation {
		categoryDir = "conversations"
	} else if wsType == WorkspaceProject {
		categoryDir = "projects"
	}
	userDir := filepath.Join(m.workspacesDir, categoryDir, sanitizePathSegment(userID))
	if err := os.MkdirAll(userDir, 0o750); err != nil {
		return Workspace{}, fmt.Errorf("create user workspace root: %w", err)
	}
	rootPath := filepath.Join(userDir, id)
	if err := os.MkdirAll(rootPath, 0o750); err != nil {
		return Workspace{}, fmt.Errorf("create workspace dir: %w", err)
	}

	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	expiresAt := ""
	if wsType == WorkspaceTemporary {
		expiresAt = now.Add(m.tempTTL).Format(time.RFC3339Nano)
	}

	ws := Workspace{
		ID:             id,
		UserID:         userID,
		Type:           wsType,
		Status:         WorkspaceActive,
		ConversationID: convID,
		ProjectID:      projID,
		RootPath:       rootPath,
		SizeBytes:      0,
		CreatedAt:      nowStr,
		UpdatedAt:      nowStr,
		ExpiresAt:      expiresAt,
	}

	_, err := m.store.DB().ExecContext(ctx, `
		INSERT INTO exec_workspaces(id, user_id, type, status, conversation_id, project_id, root_path, size_bytes, created_at, updated_at, expires_at, deleted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
		ws.ID, ws.UserID, string(ws.Type), string(ws.Status), ws.ConversationID, ws.ProjectID, ws.RootPath, ws.SizeBytes, ws.CreatedAt, ws.UpdatedAt, ws.ExpiresAt,
	)
	if err != nil {
		_ = os.RemoveAll(rootPath)
		return Workspace{}, fmt.Errorf("persist workspace: %w", err)
	}

	if convID != "" && (wsType == WorkspaceTemporary || wsType == WorkspaceConversation) {
		if staged, sErr := m.stageConversationAttachmentsLocked(ctx, ws, convID); sErr == nil && len(staged) > 0 {
			ws.StagedFiles = staged
			ws.SizeBytes = m.recomputeSize(ctx, ws)
		}
	}

	m.store.RecordAudit(ctx, "execruntime", "workspace_create", userID, "workspace", ws.ID, "ok", map[string]any{
		"type":            ws.Type,
		"conversation_id": ws.ConversationID,
		"project_id":      ws.ProjectID,
	})
	return ws, nil
}

func (m *WorkspaceManager) findActiveByScope(ctx context.Context, userID string, wsType WorkspaceType, convID, projID string) (Workspace, bool) {
	var row *sql.Row
	switch wsType {
	case WorkspaceConversation:
		row = m.store.DB().QueryRowContext(ctx, `
			SELECT id, user_id, type, status, conversation_id, project_id, root_path, size_bytes, created_at, updated_at, expires_at
			FROM exec_workspaces
			WHERE user_id = ? AND type = 'conversation' AND conversation_id = ? AND status = 'active'
			ORDER BY created_at DESC LIMIT 1`, userID, convID)
	case WorkspaceProject:
		row = m.store.DB().QueryRowContext(ctx, `
			SELECT id, user_id, type, status, conversation_id, project_id, root_path, size_bytes, created_at, updated_at, expires_at
			FROM exec_workspaces
			WHERE user_id = ? AND type = 'project' AND project_id = ? AND status = 'active'
			ORDER BY created_at DESC LIMIT 1`, userID, projID)
	default:
		return Workspace{}, false
	}
	var ws Workspace
	if err := row.Scan(&ws.ID, &ws.UserID, &ws.Type, &ws.Status, &ws.ConversationID, &ws.ProjectID, &ws.RootPath, &ws.SizeBytes, &ws.CreatedAt, &ws.UpdatedAt, &ws.ExpiresAt); err != nil {
		return Workspace{}, false
	}
	if _, err := os.Stat(ws.RootPath); err != nil {
		return Workspace{}, false
	}
	return ws, true
}

// GetWorkspace fetches an owned workspace by ID and validates its status and boundary.
func (m *WorkspaceManager) GetWorkspace(ctx context.Context, wsID string) (Workspace, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return Workspace{}, errors.New("authenticated user required")
	}
	wsID = strings.TrimSpace(wsID)
	if wsID == "" {
		return Workspace{}, ErrWorkspaceNotFound
	}
	var ws Workspace
	err := m.store.DB().QueryRowContext(ctx, `
		SELECT id, user_id, type, status, conversation_id, project_id, root_path, size_bytes, created_at, updated_at, expires_at
		FROM exec_workspaces WHERE id = ? AND user_id = ?`, wsID, userID,
	).Scan(&ws.ID, &ws.UserID, &ws.Type, &ws.Status, &ws.ConversationID, &ws.ProjectID, &ws.RootPath, &ws.SizeBytes, &ws.CreatedAt, &ws.UpdatedAt, &ws.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, ErrWorkspaceNotFound
	}
	if err != nil {
		return Workspace{}, err
	}
	if ws.Status != WorkspaceActive {
		return Workspace{}, ErrWorkspaceInactive
	}
	if ws.Type == WorkspaceTemporary && ws.ExpiresAt != "" {
		if exp, parseErr := time.Parse(time.RFC3339Nano, ws.ExpiresAt); parseErr == nil && time.Now().UTC().After(exp) {
			return Workspace{}, ErrWorkspaceInactive
		}
	}
	if !m.isWithinManagedDir(ws.RootPath, ws.Type) {
		return Workspace{}, security.ErrPathTraversal
	}
	if ws.Type == WorkspaceProject && m.projects != nil && ws.ProjectID != "" {
		if _, err := m.projects.Get(ctx, ws.ProjectID); err != nil {
			return Workspace{}, fmt.Errorf("project authorization failed: %w", err)
		}
	}
	if err := os.MkdirAll(ws.RootPath, 0o750); err != nil {
		return Workspace{}, err
	}
	return ws, nil
}

// ReadResult holds paginated file contents read from an authorized workspace.
type ReadResult struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	TotalLines int    `json:"total_lines"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	SizeBytes  int64  `json:"size_bytes"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// ReadFile safely reads a regular file inside an authorized workspace using os.Root.
func (m *WorkspaceManager) ReadFile(ctx context.Context, wsID, relPath string, offset, limit int) (ReadResult, error) {
	ws, err := m.GetWorkspace(ctx, wsID)
	if err != nil {
		return ReadResult{}, err
	}
	cleanRel, err := validateWorkspaceRelPath(ws.RootPath, relPath)
	if err != nil {
		return ReadResult{}, err
	}
	root, err := openRootNoFollow(ws.RootPath)
	if err != nil {
		return ReadResult{}, err
	}
	defer root.Close()

	info, err := root.Lstat(cleanRel)
	if err != nil {
		return ReadResult{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return ReadResult{}, security.ErrPathTraversal
	}
	if info.IsDir() {
		return ReadResult{}, errors.New("path is a directory; use workspace_list")
	}

	f, err := root.Open(cleanRel)
	if err != nil {
		return ReadResult{}, err
	}
	defer f.Close()

	if offset <= 0 {
		offset = 1
	}
	if limit <= 0 {
		limit = defaultReadLineLimit
	}
	if limit > maxReadLineLimit {
		limit = maxReadLineLimit
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var lines []string
	totalLines := 0
	totalBytes := 0
	truncated := false
	endLine := offset - 1

	for scanner.Scan() {
		totalLines++
		if totalLines < offset {
			continue
		}
		if len(lines) >= limit {
			truncated = true
			continue
		}
		line := scanner.Text()
		if totalBytes+len(line)+1 > maxReadResponseBytes {
			truncated = true
			continue
		}
		lines = append(lines, line)
		totalBytes += len(line) + 1
		endLine = totalLines
	}
	if err := scanner.Err(); err != nil {
		return ReadResult{}, fmt.Errorf("read file: %w", err)
	}
	if totalLines < offset {
		endLine = totalLines
	}
	return ReadResult{
		Path:       filepath.ToSlash(cleanRel),
		Content:    strings.Join(lines, "\n"),
		TotalLines: totalLines,
		StartLine:  offset,
		EndLine:    endLine,
		SizeBytes:  info.Size(),
		Truncated:  truncated,
	}, nil
}

// WriteResult summarizes a file write inside a workspace.
type WriteResult struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
}

// WriteFile safely creates or updates a file inside an authorized workspace.
func (m *WorkspaceManager) WriteFile(ctx context.Context, wsID, relPath, content, encoding string) (WriteResult, error) {
	ws, err := m.GetWorkspace(ctx, wsID)
	if err != nil {
		return WriteResult{}, err
	}
	cleanRel, err := validateWorkspaceRelPath(ws.RootPath, relPath)
	if err != nil {
		return WriteResult{}, err
	}

	var data []byte
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "", "utf-8", "utf8", "text":
		data = []byte(content)
	case "base64":
		decoded, decErr := base64.StdEncoding.DecodeString(content)
		if decErr != nil {
			return WriteResult{}, fmt.Errorf("invalid base64 content: %w", decErr)
		}
		data = decoded
	default:
		return WriteResult{}, fmt.Errorf("unsupported encoding %q (supported: utf-8, base64)", encoding)
	}

	if m.storageQuotaFn != nil {
		if err := m.storageQuotaFn(ctx, ws.UserID); err != nil {
			return WriteResult{}, err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	root, err := openRootNoFollow(ws.RootPath)
	if err != nil {
		return WriteResult{}, err
	}
	defer root.Close()

	// Reject overwriting a symlink if target already exists.
	var existingSize int64
	if info, stErr := root.Lstat(cleanRel); stErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return WriteResult{}, security.ErrPathTraversal
		}
		if info.IsDir() {
			return WriteResult{}, errors.New("target path is an existing directory")
		}
		existingSize = info.Size()
	} else if !errors.Is(stErr, os.ErrNotExist) {
		return WriteResult{}, stErr
	}

	curSize := storage.DirSize(ws.RootPath)
	projected := curSize - existingSize + int64(len(data))
	if projected > m.maxWorkspaceBytes {
		return WriteResult{}, fmt.Errorf("%w: %d bytes exceeds limit of %d bytes", ErrWorkspaceSizeLimit, projected, m.maxWorkspaceBytes)
	}

	parentDir := filepath.Dir(cleanRel)
	if parentDir != "." && parentDir != "" {
		if err := root.MkdirAll(parentDir, 0o750); err != nil {
			return WriteResult{}, fmt.Errorf("create parent directories: %w", err)
		}
	}

	f, err := root.OpenFile(cleanRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return WriteResult{}, fmt.Errorf("open file for write: %w", err)
	}
	n, wErr := f.Write(data)
	cErr := f.Close()
	if wErr != nil {
		return WriteResult{}, wErr
	}
	if cErr != nil {
		return WriteResult{}, cErr
	}
	if n != len(data) {
		return WriteResult{}, io.ErrShortWrite
	}

	newSize := m.recomputeSize(ctx, ws)
	m.store.RecordAudit(ctx, "execruntime", "file_write", ws.UserID, "workspace", ws.ID, "ok", map[string]any{
		"path":       filepath.ToSlash(cleanRel),
		"size_bytes": len(data),
		"ws_bytes":   newSize,
	})
	return WriteResult{
		Path:      filepath.ToSlash(cleanRel),
		SizeBytes: int64(len(data)),
	}, nil
}

// ListFiles lists entries inside an authorized workspace without following symlinks outside the root.
func (m *WorkspaceManager) ListFiles(ctx context.Context, wsID, relPath string, recursive bool) ([]FileEntry, error) {
	ws, err := m.GetWorkspace(ctx, wsID)
	if err != nil {
		return nil, err
	}
	cleanRel := "."
	trimmed := strings.TrimSpace(relPath)
	if trimmed != "" && trimmed != "." {
		cleanRel, err = validateWorkspaceRelPath(ws.RootPath, trimmed)
		if err != nil {
			return nil, err
		}
	}

	root, err := openRootNoFollow(ws.RootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	info, err := root.Lstat(cleanRel)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, security.ErrPathTraversal
	}
	if !info.IsDir() {
		return []FileEntry{{
			Path:      filepath.ToSlash(cleanRel),
			IsDir:     false,
			SizeBytes: info.Size(),
			ModTime:   info.ModTime().UTC().Format(time.RFC3339),
		}}, nil
	}

	var entries []FileEntry
	var walkErr error
	if recursive {
		walkErr = fs.WalkDir(root.FS(), cleanRel, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if p == cleanRel {
				return nil
			}
			base := filepath.Base(p)
			if strings.HasPrefix(base, ".akes_exec_") || strings.HasPrefix(base, "akes_exec_") {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if security.IsSensitivePath(p) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if len(entries) >= maxWorkspaceListRows {
				return fs.SkipAll
			}
			st, stErr := d.Info()
			if stErr != nil {
				return nil
			}
			entries = append(entries, FileEntry{
				Path:      filepath.ToSlash(p),
				IsDir:     d.IsDir(),
				SizeBytes: st.Size(),
				ModTime:   st.ModTime().UTC().Format(time.RFC3339),
			})
			return nil
		})
	} else {
		dirEntries, err := fs.ReadDir(root.FS(), cleanRel)
		if err != nil {
			return nil, err
		}
		for _, d := range dirEntries {
			name := d.Name()
			if strings.HasPrefix(name, ".akes_exec_") || strings.HasPrefix(name, "akes_exec_") || d.Type()&os.ModeSymlink != 0 {
				continue
			}
			fullRel := name
			if cleanRel != "." {
				fullRel = filepath.ToSlash(filepath.Join(cleanRel, name))
			}
			if security.IsSensitivePath(fullRel) {
				continue
			}
			if len(entries) >= maxWorkspaceListRows {
				break
			}
			st, stErr := d.Info()
			if stErr != nil {
				continue
			}
			entries = append(entries, FileEntry{
				Path:      fullRel,
				IsDir:     d.IsDir(),
				SizeBytes: st.Size(),
				ModTime:   st.ModTime().UTC().Format(time.RFC3339),
			})
		}
	}
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

// CleanupExpired removes expired temporary workspaces. Project and active conversation workspaces
// are never removed by temporary cleanup.
func (m *WorkspaceManager) CleanupExpired(ctx context.Context) (int, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rows, err := m.store.DB().QueryContext(ctx, `
		SELECT id, user_id, type, root_path
		FROM exec_workspaces
		WHERE status = 'active' AND type = 'temporary' AND expires_at != '' AND expires_at <= ?`, now)
	if err != nil {
		return 0, err
	}
	type target struct {
		id, userID, rootPath string
		wsType               WorkspaceType
	}
	var targets []target
	for rows.Next() {
		var t target
		if scanErr := rows.Scan(&t.id, &t.userID, &t.wsType, &t.rootPath); scanErr == nil {
			targets = append(targets, t)
		}
	}
	_ = rows.Close()

	cleaned := 0
	for _, t := range targets {
		if t.wsType != WorkspaceTemporary {
			continue
		}
		if !m.isWithinManagedDir(t.rootPath, WorkspaceTemporary) {
			continue
		}
		if err := os.RemoveAll(t.rootPath); err != nil {
			continue
		}
		if _, err := m.store.DB().ExecContext(ctx, `
			UPDATE exec_workspaces SET status = 'expired', size_bytes = 0, deleted_at = ?, updated_at = ?
			WHERE id = ? AND type = 'temporary'`, now, now, t.id); err == nil {
			cleaned++
			m.store.RecordAudit(ctx, "execruntime", "workspace_expired", "system", "workspace", t.id, "ok", nil)
		}
	}
	return cleaned, nil
}

// DeleteWorkspace removes a temporary or conversation workspace owned by the caller.
// Project workspaces cannot be deleted by automated cleanup.
func (m *WorkspaceManager) DeleteWorkspace(ctx context.Context, wsID string, allowProject bool) error {
	ws, err := m.GetWorkspace(ctx, wsID)
	if err != nil {
		return err
	}
	if ws.Type == WorkspaceProject && !allowProject {
		return errors.New("project workspaces are persistent and cannot be removed by temporary cleanup")
	}
	if !m.isWithinManagedDir(ws.RootPath, ws.Type) {
		return security.ErrPathTraversal
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := os.RemoveAll(ws.RootPath); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = m.store.DB().ExecContext(ctx, `
		UPDATE exec_workspaces SET status = 'deleted', size_bytes = 0, deleted_at = ?, updated_at = ?
		WHERE id = ? AND user_id = ?`, now, now, ws.ID, ws.UserID)
	if err == nil {
		m.store.RecordAudit(ctx, "execruntime", "workspace_delete", ws.UserID, "workspace", ws.ID, "ok", map[string]any{"type": ws.Type})
	}
	return err
}

// DeleteConversationWorkspaces deletes conversation and temporary workspaces bound to a deleted conversation.
func (m *WorkspaceManager) DeleteConversationWorkspaces(ctx context.Context, convID string) error {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" || strings.TrimSpace(convID) == "" {
		return nil
	}
	rows, err := m.store.DB().QueryContext(ctx, `
		SELECT id, type, root_path FROM exec_workspaces
		WHERE user_id = ? AND conversation_id = ? AND type IN ('temporary', 'conversation') AND status = 'active'`, userID, convID)
	if err != nil {
		return err
	}
	type item struct {
		id, rootPath string
		wsType       WorkspaceType
	}
	var items []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.wsType, &it.rootPath) == nil {
			items = append(items, it)
		}
	}
	_ = rows.Close()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, it := range items {
		if m.isWithinManagedDir(it.rootPath, it.wsType) {
			_ = os.RemoveAll(it.rootPath)
		}
		_, _ = m.store.DB().ExecContext(ctx, `
			UPDATE exec_workspaces SET status = 'deleted', size_bytes = 0, deleted_at = ?, updated_at = ?
			WHERE id = ? AND user_id = ?`, now, now, it.id, userID)
	}
	return nil
}

func (m *WorkspaceManager) stageConversationAttachmentsLocked(ctx context.Context, ws Workspace, convID string) ([]string, error) {
	if m.attachments == nil || convID == "" {
		return nil, nil
	}
	rows, err := m.store.DB().QueryContext(ctx, `
		SELECT DISTINCT a.value
		FROM messages m, json_each(m.attachment_ids_json) a
		JOIN conversations c ON c.id = m.conversation_id
		WHERE m.conversation_id = ? AND c.user_id = ?
		ORDER BY m.rowid ASC`, convID, ws.UserID)
	if err != nil {
		return nil, err
	}
	var attIDs []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && id != "" {
			attIDs = append(attIDs, id)
		}
	}
	_ = rows.Close()
	if len(attIDs) == 0 {
		return nil, nil
	}
	root, err := openRootNoFollow(ws.RootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := root.MkdirAll("inputs", 0o750); err != nil {
		return nil, err
	}
	curSize := storage.DirSize(ws.RootPath)
	var staged []string
	for _, attID := range attIDs {
		att, gErr := m.attachments.Get(ctx, attID)
		if gErr != nil {
			continue
		}
		raw, rErr := m.attachments.ReadOriginal(att)
		if rErr != nil {
			continue
		}
		rawSum := sha256.Sum256(raw)

		rel := filepath.Join("inputs", att.SafeName)
		if security.IsSensitivePath(rel) {
			continue
		}
		if _, stErr := root.Lstat(rel); stErr == nil {
			if existingBytes, exErr := root.ReadFile(rel); exErr == nil && sha256.Sum256(existingBytes) == rawSum {
				staged = append(staged, filepath.ToSlash(rel))
				continue
			}
			// Preserve both files when duplicate attachment filenames have different contents.
			disambiguated := sanitizePathSegment(att.ID) + "_" + att.SafeName
			rel = filepath.Join("inputs", disambiguated)
			if security.IsSensitivePath(rel) {
				continue
			}
			if _, stErr2 := root.Lstat(rel); stErr2 == nil {
				if existingBytes, exErr := root.ReadFile(rel); exErr == nil && sha256.Sum256(existingBytes) == rawSum {
					staged = append(staged, filepath.ToSlash(rel))
					continue
				}
			}
		}
		if curSize+int64(len(raw)) > m.maxWorkspaceBytes {
			continue
		}
		f, oErr := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
		if oErr != nil {
			continue
		}
		_, wErr := f.Write(raw)
		cErr := f.Close()
		if wErr == nil && cErr == nil {
			curSize += int64(len(raw))
			staged = append(staged, filepath.ToSlash(rel))
		}
	}
	return staged, nil
}

func (m *WorkspaceManager) recomputeSize(ctx context.Context, ws Workspace) int64 {
	sz := storage.DirSize(ws.RootPath)
	_, _ = m.store.DB().ExecContext(ctx, `UPDATE exec_workspaces SET size_bytes = ?, updated_at = ? WHERE id = ?`,
		sz, time.Now().UTC().Format(time.RFC3339Nano), ws.ID)
	return sz
}

func (m *WorkspaceManager) isWithinManagedDir(p string, wsType WorkspaceType) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	cat := ""
	switch wsType {
	case WorkspaceTemporary:
		cat = "temporary"
	case WorkspaceConversation:
		cat = "conversations"
	case WorkspaceProject:
		cat = "projects"
	default:
		return false
	}
	base := filepath.Join(m.workspacesDir, cat)
	absTarget, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	if realTarget, rErr := filepath.EvalSymlinks(absTarget); rErr == nil {
		absTarget = realTarget
	}
	rel, err := filepath.Rel(base, absTarget)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func validateWorkspaceRelPath(wsRoot, relPath string) (string, error) {
	relPath = strings.TrimSpace(relPath)
	if relPath == "" || strings.ContainsRune(relPath, 0) {
		return "", errors.New("file path is required")
	}
	if filepath.IsAbs(relPath) || strings.HasPrefix(relPath, "/") || strings.HasPrefix(relPath, `\`) {
		return "", security.ErrPathTraversal
	}
	cleaned := filepath.Clean(filepath.FromSlash(relPath))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", security.ErrPathTraversal
	}
	if security.IsSensitivePath(cleaned) {
		return "", ErrSensitiveAccess
	}
	for _, seg := range strings.Split(filepath.ToSlash(cleaned), "/") {
		if strings.HasPrefix(seg, "akes_exec_") || strings.HasPrefix(seg, ".akes_exec_") {
			return "", errors.New("reserved execution filename prefix: akes_exec_")
		}
	}
	if _, err := security.SafeJoin(wsRoot, cleaned); err != nil {
		return "", err
	}
	return cleaned, nil
}

func sanitizePathSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "user"
	}
	return b.String()
}

func openRootNoFollow(abs string) (*os.Root, error) {
	if !filepath.IsAbs(abs) {
		return nil, errors.New("root path is not absolute")
	}
	volume := filepath.VolumeName(abs)
	base := volume + string(os.PathSeparator)
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	current := base
	rest := strings.TrimPrefix(filepath.Clean(abs), base)
	for _, component := range strings.Split(rest, string(os.PathSeparator)) {
		if component == "" || component == "." {
			continue
		}
		next, openErr := root.OpenRoot(component)
		_ = root.Close()
		if openErr != nil {
			return nil, openErr
		}
		current = filepath.Join(current, component)
		pathInfo, pathErr := os.Lstat(current)
		rootInfo, rootErr := next.Stat(".")
		if pathErr != nil || rootErr != nil || pathInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(pathInfo, rootInfo) {
			_ = next.Close()
			return nil, errors.New("workspace root contains a symlink or changed while opening")
		}
		root = next
	}
	return root, nil
}
