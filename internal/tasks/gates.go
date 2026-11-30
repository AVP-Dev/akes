package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
)

type GateEvidence struct {
	ID, TaskID, CriterionID, Gate, Status, Source, ArtifactRef, Detail, RevisionID, CreatedAt string
}

type CriterionGate struct {
	CriterionID string         `json:"criterion_id"`
	Criterion   string         `json:"criterion"`
	Status      string         `json:"status"`
	Evidence    []GateEvidence `json:"evidence,omitempty"`
}
type AcceptanceGate struct {
	Status   string          `json:"status"`
	Criteria []CriterionGate `json:"criteria"`
	Missing  []string        `json:"missing,omitempty"`
}
type GateResult struct {
	Status   string         `json:"status"`
	Missing  []string       `json:"missing,omitempty"`
	Failed   []string       `json:"failed,omitempty"`
	Evidence []GateEvidence `json:"evidence,omitempty"`
}

// PlanningGate checks that every numbered requirement appears in the proposed plan.
func (s *Service) PlanningGate(_ context.Context, requirements, plan []string) GateResult {
	result := GateResult{Status: "ready"}
	joined := strings.ToLower(strings.Join(plan, "\n"))
	if len(requirements) == 0 {
		result.Status = "needs_review"
		return result
	}
	for i, r := range requirements {
		id := ExtractSpecItemID(r)
		if id == "" {
			id = fmt.Sprintf("REQ-%02d", i+1)
		}
		if !strings.Contains(joined, strings.ToLower(id)) {
			result.Missing = append(result.Missing, id)
		}
	}
	if len(result.Missing) > 0 {
		result.Status = "incomplete"
	}
	return result
}

// ExecutionGate reports whether task execution has independent artifacts and remains on its approved revision.
func (s *Service) ExecutionGate(ctx context.Context, taskID string) (GateResult, error) {
	t, err := s.Get(ctx, taskID)
	if err != nil {
		return GateResult{}, err
	}
	switch t.Status {
	case domain.TaskRunning, domain.TaskVerifying:
	default:
		return GateResult{Status: "blocked", Missing: []string{"task is not in an executable state"}}, nil
	}
	if t.LatestRevisionID != "" && t.ApprovedRevisionID != "" && t.LatestRevisionID != t.ApprovedRevisionID {
		return GateResult{Status: "needs_review", Missing: []string{"current revision differs from approved revision"}}, nil
	}
	return GateResult{Status: "continue"}, nil
}

// VerificationGate requires stored tool/check results; narrative completion claims are ignored.
func (s *Service) VerificationGate(ctx context.Context, taskID string) (GateResult, error) {
	task, err := s.Get(ctx, taskID)
	if err != nil {
		return GateResult{}, err
	}
	execs, err := s.ListExecutions(ctx, taskID)
	if err != nil {
		return GateResult{}, err
	}
	if len(execs) == 0 {
		return GateResult{Status: "insufficient_evidence", Missing: []string{"no execution artifacts"}}, nil
	}
	latest := execs[0]
	if task.LatestRevisionID != "" && latest.RevisionID != task.LatestRevisionID {
		return GateResult{Status: "insufficient_evidence", Missing: []string{"verification results do not match the current task revision"}}, nil
	}
	result := GateResult{Status: "verified"}
	if len(latest.Checks) == 0 {
		return GateResult{Status: "insufficient_evidence", Missing: []string{"no verification checks recorded"}}, nil
	}
	for _, c := range latest.Checks {
		if !c.Ran {
			result.Missing = append(result.Missing, c.Name+": not run")
		} else if !c.Passed {
			result.Failed = append(result.Failed, c.Name)
		}
	}
	if len(result.Failed) > 0 {
		result.Status = "failed"
	} else if len(result.Missing) > 0 {
		result.Status = "insufficient_evidence"
	}
	return result, nil
}

// RecordGateEvidence records verifiable artifacts. Agent assertions alone are not accepted as evidence.
func (s *Service) RecordGateEvidence(ctx context.Context, in GateEvidence) (GateEvidence, error) {
	if strings.TrimSpace(in.TaskID) == "" || strings.TrimSpace(in.Gate) == "" || strings.TrimSpace(in.Status) == "" || strings.TrimSpace(in.Source) == "" || strings.TrimSpace(in.ArtifactRef) == "" {
		return GateEvidence{}, errors.New("task, gate, status, source, and artifact reference are required")
	}
	if in.Source == "agent_report" || in.Source == "assistant_text" {
		return GateEvidence{}, errors.New("agent statements are not execution evidence")
	}
	if in.Status != "passed" && in.Status != "failed" && in.Status != "present" {
		return GateEvidence{}, errors.New("invalid evidence status")
	}
	t, err := s.Get(ctx, in.TaskID)
	if err != nil {
		return GateEvidence{}, err
	}
	if in.Gate == "acceptance" && t.LatestRevisionID == "" {
		return GateEvidence{}, errors.New("acceptance evidence requires a current verified task revision")
	}
	if t.LatestRevisionID != "" && in.RevisionID != t.LatestRevisionID {
		return GateEvidence{}, errors.New("evidence must refer to the current task revision")
	}
	in.ID = domain.NewID("gate")
	in.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.store.DB().ExecContext(ctx, `INSERT INTO task_gate_evidence(id,task_id,criterion_id,gate,status,source,artifact_ref,detail,revision_id,created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, in.ID, in.TaskID, in.CriterionID, in.Gate, in.Status, in.Source, in.ArtifactRef, in.Detail, in.RevisionID, in.CreatedAt)
	if err == nil {
		s.RecordEvent(ctx, in.TaskID, "", "gate_evidence", fmt.Sprintf("Evidence recorded for %s (%s)", in.CriterionID, in.Status))
	}
	return in, err
}

func (s *Service) AcceptanceReadiness(ctx context.Context, taskID string) (AcceptanceGate, error) {
	t, err := s.Get(ctx, taskID)
	if err != nil {
		return AcceptanceGate{}, err
	}
	result := AcceptanceGate{Status: "accepted"}
	if len(t.AcceptanceCriteria) == 0 {
		return result, nil
	}
	for i, criterion := range t.AcceptanceCriteria {
		id := ExtractSpecItemID(criterion)
		if id == "" {
			id = fmt.Sprintf("AC-%02d", i+1)
		}
		item := CriterionGate{CriterionID: id, Criterion: criterion, Status: "incomplete"}
		if t.LatestRevisionID == "" {
			result.Missing = append(result.Missing, id)
			result.Criteria = append(result.Criteria, item)
			result.Status = "incomplete"
			continue
		}
		rows, qerr := s.store.DB().QueryContext(ctx, `SELECT id,task_id,criterion_id,gate,status,source,artifact_ref,detail,revision_id,created_at FROM task_gate_evidence WHERE task_id=? AND criterion_id=? AND gate='acceptance' ORDER BY created_at DESC`, taskID, id)
		if qerr != nil {
			return AcceptanceGate{}, qerr
		}
		for rows.Next() {
			var e GateEvidence
			if qerr = rows.Scan(&e.ID, &e.TaskID, &e.CriterionID, &e.Gate, &e.Status, &e.Source, &e.ArtifactRef, &e.Detail, &e.RevisionID, &e.CreatedAt); qerr != nil {
				rows.Close()
				return AcceptanceGate{}, qerr
			}
			if (t.LatestRevisionID == "" || e.RevisionID == t.LatestRevisionID) && strings.TrimSpace(e.ArtifactRef) != "" {
				item.Evidence = append(item.Evidence, e)
			}
		}
		rows.Close()
		passed := false
		for _, e := range item.Evidence {
			if e.Status == "failed" {
				item.Status = "failed"
				break
			}
			if e.Status == "passed" {
				passed = true
			}
		}
		if item.Status != "failed" && passed {
			item.Status = "passed"
		}
		if item.Status != "passed" {
			result.Missing = append(result.Missing, id)
			if item.Status == "failed" {
				result.Status = "rejected"
			} else if result.Status != "rejected" {
				result.Status = "incomplete"
			}
		}
		result.Criteria = append(result.Criteria, item)
	}
	return result, nil
}

// Prevents task completion without one current, criterion-specific artifact for every mandatory criterion.
func checkAcceptanceTransitionTx(ctx context.Context, tx *sql.Tx, id string) error {
	var rawCriteria, revision string
	if err := tx.QueryRowContext(ctx, `SELECT acceptance_criteria_json,latest_revision_id FROM tasks WHERE id=?`, id).Scan(&rawCriteria, &revision); err != nil {
		return err
	}
	var criteria []string
	if err := json.Unmarshal([]byte(rawCriteria), &criteria); err != nil {
		return err
	}
	if len(criteria) == 0 {
		return nil
	}
	if revision == "" {
		return errors.New("acceptance gate incomplete: no current verified task revision")
	}
	var missing []string
	for i, c := range criteria {
		criterionID := ExtractSpecItemID(c)
		if criterionID == "" {
			criterionID = fmt.Sprintf("AC-%02d", i+1)
		}
		var passed, failed int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(CASE WHEN status='passed' THEN 1 ELSE 0 END),0),COALESCE(SUM(CASE WHEN status='failed' THEN 1 ELSE 0 END),0) FROM task_gate_evidence WHERE task_id=? AND criterion_id=? AND gate='acceptance' AND revision_id=? AND artifact_ref<>''`, id, criterionID, revision).Scan(&passed, &failed); err != nil {
			return err
		}
		if failed > 0 {
			return fmt.Errorf("acceptance gate rejected: criterion %s has failed evidence", criterionID)
		}
		if passed == 0 {
			missing = append(missing, criterionID)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("acceptance gate incomplete: missing criterion evidence (%s)", strings.Join(missing, ", "))
	}
	return nil
}
