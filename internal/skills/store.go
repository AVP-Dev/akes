package skills

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

// Skill represents a versioned, user-isolated procedural skill (how-to guide).
type Skill struct {
	ID          string `json:"id"`
	UserID      string `json:"user_id"`
	ProjectID   string `json:"project_id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
	Version     int    `json:"version"`
	Source      string `json:"source"`
	Status      string `json:"status"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// Revision records an immutable snapshot of a skill at a specific version.
type Revision struct {
	ID          string `json:"id"`
	SkillID     string `json:"skill_id"`
	Version     int    `json:"version"`
	Description string `json:"description"`
	Content     string `json:"content"`
	ChangeNote  string `json:"change_note"`
	CreatedAt   string `json:"created_at"`
}

// SaveInput defines parameters for creating or updating a skill.
type SaveInput struct {
	ProjectID   string
	Name        string
	Description string
	Content     string
	Source      string
	ChangeNote  string
}

// Store persists user-isolated versioned skills in SQLite.
type Store struct {
	store *storage.Store
}

// NewStore creates a new skills Store.
func NewStore(store *storage.Store) *Store {
	return &Store{store: store}
}

// Save creates a new skill or updates an existing one, incrementing its version and recording a revision.
func (s *Store) Save(ctx context.Context, in SaveInput) (Skill, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return Skill{}, errors.New("authenticated user_id required")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return Skill{}, errors.New("skill name is required")
	}
	desc := strings.TrimSpace(in.Description)
	if desc == "" {
		return Skill{}, errors.New("skill description is required")
	}
	content := strings.TrimSpace(in.Content)
	if content == "" {
		return Skill{}, errors.New("skill content is required")
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "agent"
	}
	projID := strings.TrimSpace(in.ProjectID)
	now := time.Now().UTC().Format(time.RFC3339Nano)

	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return Skill{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var existing Skill
	err = tx.QueryRowContext(ctx, `
		SELECT id, user_id, project_id, name, description, content, version, source, status, created_at, updated_at
		FROM skills
		WHERE user_id = ? AND project_id = ? AND name = ?`,
		userID, projID, name,
	).Scan(&existing.ID, &existing.UserID, &existing.ProjectID, &existing.Name, &existing.Description,
		&existing.Content, &existing.Version, &existing.Source, &existing.Status, &existing.CreatedAt, &existing.UpdatedAt)

	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Skill{}, err
	}

	var out Skill
	if errors.Is(err, sql.ErrNoRows) {
		out = Skill{
			ID:          domain.NewID("skl"),
			UserID:      userID,
			ProjectID:   projID,
			Name:        name,
			Description: desc,
			Content:     content,
			Version:     1,
			Source:      source,
			Status:      "active",
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO skills(id, user_id, project_id, name, description, content, version, source, status, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			out.ID, out.UserID, out.ProjectID, out.Name, out.Description, out.Content, out.Version, out.Source, out.Status, out.CreatedAt, out.UpdatedAt,
		); err != nil {
			return Skill{}, err
		}
	} else {
		out = existing
		out.Description = desc
		out.Content = content
		out.Version = existing.Version + 1
		out.Status = "active"
		out.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE skills SET description = ?, content = ?, version = ?, status = 'active', updated_at = ?
			WHERE id = ? AND user_id = ?`,
			out.Description, out.Content, out.Version, out.UpdatedAt, out.ID, userID,
		); err != nil {
			return Skill{}, err
		}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO skill_revisions(id, skill_id, user_id, version, description, content, change_note, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		domain.NewID("skrev"), out.ID, userID, out.Version, out.Description, out.Content, strings.TrimSpace(in.ChangeNote), now,
	); err != nil {
		return Skill{}, err
	}

	if err := tx.Commit(); err != nil {
		return Skill{}, err
	}
	return out, nil
}

// Get returns a single active skill by ID or name, scoped to the current user.
func (s *Store) Get(ctx context.Context, idOrName, projectID string) (Skill, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return Skill{}, errors.New("authenticated user_id required")
	}
	key := strings.TrimSpace(idOrName)
	var out Skill
	err := s.store.DB().QueryRowContext(ctx, `
		SELECT id, user_id, project_id, name, description, content, version, source, status, created_at, updated_at
		FROM skills
		WHERE user_id = ? AND status = 'active' AND (id = ? OR (name = ? AND (project_id = ? OR project_id = '')))
		ORDER BY CASE WHEN project_id = ? THEN 0 ELSE 1 END LIMIT 1`,
		userID, key, key, strings.TrimSpace(projectID), strings.TrimSpace(projectID),
	).Scan(&out.ID, &out.UserID, &out.ProjectID, &out.Name, &out.Description,
		&out.Content, &out.Version, &out.Source, &out.Status, &out.CreatedAt, &out.UpdatedAt)
	if err != nil {
		return Skill{}, err
	}
	return out, nil
}

// List returns active skills for the current user (optionally filtered by projectID, including global skills).
func (s *Store) List(ctx context.Context, projectID string, limit int) ([]Skill, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return nil, errors.New("authenticated user_id required")
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	proj := strings.TrimSpace(projectID)
	var rows *sql.Rows
	var err error
	if proj != "" {
		rows, err = s.store.DB().QueryContext(ctx, `
			SELECT id, user_id, project_id, name, description, content, version, source, status, created_at, updated_at
			FROM skills
			WHERE user_id = ? AND status = 'active' AND (project_id = ? OR project_id = '')
			ORDER BY updated_at DESC LIMIT ?`, userID, proj, limit)
	} else {
		rows, err = s.store.DB().QueryContext(ctx, `
			SELECT id, user_id, project_id, name, description, content, version, source, status, created_at, updated_at
			FROM skills
			WHERE user_id = ? AND status = 'active'
			ORDER BY updated_at DESC LIMIT ?`, userID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Skill
	for rows.Next() {
		var sk Skill
		if err := rows.Scan(&sk.ID, &sk.UserID, &sk.ProjectID, &sk.Name, &sk.Description,
			&sk.Content, &sk.Version, &sk.Source, &sk.Status, &sk.CreatedAt, &sk.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, sk)
	}
	return out, rows.Err()
}

// Archive marks a skill as archived for the current user.
func (s *Store) Archive(ctx context.Context, idOrName string) error {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return errors.New("authenticated user_id required")
	}
	res, err := s.store.DB().ExecContext(ctx, `
		UPDATE skills SET status = 'archived', updated_at = ?
		WHERE user_id = ? AND (id = ? OR name = ?)`,
		time.Now().UTC().Format(time.RFC3339Nano), userID, strings.TrimSpace(idOrName), strings.TrimSpace(idOrName),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ListRevisions returns version history for a skill owned by the current user.
func (s *Store) ListRevisions(ctx context.Context, skillID string) ([]Revision, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return nil, errors.New("authenticated user_id required")
	}
	rows, err := s.store.DB().QueryContext(ctx, `
		SELECT id, skill_id, version, description, content, change_note, created_at
		FROM skill_revisions
		WHERE skill_id = ? AND user_id = ?
		ORDER BY version DESC LIMIT 50`, skillID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Revision
	for rows.Next() {
		var r Revision
		if err := rows.Scan(&r.ID, &r.SkillID, &r.Version, &r.Description, &r.Content, &r.ChangeNote, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FormatIndexForPrompt builds a compact index of available skills for the system prompt.
// The index is sorted by name: the block is part of the byte-stable prompt
// core, so its ordering must not depend on update recency or query timing,
// otherwise provider prefix caching breaks on every step.
func (s *Store) FormatIndexForPrompt(ctx context.Context, projectID string, limit int) (string, error) {
	list, err := s.List(ctx, projectID, limit)
	if err != nil || len(list) == 0 {
		return "", err
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Name != list[j].Name {
			return list[i].Name < list[j].Name
		}
		return list[i].Version < list[j].Version
	})
	var sb strings.Builder
	for _, sk := range list {
		fmt.Fprintf(&sb, "- %s (v%d): %s\n", sk.Name, sk.Version, sk.Description)
	}
	return sb.String(), nil
}
