package review

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

var ErrReviewNotFound = errors.New("task review not found")

// Store persists immutable Critic review records in SQLite task_reviews.
type Store struct {
	db *storage.Store
}

func NewStore(db *storage.Store) *Store {
	return &Store{db: db}
}

// Save stores a new immutable review record bound to taskID, spec_hash, and revision_id.
func (s *Store) Save(ctx context.Context, rev StoredReview) (StoredReview, error) {
	if rev.ID == "" {
		rev.ID = domain.NewID("rev")
	}
	if rev.CreatedAt == "" {
		rev.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	critJ, _ := json.Marshal(rev.Criteria)
	if len(rev.Criteria) == 0 {
		critJ = []byte("[]")
	}
	findJ, _ := json.Marshal(rev.Findings)
	if len(rev.Findings) == 0 {
		findJ = []byte("[]")
	}
	blogJ, _ := json.Marshal(rev.BacklogNotes)
	if len(rev.BacklogNotes) == 0 {
		blogJ = []byte("[]")
	}

	userID := domain.UserIDFromContext(ctx)
	_, err := s.db.DB().ExecContext(ctx, `
		INSERT INTO task_reviews(id, user_id, task_id, execution_id, spec_hash, revision_id, decision, summary, criteria_json, findings_json, backlog_notes_json, reviewer_model, raw_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rev.ID, userID, rev.TaskID, rev.ExecutionID, rev.SpecHash, rev.RevisionID, string(rev.Decision),
		rev.Summary, string(critJ), string(findJ), string(blogJ), rev.ReviewerModel, rev.RawJSON, rev.CreatedAt,
	)
	if err != nil {
		return StoredReview{}, err
	}
	return rev, nil
}

// ListByTask lists all reviews recorded for taskID newest first scoped to the current user.
func (s *Store) ListByTask(ctx context.Context, taskID string) ([]StoredReview, error) {
	userID := domain.UserIDFromContext(ctx)
	rows, err := s.db.DB().QueryContext(ctx, `
		SELECT id, task_id, execution_id, spec_hash, revision_id, decision, summary, criteria_json, findings_json, backlog_notes_json, reviewer_model, raw_json, created_at
		FROM task_reviews WHERE task_id = ? AND user_id = ? ORDER BY created_at DESC, rowid DESC`, taskID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredReview
	for rows.Next() {
		var r StoredReview
		var dec, critJ, findJ, blogJ string
		if err := rows.Scan(&r.ID, &r.TaskID, &r.ExecutionID, &r.SpecHash, &r.RevisionID, &dec, &r.Summary, &critJ, &findJ, &blogJ, &r.ReviewerModel, &r.RawJSON, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Decision = Decision(dec)
		_ = json.Unmarshal([]byte(critJ), &r.Criteria)
		_ = json.Unmarshal([]byte(findJ), &r.Findings)
		_ = json.Unmarshal([]byte(blogJ), &r.BacklogNotes)
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestForTask returns the most recent review recorded for taskID.
func (s *Store) LatestForTask(ctx context.Context, taskID string) (StoredReview, error) {
	list, err := s.ListByTask(ctx, taskID)
	if err != nil {
		return StoredReview{}, err
	}
	if len(list) == 0 {
		return StoredReview{}, ErrReviewNotFound
	}
	return list[0], nil
}

// LatestForRevision returns the most recent review for an exact task+revision pair scoped to the current user.
func (s *Store) LatestForRevision(ctx context.Context, taskID, revisionID string) (StoredReview, error) {
	userID := domain.UserIDFromContext(ctx)
	var r StoredReview
	var dec, critJ, findJ, blogJ string
	err := s.db.DB().QueryRowContext(ctx, `
		SELECT id, task_id, execution_id, spec_hash, revision_id, decision, summary, criteria_json, findings_json, backlog_notes_json, reviewer_model, raw_json, created_at
		FROM task_reviews WHERE task_id = ? AND revision_id = ? AND user_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`,
		taskID, revisionID, userID,
	).Scan(&r.ID, &r.TaskID, &r.ExecutionID, &r.SpecHash, &r.RevisionID, &dec, &r.Summary, &critJ, &findJ, &blogJ, &r.ReviewerModel, &r.RawJSON, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return StoredReview{}, ErrReviewNotFound
	}
	if err != nil {
		return StoredReview{}, err
	}
	r.Decision = Decision(dec)
	_ = json.Unmarshal([]byte(critJ), &r.Criteria)
	_ = json.Unmarshal([]byte(findJ), &r.Findings)
	_ = json.Unmarshal([]byte(blogJ), &r.BacklogNotes)
	return r, nil
}
