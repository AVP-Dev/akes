package memory

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/AVP-Dev/akes/internal/config"
	contextbuilder "github.com/AVP-Dev/akes/internal/context"
	"github.com/AVP-Dev/akes/internal/decision"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/storage"
)

var (
	ErrNotFound         = errors.New("memory entry not found")
	ErrDeletedByUser    = errors.New("memory entry was deleted by user and cannot be auto-restored")
	nonAlnumCanonicalRe = regexp.MustCompile(`[^\p{L}\p{N}_-]+`)
	multiUnderscoreRe   = regexp.MustCompile(`_+`)
)

// Source tracks provenance for a memory entry.
type Source struct {
	ID         string `json:"id"`
	MemoryID   string `json:"memory_id"`
	SourceType string `json:"source_type"`
	SourceRef  string `json:"source_ref"`
	Excerpt    string `json:"excerpt"`
	CreatedAt  string `json:"created_at"`
}

// Entry represents a persistent memory record in SQLite.
type Entry struct {
	ID                       string              `json:"id"`
	Scope                    domain.MemoryScope  `json:"scope"`
	ProjectID                string              `json:"project_id,omitempty"`
	Category                 string              `json:"category"`
	CanonicalKey             string              `json:"canonical_key"`
	Title                    string              `json:"title"`
	Content                  string              `json:"content"`
	ContentHash              string              `json:"content_hash"`
	Status                   domain.MemoryStatus `json:"status"`
	Source                   string              `json:"source"`
	SourceReference          string              `json:"source_reference"`
	SupersedesID             string              `json:"supersedes_id,omitempty"`
	DeletedAt                string              `json:"deleted_at,omitempty"`
	CreatedAt                string              `json:"created_at"`
	UpdatedAt                string              `json:"updated_at"`
	LastAccessedAt           string              `json:"last_accessed_at"`
	IndependentConfirmations int                 `json:"independent_confirmations"`
	LastConfirmedAt          string              `json:"last_confirmed_at,omitempty"`
	Sources                  []Source            `json:"sources,omitempty"`
}

// SearchFilter filters memory queries.
type SearchFilter struct {
	Query           string
	ProjectID       string
	GlobalOnly      bool
	Scope           domain.MemoryScope
	Category        string
	Status          domain.MemoryStatus // defaults to "active" when empty and IncludeInactive == false
	IncludeInactive bool
	FromTime        string
	ToTime          string
	Limit           int
}

// SaveInput defines parameters for creating, deduplicating, or superseding a memory entry.
type SaveInput struct {
	Scope           domain.MemoryScope
	ProjectID       string
	Category        string
	CanonicalKey    string
	Title           string
	Content         string
	Status          domain.MemoryStatus
	Source          string // "user", "agent", "system"
	SourceReference string
	SourceExcerpt   string
	Supersede       bool
}

// Store manages long-term memory in SQLite with FTS5 search, deduplication, and superseding.
type Store struct {
	db         *storage.Store
	llmManager *llm.Manager
	decision   *decision.Service
}

// NewStore creates a memory store.
func NewStore(db *storage.Store, llmManager *llm.Manager) *Store {
	return &Store{db: db, llmManager: llmManager}
}

func (s *Store) SetDecisionService(service *decision.Service) { s.decision = service }

// ShouldProposeMemory is a first-pass filter only; it never activates or deletes a memory.
func (s *Store) ShouldProposeMemory(ctx context.Context, title, content string) (bool, bool, error) {
	if s.decision == nil || !s.decision.Enabled() {
		return true, true, nil
	}
	state := "Proposed title: " + strings.TrimSpace(title) + "\nProposed content: " + strings.TrimSpace(content)
	if len(state) > 5000 {
		state = state[:5000]
	}
	req, err := decision.RequestForProfile("memory_candidate", state, "memory")
	if err != nil {
		return true, true, err
	}
	results, err := s.decision.Decide(ctx, []decision.Request{req})
	if err != nil || len(results) != 1 {
		return true, true, err
	}
	result := results[0]
	if result.Uncertain || result.Status != "ok" {
		return true, true, nil
	}
	return result.Choice == "true", false, nil
}

// RelateCandidate uses existing FTS results as context for the Julia relation profile.
// The recommendation can suppress a duplicate proposal but never updates or deletes a fact.
func (s *Store) RelateCandidate(ctx context.Context, scope domain.MemoryScope, projectID, title, content string) (string, *Entry, bool, error) {
	if s.decision == nil || !s.decision.Enabled() {
		return "new", nil, true, nil
	}
	hits, err := s.Search(ctx, SearchFilter{Query: title + " " + content, ProjectID: projectID, Scope: scope, IncludeInactive: true, Limit: 5})
	if err != nil {
		return "new", nil, true, err
	}
	if len(hits) == 0 {
		return "new", nil, false, nil
	}
	var state strings.Builder
	fmt.Fprintf(&state, "New candidate: %s — %s\nPossible existing facts:", title, content)
	for _, hit := range hits {
		fmt.Fprintf(&state, "\n- %s: %s", hit.Title, hit.Content)
	}
	text := state.String()
	if len(text) > 5000 {
		text = text[:5000]
	}
	req, err := decision.RequestForProfile("memory_relation", text, "memory")
	if err != nil {
		return "new", nil, true, err
	}
	out, err := s.decision.Decide(ctx, []decision.Request{req})
	if err != nil || len(out) != 1 {
		return "new", nil, true, err
	}
	if out[0].Uncertain || out[0].Status != "ok" {
		return "new", nil, true, nil
	}
	var matched *Entry
	if len(hits) > 0 {
		matched = &hits[0]
	}
	return out[0].Choice, matched, false, nil
}

// NormalizeKey builds a deterministic canonical key preserving project/scope boundaries.
func NormalizeKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, " ", "_")
	s = strings.ReplaceAll(s, "-", "_")
	s = nonAlnumCanonicalRe.ReplaceAllString(s, "_")
	s = multiUnderscoreRe.ReplaceAllString(s, "_")
	s = strings.Trim(s, "_")
	if s == "" {
		return "entry"
	}
	if len(s) > 96 {
		s = s[:96]
	}
	return s
}

// ComputeContentHash computes SHA-256 over normalized title and content.
func ComputeContentHash(title, content string) string {
	norm := strings.ToLower(strings.Join(strings.Fields(title+" "+content), " "))
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])
}

// Save creates, deduplicates, updates, or supersedes a memory entry.
func (s *Store) Save(ctx context.Context, in SaveInput) (Entry, error) {
	if in.Scope == "" {
		in.Scope = domain.MemoryScopeProject
	}
	if in.Category == "" {
		in.Category = "general"
	}
	if in.Source == "" {
		in.Source = "user"
	}
	if in.Status == "" {
		if in.Source == "critic" || in.Source == "agent" {
			in.Status = domain.MemoryStatusCandidate
		} else {
			in.Status = domain.MemoryStatusActive
		}
	}
	in.Title = strings.TrimSpace(in.Title)
	in.Content = strings.TrimSpace(in.Content)
	if in.Title == "" || in.Content == "" {
		return Entry{}, errors.New("title and content are required")
	}
	keySource := in.CanonicalKey
	if keySource == "" {
		keySource = in.Title
	}
	canonicalKey := NormalizeKey(keySource)
	contentHash := ComputeContentHash(in.Title, in.Content)
	projID := strings.TrimSpace(in.ProjectID)
	now := time.Now().UTC().Format(time.RFC3339Nano)

	tx, err := s.db.DB().BeginTx(ctx, nil)
	if err != nil {
		return Entry{}, err
	}
	defer func() { _ = tx.Rollback() }()

	userID := domain.UserIDFromContext(ctx)

	// Prevent automatic re-creation of entries explicitly deleted by the user.
	if in.Source != "user" {
		var delCount int
		err = tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM memory_entries
			WHERE user_id = ? AND scope = ? AND COALESCE(project_id, '') = ? AND (canonical_key = ? OR content_hash = ?) AND deleted_at IS NOT NULL`,
			userID, string(in.Scope), projID, canonicalKey, contentHash,
		).Scan(&delCount)
		if err != nil {
			return Entry{}, err
		}
		if delCount > 0 {
			return Entry{}, ErrDeletedByUser
		}
	}

	// Check exact content hash duplicate within same user + scope + project.
	var existingID, existingStatus string
	err = tx.QueryRowContext(ctx, `
		SELECT id, status FROM memory_entries
		WHERE user_id = ? AND scope = ? AND COALESCE(project_id, '') = ? AND content_hash = ? AND deleted_at IS NULL AND status IN ('active', 'candidate')
		LIMIT 1`,
		userID, string(in.Scope), projID, contentHash,
	).Scan(&existingID, &existingStatus)
	if err == nil {
		// Identical content already exists; touch timestamps and add provenance if new.
		_, err = tx.ExecContext(ctx, `UPDATE memory_entries SET updated_at = ?, last_accessed_at = ? WHERE id = ?`, now, now, existingID)
		if err != nil {
			return Entry{}, err
		}
		if in.SourceReference != "" {
			_, _ = tx.ExecContext(ctx, `INSERT INTO memory_sources(id,memory_id,source_type,source_ref,excerpt,created_at) SELECT ?,?,?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM memory_sources WHERE memory_id=? AND source_type=? AND source_ref=?)`,
				domain.NewID("msrc"), existingID, in.Source, in.SourceReference, truncateExcerpt(in.SourceExcerpt, 400), now, existingID, in.Source, in.SourceReference)
		}
		if err := tx.Commit(); err != nil {
			return Entry{}, err
		}
		return s.Get(ctx, existingID)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Entry{}, err
	}

	// Check existing active entry with the same canonical_key inside same user + scope + project.
	var prevActiveID string
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM memory_entries
		WHERE user_id = ? AND scope = ? AND COALESCE(project_id, '') = ? AND canonical_key = ? AND status = 'active' AND deleted_at IS NULL
		LIMIT 1`,
		userID, string(in.Scope), projID, canonicalKey,
	).Scan(&prevActiveID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Entry{}, err
	}

	var supersedesID string
	if prevActiveID != "" && in.Status == domain.MemoryStatusActive {
		if in.Supersede {
			_, err = tx.ExecContext(ctx, `UPDATE memory_entries SET status = 'superseded', updated_at = ? WHERE id = ?`, now, prevActiveID)
			if err != nil {
				return Entry{}, err
			}
			supersedesID = prevActiveID
		} else {
			// Update existing active record in place instead of creating a duplicate.
			_, err = tx.ExecContext(ctx, `
				UPDATE memory_entries
				SET title = ?, content = ?, content_hash = ?, category = ?, source = ?, source_reference = ?, updated_at = ?, last_accessed_at = ?
				WHERE id = ?`,
				in.Title, in.Content, contentHash, in.Category, in.Source, in.SourceReference, now, now, prevActiveID,
			)
			if err != nil {
				return Entry{}, err
			}
			if in.SourceReference != "" {
				_, _ = tx.ExecContext(ctx,
					`INSERT INTO memory_sources(id, memory_id, source_type, source_ref, excerpt, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
					domain.NewID("msrc"), prevActiveID, in.Source, in.SourceReference, truncateExcerpt(in.SourceExcerpt, 400), now,
				)
			}
			if err := tx.Commit(); err != nil {
				return Entry{}, err
			}
			return s.Get(ctx, prevActiveID)
		}
	}

	id := domain.NewID("mem")
	var projParam any = nil
	if projID != "" {
		projParam = projID
	}
	var supParam any = nil
	if supersedesID != "" {
		supParam = supersedesID
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO memory_entries(id, user_id, scope, project_id, category, canonical_key, title, content, content_hash, status, source, source_reference, supersedes_id, created_at, updated_at, last_accessed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, userID, string(in.Scope), projParam, in.Category, canonicalKey, in.Title, in.Content, contentHash, string(in.Status), in.Source, in.SourceReference, supParam, now, now, now,
	)
	if err != nil {
		return Entry{}, err
	}
	_, _ = tx.ExecContext(ctx,
		`INSERT INTO memory_sources(id, memory_id, source_type, source_ref, excerpt, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		domain.NewID("msrc"), id, in.Source, in.SourceReference, truncateExcerpt(in.SourceExcerpt, 400), now,
	)
	if err := tx.Commit(); err != nil {
		return Entry{}, err
	}
	s.db.RecordAudit(ctx, "memory", "save", in.Source, "memory", id, "ok", map[string]any{
		"scope":         in.Scope,
		"status":        in.Status,
		"supersedes_id": supersedesID,
	})
	return s.Get(ctx, id)
}

// Get fetches a memory entry and its provenance sources scoped to the current user.
func (s *Store) Get(ctx context.Context, id string) (Entry, error) {
	userID := domain.UserIDFromContext(ctx)
	var e Entry
	var projID, supID, delAt sql.NullString
	err := s.db.DB().QueryRowContext(ctx, `
		SELECT id, scope, project_id, category, canonical_key, title, content, content_hash, status, source, source_reference, supersedes_id, deleted_at, created_at, updated_at, last_accessed_at
		FROM memory_entries WHERE id = ? AND user_id = ?`, id, userID,
	).Scan(&e.ID, &e.Scope, &projID, &e.Category, &e.CanonicalKey, &e.Title, &e.Content, &e.ContentHash, &e.Status, &e.Source, &e.SourceReference, &supID, &delAt, &e.CreatedAt, &e.UpdatedAt, &e.LastAccessedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, ErrNotFound
	}
	if err != nil {
		return Entry{}, err
	}
	e.ProjectID = projID.String
	e.SupersedesID = supID.String
	e.DeletedAt = delAt.String

	rows, err := s.db.DB().QueryContext(ctx, `SELECT id, memory_id, source_type, source_ref, excerpt, created_at FROM memory_sources WHERE memory_id = ? ORDER BY created_at DESC`, id)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var src Source
			if scanErr := rows.Scan(&src.ID, &src.MemoryID, &src.SourceType, &src.SourceRef, &src.Excerpt, &src.CreatedAt); scanErr == nil {
				e.Sources = append(e.Sources, src)
			}
		}
	}
	_ = s.db.DB().QueryRowContext(ctx, `SELECT COUNT(DISTINCT source_ref), COALESCE(MAX(created_at),'') FROM memory_sources WHERE memory_id=? AND source_type='user' AND source_ref<>''`, e.ID).Scan(&e.IndependentConfirmations, &e.LastConfirmedAt)
	return e, nil
}

// Search performs bilingual (RU/EN) FTS5 (unicode61 + trigram) + SQL filtered search.
func (s *Store) Search(ctx context.Context, f SearchFilter) ([]Entry, error) {
	if f.Limit <= 0 {
		f.Limit = 25
	}
	userID := domain.UserIDFromContext(ctx)
	var where []string
	var args []any

	where = append(where, "m.user_id = ?", "m.deleted_at IS NULL")
	args = append(args, userID)
	if f.Status != "" {
		where = append(where, "m.status = ?")
		args = append(args, string(f.Status))
	} else if !f.IncludeInactive {
		where = append(where, "m.status = 'active'")
	}
	if f.ProjectID != "" {
		where = append(where, "m.project_id = ?")
		args = append(args, f.ProjectID)
	} else if f.GlobalOnly {
		where = append(where, "m.project_id IS NULL")
	}
	if f.Scope != "" {
		where = append(where, "m.scope = ?")
		args = append(args, string(f.Scope))
	}
	if f.Category != "" {
		where = append(where, "m.category = ?")
		args = append(args, f.Category)
	}
	if f.FromTime != "" {
		where = append(where, "m.updated_at >= ?")
		args = append(args, f.FromTime)
	}
	if f.ToTime != "" {
		where = append(where, "m.updated_at <= ?")
		args = append(args, f.ToTime)
	}

	q := strings.TrimSpace(f.Query)
	if q == "" {
		sqlStr := `SELECT m.id, m.scope, COALESCE(m.project_id,''), m.category, m.canonical_key, m.title, m.content, m.content_hash, m.status, m.source, m.source_reference, COALESCE(m.supersedes_id,''), m.created_at, m.updated_at, m.last_accessed_at
		FROM memory_entries m WHERE ` + strings.Join(where, " AND ") + ` ORDER BY m.updated_at DESC LIMIT ?`
		args = append(args, f.Limit)
		return s.scanEntries(ctx, sqlStr, args...)
	}

	// Bilingual FTS5: combine unicode61 prefix match and trigram substring/stem match.
	uniMatch := buildUnicode61Query(q)
	triTerms := buildTrigramTerms(q)

	scoreMap := make(map[string]float64)
	if uniMatch != "" {
		uArgs := append([]any{uniMatch}, args...)
		uArgs = append(uArgs, f.Limit*2)
		uSQL := `SELECT m.id, bm25(memory_fts, 2.0, 1.0, 1.5) AS rank
			FROM memory_fts f
			JOIN memory_entries m ON m.id = f.memory_id
			WHERE memory_fts MATCH ? AND ` + strings.Join(where, " AND ") + `
			ORDER BY rank ASC LIMIT ?`
		rows, err := s.db.DB().QueryContext(ctx, uSQL, uArgs...)
		if err != nil {
			return nil, fmt.Errorf("memory unicode61 search: %w", err)
		}
		for rows.Next() {
			var id string
			var rank float64
			if rows.Scan(&id, &rank) == nil {
				scoreMap[id] += (-rank) + 2.0
			}
		}
		_ = rows.Close()
	}

	for _, term := range triTerms {
		safeTerm := `"` + strings.ReplaceAll(term, `"`, `""`) + `"`
		tArgs := append([]any{safeTerm}, args...)
		tArgs = append(tArgs, f.Limit*2)
		tSQL := `SELECT m.id, bm25(memory_trigram_fts, 2.0, 1.0, 1.5) AS rank
			FROM memory_trigram_fts f
			JOIN memory_entries m ON m.id = f.memory_id
			WHERE memory_trigram_fts MATCH ? AND ` + strings.Join(where, " AND ") + `
			ORDER BY rank ASC LIMIT ?`
		rows, err := s.db.DB().QueryContext(ctx, tSQL, tArgs...)
		if err != nil {
			return nil, fmt.Errorf("memory trigram search: %w", err)
		}
		for rows.Next() {
			var id string
			var rank float64
			if rows.Scan(&id, &rank) == nil {
				scoreMap[id] += (-rank) + 1.0
			}
		}
		_ = rows.Close()
	}

	if len(scoreMap) == 0 {
		// Fallback LIKE search for short 1-2 char tokens or punctuation identifiers
		toks := splitSearchTokens(q)
		if len(toks) == 0 {
			toks = []string{q}
		}
		var tokConds []string
		lArgs := append([]any{}, args...)
		for _, tok := range toks {
			like := "%" + strings.ToLower(tok) + "%"
			tokConds = append(tokConds, "(LOWER(m.title) LIKE ? OR LOWER(m.content) LIKE ? OR LOWER(m.canonical_key) LIKE ?)")
			lArgs = append(lArgs, like, like, like)
		}
		lArgs = append(lArgs, f.Limit)
		lSQL := `SELECT m.id, m.scope, COALESCE(m.project_id,''), m.category, m.canonical_key, m.title, m.content, m.content_hash, m.status, m.source, m.source_reference, COALESCE(m.supersedes_id,''), m.created_at, m.updated_at, m.last_accessed_at
			FROM memory_entries m WHERE ` + strings.Join(where, " AND ") + ` AND (` + strings.Join(tokConds, " OR ") + `) ORDER BY m.updated_at DESC LIMIT ?`
		return s.scanEntries(ctx, lSQL, lArgs...)
	}

	// Load matched candidate rows so we can apply provenance/title boosts before ranking & truncation.
	type scoredEntry struct {
		entry Entry
		score float64
	}
	queryTokens := expandSearchTokens(q)
	ranked := make([]scoredEntry, 0, len(scoreMap))
	for id, baseScore := range scoreMap {
		e, err := s.Get(ctx, id)
		if err != nil || e.DeletedAt != "" {
			continue
		}
		sc := baseScore
		switch e.Source {
		case "user", "verified_fact":
			sc += 2.0
		case "system":
			sc += 1.0
		case "agent", "critic":
			sc += 0.2
		}
		if e.Status == domain.MemoryStatusActive {
			sc += 1.0
		} else if e.Status == domain.MemoryStatusCandidate {
			sc -= 0.5
		}
		lowTitleKey := strings.ToLower(e.Title + " " + e.CanonicalKey)
		for _, tok := range queryTokens {
			if len([]rune(tok)) >= 3 && strings.Contains(lowTitleKey, strings.ToLower(tok)) {
				sc += 1.2
			}
		}
		ranked = append(ranked, scoredEntry{entry: e, score: sc})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score == ranked[j].score {
			return ranked[i].entry.UpdatedAt > ranked[j].entry.UpdatedAt
		}
		return ranked[i].score > ranked[j].score
	})
	if len(ranked) > f.Limit {
		ranked = ranked[:f.Limit]
	}

	out := make([]Entry, 0, len(ranked))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, item := range ranked {
		out = append(out, item.entry)
		_, _ = s.db.DB().ExecContext(ctx, `UPDATE memory_entries SET last_accessed_at = ? WHERE id = ?`, now, item.entry.ID)
	}
	return out, nil
}

func (s *Store) scanEntries(ctx context.Context, query string, args ...any) ([]Entry, error) {
	rows, err := s.db.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.Scope, &e.ProjectID, &e.Category, &e.CanonicalKey, &e.Title, &e.Content, &e.ContentHash, &e.Status, &e.Source, &e.SourceReference, &e.SupersedesID, &e.CreatedAt, &e.UpdatedAt, &e.LastAccessedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Update modifies a memory entry's fields directly (user edit).
func (s *Store) Update(ctx context.Context, id, title, content, category string, status domain.MemoryStatus) (Entry, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	if title = strings.TrimSpace(title); title == "" {
		title = cur.Title
	}
	if content = strings.TrimSpace(content); content == "" {
		content = cur.Content
	}
	if category = strings.TrimSpace(category); category == "" {
		category = cur.Category
	}
	if status == "" {
		status = cur.Status
	}
	hash := ComputeContentHash(title, content)
	now := time.Now().UTC().Format(time.RFC3339Nano)

	tx, err := s.db.DB().BeginTx(ctx, nil)
	if err != nil {
		return Entry{}, err
	}
	defer func() { _ = tx.Rollback() }()

	userID := domain.UserIDFromContext(ctx)
	if status == domain.MemoryStatusActive && cur.Status != domain.MemoryStatusActive {
		// Supersede any existing active entry with same canonical key inside same user+scope+project
		_, _ = tx.ExecContext(ctx, `
			UPDATE memory_entries SET status = 'superseded', updated_at = ?
			WHERE user_id = ? AND scope = ? AND COALESCE(project_id, '') = ? AND canonical_key = ? AND status = 'active' AND id != ? AND deleted_at IS NULL`,
			now, userID, string(cur.Scope), cur.ProjectID, cur.CanonicalKey, id,
		)
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE memory_entries SET title = ?, content = ?, content_hash = ?, category = ?, status = ?, updated_at = ?
		WHERE id = ? AND user_id = ? AND deleted_at IS NULL`,
		title, content, hash, category, string(status), now, id, userID,
	)
	if err != nil {
		return Entry{}, err
	}
	if err := tx.Commit(); err != nil {
		return Entry{}, err
	}
	s.db.RecordAudit(ctx, "memory", "update", "user", "memory", id, "ok", map[string]any{"status": status})
	return s.Get(ctx, id)
}

// Archive transitions a memory entry to archived.
func (s *Store) Archive(ctx context.Context, id string) error {
	userID := domain.UserIDFromContext(ctx)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.DB().ExecContext(ctx, `UPDATE memory_entries SET status = 'archived', updated_at = ? WHERE id = ? AND user_id = ? AND deleted_at IS NULL`, now, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.db.RecordAudit(ctx, "memory", "archive", "user", "memory", id, "ok", nil)
	return nil
}

// ArchiveAllActive archives the current user's active and candidate memories without deleting them.
func (s *Store) ArchiveAllActive(ctx context.Context) (int64, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return 0, errors.New("authenticated user required")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.DB().ExecContext(ctx, `UPDATE memory_entries SET status = 'archived', updated_at = ? WHERE user_id = ? AND status IN ('active', 'candidate') AND deleted_at IS NULL`, now, userID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	s.db.RecordAudit(ctx, "memory", "archive_all_active", "user", "memory_set", userID, "ok", map[string]any{"archived_count": n})
	return n, nil
}

// Delete soft-deletes a memory entry and removes it from FTS indexes so it cannot be returned or auto-restored.
func (s *Store) Delete(ctx context.Context, id string) error {
	userID := domain.UserIDFromContext(ctx)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `UPDATE memory_entries SET deleted_at = ?, status = 'archived', updated_at = ? WHERE id = ? AND user_id = ? AND deleted_at IS NULL`, now, now, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, _ = tx.ExecContext(ctx, `DELETE FROM memory_fts WHERE memory_id = ?`, id)
	_, _ = tx.ExecContext(ctx, `DELETE FROM memory_trigram_fts WHERE memory_id = ?`, id)
	if err := tx.Commit(); err != nil {
		return err
	}
	s.db.RecordAudit(ctx, "memory", "delete", "user", "memory", id, "ok", nil)
	return nil
}

// LoadUserPreferences satisfies conversation.MemoryHook.
func (s *Store) LoadUserPreferences(ctx context.Context) ([]contextbuilder.MemorySnippet, error) {
	entries, err := s.Search(ctx, SearchFilter{
		Scope:  domain.MemoryScopeUser,
		Status: domain.MemoryStatusActive,
		Limit:  15,
	})
	if err != nil {
		return nil, err
	}
	return toSnippets(entries), nil
}

// SetCoreBlock upserts a compact always-in-context core memory block (e.g. "human", "persona", "server", "preferences").
func (s *Store) SetCoreBlock(ctx context.Context, label, content, mode string) (Entry, error) {
	label = strings.ToLower(strings.TrimSpace(label))
	content = strings.TrimSpace(content)
	if label == "" {
		return Entry{}, errors.New("core block label is required")
	}
	if content == "" {
		return Entry{}, errors.New("core block content is required")
	}
	const maxBlockChars = 1500
	canonicalKey := "core_block:" + label
	if mode == "append" {
		existing, err := s.Search(ctx, SearchFilter{
			Scope:    domain.MemoryScopeUser,
			Category: "core_block",
			Status:   domain.MemoryStatusActive,
			Limit:    20,
		})
		if err == nil {
			for _, e := range existing {
				if e.CanonicalKey == canonicalKey && e.Content != "" {
					content = strings.TrimSpace(e.Content) + "\n" + content
					break
				}
			}
		}
	}
	if len(content) > maxBlockChars {
		content = content[:maxBlockChars]
	}
	return s.Save(ctx, SaveInput{
		Scope:        domain.MemoryScopeUser,
		Category:     "core_block",
		CanonicalKey: canonicalKey,
		Title:        "Core Block: " + label,
		Content:      content,
		Status:       domain.MemoryStatusActive,
		Source:       "agent_core_block",
		Supersede:    true,
	})
}

// ConsolidateStaleCandidates archives unconfirmed candidate entries older than olderThanDays.
func (s *Store) ConsolidateStaleCandidates(ctx context.Context, olderThanDays int) (int, error) {
	if olderThanDays <= 0 {
		olderThanDays = 14
	}
	userID := domain.UserIDFromContext(ctx)
	cutoff := time.Now().UTC().Add(-time.Duration(olderThanDays) * 24 * time.Hour).Format(time.RFC3339Nano)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.DB().ExecContext(ctx, `
		UPDATE memory_entries
		SET status = ?, updated_at = ?
		WHERE user_id = ? AND status = ? AND deleted_at IS NULL AND updated_at < ?`,
		string(domain.MemoryStatusArchived), now, userID, string(domain.MemoryStatusCandidate), cutoff,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// RetrieveRelevant satisfies conversation.MemoryHook.
func (s *Store) RetrieveRelevant(ctx context.Context, projectID, query string, limit int) ([]contextbuilder.MemorySnippet, error) {
	if limit <= 0 {
		limit = 8
	}
	var all []Entry
	seen := make(map[string]bool)
	add := func(list []Entry) {
		for _, e := range list {
			if !seen[e.ID] && len(all) < limit {
				seen[e.ID] = true
				all = append(all, e)
			}
		}
	}
	if projectID != "" {
		projHits, _ := s.Search(ctx, SearchFilter{Query: query, ProjectID: projectID, Status: domain.MemoryStatusActive, Limit: limit})
		add(projHits)
		globalHits, _ := s.Search(ctx, SearchFilter{Query: query, GlobalOnly: true, Status: domain.MemoryStatusActive, Limit: limit})
		add(globalHits)
	} else {
		globalHits, _ := s.Search(ctx, SearchFilter{Query: query, GlobalOnly: true, Status: domain.MemoryStatusActive, Limit: limit})
		add(globalHits)
	}
	return toSnippets(all), nil
}

// ProposeFromTurn extracts candidate memories from a completed turn when a memory LLM is configured.
func (s *Store) ProposeFromTurn(ctx context.Context, projectID, convID, userMsg, assistantMsg string) {
	if s.llmManager == nil {
		return
	}
	res, err := s.llmManager.ResolveForRole(ctx, llm.RoleTarget{
		Role:           "memory",
		ProjectID:      projectID,
		ConversationID: convID,
	})
	if err != nil || res.Provider == nil {
		return
	}
	prov := res.Provider
	if strings.TrimSpace(userMsg) == "" || strings.TrimSpace(assistantMsg) == "" {
		return
	}
	// Skip network calls if API key is not configured.
	if configKeyMissing(prov) {
		return
	}

	extractCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	prompt := fmt.Sprintf("User: %s\nAssistant: %s", truncateExcerpt(userMsg, 1200), truncateExcerpt(assistantMsg, 1200))
	resp, err := prov.Chat(extractCtx, llm.ChatRequest{
		Messages: []llm.Message{
			{
				Role: "system",
				Content: `Extract ONLY genuinely durable, long-term user preferences, server/project facts, or architectural decisions from this turn (max 2 items).
DO NOT extract:
- ephemeral queries (weather, news, prices, one-off web searches, greetings, connection checks),
- assistant refusals, tool/permission errors, or "assistant cannot do X" statements,
- transient clarifications ("user must provide X").
Return [] in almost all normal chat turns unless a lasting fact/decision was established.
Format: JSON array [{"scope":"project|user|decision|idea|experience","category":"...","canonical_key":"...","title":"...","content":"..."}].`,
			},
			{Role: "user", Content: prompt},
		},
		MaxOutputTokens: 600,
	})
	if err != nil {
		return
	}
	var candidates []struct {
		Scope        string `json:"scope"`
		Category     string `json:"category"`
		CanonicalKey string `json:"canonical_key"`
		Title        string `json:"title"`
		Content      string `json:"content"`
	}
	raw := strings.TrimSpace(resp.Content)
	if start := strings.Index(raw, "["); start >= 0 {
		if end := strings.LastIndex(raw, "]"); end > start {
			raw = raw[start : end+1]
		}
	}
	if err := json.Unmarshal([]byte(raw), &candidates); err != nil {
		return
	}
	if len(candidates) > 2 {
		candidates = candidates[:2]
	}
	for _, c := range candidates {
		if strings.TrimSpace(c.Title) == "" || strings.TrimSpace(c.Content) == "" {
			continue
		}
		scope := domain.MemoryScope(c.Scope)
		switch scope {
		case domain.MemoryScopeUser, domain.MemoryScopeProject, domain.MemoryScopeDecision, domain.MemoryScopeIdea, domain.MemoryScopeExperience:
		default:
			scope = domain.MemoryScopeProject
		}
		_, _ = s.Save(extractCtx, SaveInput{
			Scope:           scope,
			ProjectID:       projectID,
			Category:        c.Category,
			CanonicalKey:    c.CanonicalKey,
			Title:           c.Title,
			Content:         c.Content,
			Status:          domain.MemoryStatusCandidate, // Unconfirmed assumptions remain candidates!
			Source:          "agent",
			SourceReference: convID,
			SourceExcerpt:   userMsg,
		})
	}
}

func configKeyMissing(p llm.Provider) bool {
	prof := p.Profile()
	if strings.HasPrefix(prof.BaseURL, "http://127.0.0.1") || strings.HasPrefix(prof.BaseURL, "http://localhost") {
		return false
	}
	return config.ResolveSecret(prof.APIKey, prof.APIKeyEnv) == ""
}

func toSnippets(entries []Entry) []contextbuilder.MemorySnippet {
	out := make([]contextbuilder.MemorySnippet, 0, len(entries))
	for _, e := range entries {
		out = append(out, contextbuilder.MemorySnippet{
			ID:      e.ID,
			Scope:   string(e.Scope),
			Source:  e.Source,
			Status:  string(e.Status),
			Title:   e.Title,
			Content: e.Content,
		})
	}
	return out
}

var searchStopwords = map[string]bool{
	"мы": true, "это": true, "этот": true, "эта": true, "эту": true, "эти": true,
	"почему": true, "какое": true, "какие": true, "какой": true, "какую": true,
	"данной": true, "было": true, "что": true, "как": true, "где": true, "или": true,
	"для": true, "при": true, "по": true, "на": true, "в": true, "и": true, "с": true,
	"раньше": true, "назад": true, "уже": true, "пока": true,
	"what": true, "why": true, "how": true, "which": true, "when": true,
	"the": true, "this": true, "that": true, "was": true, "were": true, "with": true, "from": true,
}

var bilingualAliases = []struct {
	prefix string
	extra  []string
}{
	{"баз", []string{"sqlite", "postgresql", "database"}},
	{"бд", []string{"sqlite", "postgresql", "database"}},
	{"архитектур", []string{"architecture", "adr"}},
	{"решен", []string{"decision", "adr"}},
	{"ошибк", []string{"error", "bug", "fix"}},
	{"авторизац", []string{"auth", "session"}},
	{"аутентификац", []string{"auth", "session"}},
	{"песочниц", []string{"sandbox", "bwrap", "seatbelt"}},
	{"изоляц", []string{"sandbox", "bwrap", "isolation"}},
	{"память", []string{"memory", "fts5"}},
	{"тест", []string{"test", "check"}},
	{"проверк", []string{"check", "test", "verification"}},
}

func expandSearchTokens(q string) []string {
	raw := splitSearchTokens(q)
	if len(raw) == 0 {
		return nil
	}
	var filtered []string
	for _, tok := range raw {
		low := strings.ToLower(tok)
		if !searchStopwords[low] {
			filtered = append(filtered, tok)
		}
	}
	// If query consisted entirely of stopwords, preserve raw tokens rather than returning empty.
	if len(filtered) == 0 {
		filtered = raw
	}
	seen := make(map[string]bool, len(filtered)*2)
	var out []string
	add := func(t string) {
		low := strings.ToLower(strings.TrimSpace(t))
		if low == "" || seen[low] {
			return
		}
		seen[low] = true
		out = append(out, t)
	}
	for _, tok := range filtered {
		add(tok)
		low := strings.ToLower(tok)
		for _, rule := range bilingualAliases {
			if strings.HasPrefix(low, rule.prefix) {
				for _, ex := range rule.extra {
					add(ex)
				}
			}
		}
	}
	return out
}

func buildUnicode61Query(q string) string {
	tokens := expandSearchTokens(q)
	if len(tokens) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		parts = append(parts, `"`+strings.ReplaceAll(tok, `"`, `""`)+`"*`)
	}
	return strings.Join(parts, " OR ")
}

func buildTrigramTerms(q string) []string {
	tokens := expandSearchTokens(q)
	var out []string
	for _, tok := range tokens {
		runes := []rune(tok)
		if len(runes) < 3 {
			continue
		}
		// Trim trailing 1-2 chars on longer Russian words to match inflected case endings.
		if len(runes) >= 6 && hasCyrillic(tok) {
			out = append(out, string(runes[:len(runes)-2]))
		} else {
			out = append(out, tok)
		}
	}
	return out
}

func splitSearchTokens(q string) []string {
	return strings.FieldsFunc(q, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' && r != '.'
	})
}

func hasCyrillic(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Cyrillic, r) {
			return true
		}
	}
	return false
}

func truncateExcerpt(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
