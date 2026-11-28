package review

// Structured Review Contract parser and strict server-side validator.
// Adapted from TALOS (AVP-Dev/talos, commit e08b8192ce094a39531daa2447014c2609af459d,
// docs/critic-review-contract.md and src/review.rs):
// - Strict JSON decoding with DisallowUnknownFields (rejects extra fields such as injected "patch")
// - Exact task_id, spec_hash, and revision_id binding (prevents stale/wrong-revision approvals)
// - Mandatory criterion coverage enforcement + not_applicable rationale check
// - Relative path validation on findings + routing unrelated out-of-scope improvements to backlog
// - Deterministic ground-truth gate: Critic cannot approve when deterministic checks fail.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

const SchemaVersion = 1

var ErrInvalidReview = errors.New("invalid critic review contract")

// Decision represents the server-accepted Critic outcome.
type Decision string

const (
	DecisionApprove        Decision = "approve"
	DecisionRequestChanges Decision = "request_changes"
	DecisionBlocked        Decision = "blocked"
)

// CriterionStatus represents per-requirement or acceptance criterion verification status.
type CriterionStatus string

const (
	CriterionPassed        CriterionStatus = "passed"
	CriterionFailed        CriterionStatus = "failed"
	CriterionNotVerified   CriterionStatus = "not_verified"
	CriterionNotApplicable CriterionStatus = "not_applicable"
)

// Severity classifies a review finding.
type Severity string

const (
	SeverityBlocker Severity = "blocker"
	SeverityMajor   Severity = "major"
	SeverityMinor   Severity = "minor"
	SeverityNote    Severity = "note"
)

// CriterionEvaluation evaluates one mandatory REQ-XX or AC-XX item.
type CriterionEvaluation struct {
	ID       string          `json:"id"`
	Status   CriterionStatus `json:"status"`
	Evidence string          `json:"evidence"`
}

// Finding captures a concrete defect or improvement identified during review.
type Finding struct {
	ID          string   `json:"id"`
	Severity    Severity `json:"severity"`
	Path        string   `json:"path"`
	Line        int      `json:"line,omitempty"`
	Reason      string   `json:"reason"`
	CriterionID string   `json:"criterion_id,omitempty"`
}

// ReviewResult is the strict JSON payload returned by AKES Critic.
type ReviewResult struct {
	SchemaVersion int                   `json:"schema_version"`
	TaskID        string                `json:"task_id"`
	SpecHash      string                `json:"spec_hash"`
	RevisionID    string                `json:"revision_id"`
	Decision      Decision              `json:"decision"`
	Criteria      []CriterionEvaluation `json:"criteria"`
	Findings      []Finding             `json:"findings"`
	Summary       string                `json:"summary"`
}

// ValidationInput provides authoritative server ground truth against which Critic output is checked.
type ValidationInput struct {
	TaskID              string
	SpecHash            string
	RevisionID          string
	RequiredCriteriaIDs []string
	ChangedPaths        []string
	AllowedScope        []string
	DeterministicPassed bool
}

// ValidatedReview contains normalized active findings and out-of-scope backlog notes.
type ValidatedReview struct {
	Result         ReviewResult
	ActiveFindings []Finding
	BacklogNotes   []Finding
}

// StoredReview persists an immutable review evaluation linked to a task and revision.
type StoredReview struct {
	ID            string                `json:"id"`
	TaskID        string                `json:"task_id"`
	ExecutionID   string                `json:"execution_id,omitempty"`
	SpecHash      string                `json:"spec_hash"`
	RevisionID    string                `json:"revision_id"`
	Decision      Decision              `json:"decision"`
	Summary       string                `json:"summary"`
	Criteria      []CriterionEvaluation `json:"criteria"`
	Findings      []Finding             `json:"findings"`
	BacklogNotes  []Finding             `json:"backlog_notes,omitempty"`
	ReviewerModel string                `json:"reviewer_model,omitempty"`
	RawJSON       string                `json:"raw_json,omitempty"`
	CreatedAt     string                `json:"created_at"`
}

// ValidateReviewJSON parses and strictly validates raw Critic JSON against server ground truth.
func ValidateReviewJSON(raw string, in ValidationInput) (ValidatedReview, error) {
	cleaned := stripJSONCodeFence(raw)
	if cleaned == "" {
		return ValidatedReview{}, fmt.Errorf("%w: empty response", ErrInvalidReview)
	}

	var res ReviewResult
	dec := json.NewDecoder(strings.NewReader(cleaned))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&res); err != nil {
		return ValidatedReview{}, fmt.Errorf("%w: %v", ErrInvalidReview, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return ValidatedReview{}, fmt.Errorf("%w: trailing content after JSON object", ErrInvalidReview)
	}

	if res.SchemaVersion != SchemaVersion {
		return ValidatedReview{}, fmt.Errorf("%w: unsupported schema_version %d (want %d)", ErrInvalidReview, res.SchemaVersion, SchemaVersion)
	}
	if res.TaskID != in.TaskID {
		return ValidatedReview{}, fmt.Errorf("%w: task_id mismatch (%q != %q)", ErrInvalidReview, res.TaskID, in.TaskID)
	}
	if res.SpecHash != in.SpecHash {
		return ValidatedReview{}, fmt.Errorf("%w: spec_hash mismatch", ErrInvalidReview)
	}
	if res.RevisionID == "" || res.RevisionID != in.RevisionID {
		return ValidatedReview{}, fmt.Errorf("%w: revision_id mismatch (%q != %q)", ErrInvalidReview, res.RevisionID, in.RevisionID)
	}
	switch res.Decision {
	case DecisionApprove, DecisionRequestChanges, DecisionBlocked:
	default:
		return ValidatedReview{}, fmt.Errorf("%w: invalid decision %q", ErrInvalidReview, res.Decision)
	}
	if strings.TrimSpace(res.Summary) == "" {
		return ValidatedReview{}, fmt.Errorf("%w: summary is required", ErrInvalidReview)
	}

	reqSet := make(map[string]bool, len(in.RequiredCriteriaIDs))
	for _, id := range in.RequiredCriteriaIDs {
		if id != "" {
			reqSet[id] = true
		}
	}

	seenCrit := make(map[string]CriterionStatus, len(res.Criteria))
	hasFailedOrUnverified := false
	for _, c := range res.Criteria {
		cid := strings.TrimSpace(c.ID)
		if cid == "" {
			return ValidatedReview{}, fmt.Errorf("%w: criterion id is empty", ErrInvalidReview)
		}
		if len(reqSet) > 0 && !reqSet[cid] {
			return ValidatedReview{}, fmt.Errorf("%w: unknown criterion id %q", ErrInvalidReview, cid)
		}
		if _, dup := seenCrit[cid]; dup {
			return ValidatedReview{}, fmt.Errorf("%w: duplicate criterion %q", ErrInvalidReview, cid)
		}
		if strings.TrimSpace(c.Evidence) == "" {
			return ValidatedReview{}, fmt.Errorf("%w: criterion %q is missing evidence", ErrInvalidReview, cid)
		}
		switch c.Status {
		case CriterionPassed:
		case CriterionFailed, CriterionNotVerified:
			hasFailedOrUnverified = true
		case CriterionNotApplicable:
			if len(strings.TrimSpace(c.Evidence)) < 10 {
				return ValidatedReview{}, fmt.Errorf("%w: criterion %q not_applicable requires justification", ErrInvalidReview, cid)
			}
		default:
			return ValidatedReview{}, fmt.Errorf("%w: invalid criterion status %q", ErrInvalidReview, c.Status)
		}
		seenCrit[cid] = c.Status
	}

	// Ensure all mandatory requirements and acceptance criteria were explicitly covered.
	for reqID := range reqSet {
		if _, ok := seenCrit[reqID]; !ok {
			return ValidatedReview{}, fmt.Errorf("%w: missing mandatory criterion %q", ErrInvalidReview, reqID)
		}
	}

	changedSet := make(map[string]bool, len(in.ChangedPaths))
	for _, p := range in.ChangedPaths {
		changedSet[filepath.ToSlash(filepath.Clean(p))] = true
	}

	seenFinding := make(map[string]bool, len(res.Findings))
	var active, backlog []Finding
	hasActiveBlocking := false

	for _, f := range res.Findings {
		fid := strings.TrimSpace(f.ID)
		if fid == "" {
			return ValidatedReview{}, fmt.Errorf("%w: finding id is empty", ErrInvalidReview)
		}
		if seenFinding[fid] {
			return ValidatedReview{}, fmt.Errorf("%w: duplicate finding id %q", ErrInvalidReview, fid)
		}
		seenFinding[fid] = true

		switch f.Severity {
		case SeverityBlocker, SeverityMajor, SeverityMinor, SeverityNote:
		default:
			return ValidatedReview{}, fmt.Errorf("%w: invalid finding severity %q", ErrInvalidReview, f.Severity)
		}
		if strings.TrimSpace(f.Reason) == "" {
			return ValidatedReview{}, fmt.Errorf("%w: finding %q is missing reason", ErrInvalidReview, fid)
		}
		if f.Line < 0 {
			return ValidatedReview{}, fmt.Errorf("%w: finding %q has negative line number", ErrInvalidReview, fid)
		}
		if f.CriterionID != "" && len(reqSet) > 0 && !reqSet[f.CriterionID] {
			return ValidatedReview{}, fmt.Errorf("%w: finding %q references unknown criterion_id %q", ErrInvalidReview, fid, f.CriterionID)
		}

		normPath, pErr := normalizeRelReviewPath(f.Path)
		if pErr != nil {
			return ValidatedReview{}, fmt.Errorf("%w: finding %q invalid path %q: %v", ErrInvalidReview, fid, f.Path, pErr)
		}
		f.Path = normPath

		inChanged := normPath == "" || changedSet[normPath]
		inAllowed := normPath != "" && len(in.AllowedScope) > 0 && matchesScope(normPath, in.AllowedScope)

		// Route unrelated pre-existing defects outside changed files and task scope (plus informational notes)
		// to backlog so small tasks do not trigger unbounded refactoring loops.
		if f.Severity == SeverityNote || (normPath != "" && !inChanged && !inAllowed) {
			backlog = append(backlog, f)
			continue
		}
		active = append(active, f)
		if f.Severity == SeverityBlocker || f.Severity == SeverityMajor {
			hasActiveBlocking = true
		}
	}

	// Server ground truth checks: Critic may never approve a broken build/check/criterion/blocker.
	if res.Decision == DecisionApprove {
		if !in.DeterministicPassed {
			return ValidatedReview{}, fmt.Errorf("%w: cannot approve when deterministic checks failed", ErrInvalidReview)
		}
		if hasFailedOrUnverified {
			return ValidatedReview{}, fmt.Errorf("%w: cannot approve while required criteria are failed or not_verified", ErrInvalidReview)
		}
		if hasActiveBlocking {
			return ValidatedReview{}, fmt.Errorf("%w: cannot approve while active blocker/major findings exist", ErrInvalidReview)
		}
	}
	if res.Decision == DecisionRequestChanges && !hasFailedOrUnverified && !hasActiveBlocking && in.DeterministicPassed {
		return ValidatedReview{}, fmt.Errorf("%w: request_changes requires at least one failed/not_verified criterion or active blocker/major finding", ErrInvalidReview)
	}

	res.Findings = active
	return ValidatedReview{
		Result:         res,
		ActiveFindings: active,
		BacklogNotes:   backlog,
	}, nil
}

func normalizeRelReviewPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return "", errors.New("path must be relative")
	}
	slash := filepath.ToSlash(filepath.Clean(p))
	if slash == "." || slash == ".." || strings.HasPrefix(slash, "../") {
		return "", errors.New("path escapes workspace")
	}
	if slash == ".git" || strings.HasPrefix(slash, ".git/") {
		return "", errors.New(".git internal paths are forbidden")
	}
	return slash, nil
}

func matchesScope(file string, allowed []string) bool {
	norm := filepath.ToSlash(filepath.Clean(file))
	for _, prefix := range allowed {
		p := strings.TrimSuffix(filepath.ToSlash(filepath.Clean(prefix)), "/")
		if p == "." || p == "*" || norm == p || strings.HasPrefix(norm, p+"/") {
			return true
		}
	}
	return false
}

func stripJSONCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		lines := bytes.Split([]byte(s), []byte{'\n'})
		if len(lines) >= 2 {
			first := strings.TrimSpace(string(lines[0]))
			if first == "```" || strings.EqualFold(first, "```json") {
				lines = lines[1:]
				if len(lines) > 0 && strings.TrimSpace(string(lines[len(lines)-1])) == "```" {
					lines = lines[:len(lines)-1]
				}
				return strings.TrimSpace(string(bytes.Join(lines, []byte{'\n'})))
			}
		}
	}
	return s
}
