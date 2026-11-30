package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/AVP-Dev/akes/internal/domain"
	gitops "github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/tasks"
)

func (a *Application) handleTaskGates(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	task, err := a.Tasks.Get(r.Context(), id)
	if err != nil {
		http.Error(w, "task not found", http.StatusNotFound)
		return
	}
	if !taskVisibleTo(r, task.UserID) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	acceptance, err := a.Tasks.AcceptanceReadiness(r.Context(), id)
	if err != nil {
		http.Error(w, "acceptance gate unavailable", http.StatusInternalServerError)
		return
	}
	verification, err := a.Tasks.VerificationGate(r.Context(), id)
	if err != nil {
		http.Error(w, "verification gate unavailable", http.StatusInternalServerError)
		return
	}
	execution, err := a.Tasks.ExecutionGate(r.Context(), id)
	if err != nil {
		http.Error(w, "execution gate unavailable", http.StatusInternalServerError)
		return
	}
	planning := a.Tasks.PlanningGate(r.Context(), task.Requirements, []string{task.Description, task.Title})
	if a.Decision != nil && a.Decision.Enabled() {
		state := fmt.Sprintf("Requirements:\n%s\nTask plan:\n%s", strings.Join(task.Requirements, "\n"), task.Description)
		if result, e := a.Decide(r.Context(), "plan_completeness", state, "task_gate"); e == nil && !result.Uncertain && result.Status == "ok" {
			if result.Choice == "incomplete" && planning.Status == "ready" {
				planning.Status = "needs_review"
			}
			if result.Choice == "needs_review" {
				planning.Status = "needs_review"
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"planning": planning, "execution": execution, "verification": verification, "acceptance": acceptance})
}

func (a *Application) handleTaskEvidence(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CriterionID string `json:"criterion_id"`
		Artifact    string `json:"artifact"`
		Status      string `json:"status"`
		Detail      string `json:"detail"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&in); err != nil {
		http.Error(w, "invalid evidence request", http.StatusBadRequest)
		return
	}
	t, err := a.Tasks.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		http.Error(w, "task not found", http.StatusNotFound)
		return
	}
	if !taskVisibleTo(r, t.UserID) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if in.Status != "passed" && in.Status != "failed" {
		http.Error(w, "status must be passed or failed", http.StatusBadRequest)
		return
	}
	found := false
	for _, c := range t.AcceptanceCriteria {
		id := tasks.ExtractSpecItemID(c)
		if id == in.CriterionID {
			found = true
			break
		}
	}
	if !found {
		http.Error(w, "unknown acceptance criterion", http.StatusBadRequest)
		return
	}
	if t.WorktreePath == "" || t.LatestRevisionID == "" {
		http.Error(w, "task has no current verified workspace revision", http.StatusConflict)
		return
	}
	rel := filepath.Clean(filepath.FromSlash(strings.TrimSpace(in.Artifact)))
	if rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		http.Error(w, "artifact must be a relative workspace path", http.StatusBadRequest)
		return
	}
	var currentRevision string
	if _, statErr := os.Stat(filepath.Join(t.WorktreePath, ".git")); statErr == nil {
		snapshot, snapshotErr := a.Git.CaptureRevisionSnapshot(r.Context(), t.WorktreePath, t.BaseCommitSHA, gitops.DefaultMaxPatchBytes)
		if snapshotErr != nil {
			http.Error(w, "cannot verify current workspace revision", http.StatusConflict)
			return
		}
		currentRevision = snapshot.RevisionID
	} else {
		snapshot, snapshotErr := gitops.CaptureDirectorySnapshot(t.WorktreePath, gitops.DefaultMaxPatchBytes)
		if snapshotErr != nil {
			http.Error(w, "cannot verify current workspace revision", http.StatusConflict)
			return
		}
		currentRevision = snapshot.RevisionID
	}
	if currentRevision != t.LatestRevisionID {
		http.Error(w, "workspace changed after verification; rerun checks before recording evidence", http.StatusConflict)
		return
	}
	root, err := filepath.EvalSymlinks(t.WorktreePath)
	if err != nil {
		http.Error(w, "task workspace unavailable", http.StatusConflict)
		return
	}
	path, err := filepath.EvalSymlinks(filepath.Join(root, rel))
	if err != nil {
		http.Error(w, "artifact does not exist", http.StatusBadRequest)
		return
	}
	within, err := filepath.Rel(root, path)
	if err != nil || within == ".." || strings.HasPrefix(within, ".."+string(os.PathSeparator)) {
		http.Error(w, "artifact escapes task workspace", http.StatusBadRequest)
		return
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 100<<20 {
		http.Error(w, "evidence must be a regular file no larger than 100 MiB", http.StatusBadRequest)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "cannot read evidence artifact", http.StatusInternalServerError)
		return
	}
	h := sha256.New()
	_, err = io.Copy(h, io.LimitReader(f, 100<<20+1))
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		http.Error(w, "cannot hash evidence artifact", http.StatusInternalServerError)
		return
	}
	artifactRef := fmt.Sprintf("%s sha256:%s", filepath.ToSlash(within), hex.EncodeToString(h.Sum(nil)))
	evidence, err := a.Tasks.RecordGateEvidence(r.Context(), tasks.GateEvidence{TaskID: t.ID, CriterionID: in.CriterionID, Gate: "acceptance", Status: in.Status, Source: "user_artifact_review", ArtifactRef: artifactRef, Detail: in.Detail, RevisionID: t.LatestRevisionID})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, evidence)
}

func taskVisibleTo(r *http.Request, owner string) bool {
	u := domain.UserFromContext(r.Context())
	return u != nil && (u.Role == domain.RoleAdmin || owner == u.ID)
}
