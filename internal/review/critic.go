package review

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
)

const maxCriticDiffBytes = 48 * 1024

// Critic evaluates workspace revisions in an isolated LLM context against the immutable
// task specification, deterministic check outputs, and canonical diff.
type Critic struct {
	llmMgr         *llm.Manager
	customProvider llm.Provider
	store          *Store
	redactor       *security.Redactor
}

// NewCritic builds an AKES Critic evaluator backed by llmMgr (or optional customProvider) and Store.
func NewCritic(llmMgr *llm.Manager, store *Store, redactor *security.Redactor) *Critic {
	if redactor == nil {
		redactor = security.NewRedactor()
	}
	return &Critic{
		llmMgr:   llmMgr,
		store:    store,
		redactor: redactor,
	}
}

// SetProvider overrides the LLM provider used for Critic reviews (optional separate reviewer profile/mock).
func (c *Critic) SetProvider(p llm.Provider) {
	c.customProvider = p
}

// Store returns the backing review Store.
func (c *Critic) Store() *Store {
	return c.store
}

// ReviewInput supplies all authoritative facts needed for an independent Critic review.
type ReviewInput struct {
	Task                tasks.Task
	ExecutionID         string
	Snapshot            git.RevisionSnapshot
	Checks              []tasks.Check
	TestOrConfigTouched []string
	DeterministicPassed bool
	ProjectRules        string
}

// ReviewResultWithMetrics adds token/call accounting to StoredReview for autonomy budget tracking.
type ReviewResultWithMetrics struct {
	Review   StoredReview
	LLMCalls int
	Tokens   int
}

func (c *Critic) resolveProvider(ctx context.Context, in ReviewInput) (llm.Provider, error) {
	if c.customProvider != nil {
		return c.customProvider, nil
	}
	if c.llmMgr != nil {
		res, err := c.llmMgr.ResolveForRole(ctx, llm.RoleTarget{
			Role:           "critic",
			ProjectID:      in.Task.ProjectID,
			ConversationID: in.Task.ConversationID,
			TaskID:         in.Task.ID,
		})
		if err != nil {
			return nil, err
		}
		return res.Provider, nil
	}
	return nil, llm.ErrAPIKeyMissing
}

// EvaluateAndSave runs Critic in a clean isolated LLM context, strictly validates the JSON contract,
// retries once on malformed contract responses, persists to SQLite, and fails closed on validation errors.
func (c *Critic) EvaluateAndSave(ctx context.Context, in ReviewInput) (ReviewResultWithMetrics, error) {
	prov, provErr := c.resolveProvider(ctx, in)
	if provErr != nil || prov == nil {
		if provErr == nil {
			provErr = llm.ErrAPIKeyMissing
		}
		return ReviewResultWithMetrics{}, provErr
	}

	requiredIDs := extractAllRequiredIDs(in.Task)
	valInput := ValidationInput{
		TaskID:              in.Task.ID,
		SpecHash:            in.Task.SpecHash,
		RevisionID:          in.Snapshot.RevisionID,
		RequiredCriteriaIDs: requiredIDs,
		ChangedPaths:        in.Snapshot.ChangedPaths,
		AllowedScope:        in.Task.AllowedScope,
		DeterministicPassed: in.DeterministicPassed,
	}

	sysPrompt := buildCriticSystemPrompt()
	userPrompt := c.buildCriticUserPrompt(in, requiredIDs)

	msgs := []llm.Message{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: userPrompt},
	}

	modelID := prov.Profile().ModelID
	var metrics ReviewResultWithMetrics

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := prov.Chat(ctx, llm.ChatRequest{
			Model:           modelID,
			Messages:        msgs,
			MaxOutputTokens: 2048,
		})
		metrics.LLMCalls++
		metrics.Tokens += resp.Usage.TotalTokens
		if err != nil {
			return metrics, err
		}

		validated, valErr := ValidateReviewJSON(resp.Content, valInput)
		if valErr == nil {
			redactedRaw := c.redactor.Redact(resp.Content)
			stored := StoredReview{
				TaskID:        in.Task.ID,
				ExecutionID:   in.ExecutionID,
				SpecHash:      in.Task.SpecHash,
				RevisionID:    in.Snapshot.RevisionID,
				Decision:      validated.Result.Decision,
				Summary:       c.redactor.Redact(validated.Result.Summary),
				Criteria:      validated.Result.Criteria,
				Findings:      validated.ActiveFindings,
				BacklogNotes:  validated.BacklogNotes,
				ReviewerModel: modelID,
				RawJSON:       redactedRaw,
			}
			if c.store != nil {
				saved, sErr := c.store.Save(ctx, stored)
				if sErr != nil {
					return metrics, sErr
				}
				stored = saved
			}
			metrics.Review = stored
			return metrics, nil
		}

		lastErr = valErr
		msgs = append(msgs,
			llm.Message{Role: "assistant", Content: resp.Content},
			llm.Message{
				Role: "user",
				Content: fmt.Sprintf("Your previous review JSON was rejected by server validation: %s\nReturn ONLY raw valid JSON matching schema_version=1, exact task_id=%q, spec_hash=%q, revision_id=%q, and covering ALL mandatory criteria IDs %v.",
					valErr.Error(), in.Task.ID, in.Task.SpecHash, in.Snapshot.RevisionID, requiredIDs),
			},
		)
	}
	return metrics, lastErr
}

func extractAllRequiredIDs(t tasks.Task) []string {
	var ids []string
	seen := make(map[string]bool)
	for _, r := range t.Requirements {
		if id := tasks.ExtractSpecItemID(r); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, a := range t.AcceptanceCriteria {
		if id := tasks.ExtractSpecItemID(a); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

func buildCriticSystemPrompt() string {
	return `You are AKES Critic, an independent code and specification reviewer operating in an isolated context.
NEVER trust claims made by the writer/executor. Verify against the ground-truth checks, changed paths, and canonical diff.
Respond with ONLY a single JSON object (no prose outside JSON, no extra fields) conforming strictly to:
{
  "schema_version": 1,
  "task_id": "<exact task_id>",
  "spec_hash": "<exact spec_hash>",
  "revision_id": "<exact revision_id>",
  "decision": "approve" | "request_changes" | "blocked",
  "criteria": [
    {"id": "REQ-01", "status": "passed|failed|not_verified|not_applicable", "evidence": "concrete observation"}
  ],
  "findings": [
    {"id": "F-01", "severity": "blocker|major|minor|note", "path": "relative/file.go", "line": 10, "reason": "what is wrong and why", "criterion_id": "AC-01"}
  ],
  "summary": "concise technical verdict"
}
Rules:
1. You MUST include an entry in "criteria" for EVERY REQ-XX and AC-XX ID listed in the task specification.
2. You MUST NOT output "approve" if any deterministic check failed, any test was weakened/deleted, any forbidden action was violated, or any blocker/major defect exists.
3. Paths in "findings" must be relative (never absolute, no "..", no ".git").`
}

func (c *Critic) buildCriticUserPrompt(in ReviewInput, requiredIDs []string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Review Target:\n- task_id: %s\n- spec_hash: %s\n- revision_id: %s\n- patch_sha256: %s\n- deterministic_passed: %v\n",
		in.Task.ID, in.Task.SpecHash, in.Snapshot.RevisionID, in.Snapshot.PatchSHA256, in.DeterministicPassed)
	fmt.Fprintf(&sb, "- mandatory_criteria_ids: %v\n\n", requiredIDs)

	fmt.Fprintf(&sb, "## Task Specification\nTitle: %s\nDescription: %s\n", in.Task.Title, in.Task.Description)
	if len(in.Task.Requirements) > 0 {
		sb.WriteString("Requirements:\n")
		for _, r := range in.Task.Requirements {
			fmt.Fprintf(&sb, "- %s\n", r)
		}
	}
	if len(in.Task.AcceptanceCriteria) > 0 {
		sb.WriteString("Acceptance Criteria:\n")
		for _, a := range in.Task.AcceptanceCriteria {
			fmt.Fprintf(&sb, "- %s\n", a)
		}
	}
	if len(in.Task.Constraints) > 0 {
		sb.WriteString("Constraints:\n")
		for _, con := range in.Task.Constraints {
			fmt.Fprintf(&sb, "- %s\n", con)
		}
	}
	if len(in.Task.ForbiddenActions) > 0 {
		sb.WriteString("Forbidden Actions:\n")
		for _, f := range in.Task.ForbiddenActions {
			fmt.Fprintf(&sb, "- %s\n", f)
		}
	}
	if len(in.Task.AllowedScope) > 0 {
		fmt.Fprintf(&sb, "Allowed Scope: %v\n", in.Task.AllowedScope)
	}
	if in.ProjectRules != "" {
		fmt.Fprintf(&sb, "\n## Project Rules\n%s\n", c.redactor.Redact(in.ProjectRules))
	}

	sb.WriteString("\n## Deterministic Checks (Ground Truth)\n")
	checksJSON, _ := json.MarshalIndent(in.Checks, "", "  ")
	sb.WriteString(c.redactor.Redact(string(checksJSON)))
	sb.WriteByte('\n')

	if len(in.TestOrConfigTouched) > 0 {
		fmt.Fprintf(&sb, "\nALERT: Tests, dependencies, or CI configuration files modified: %v — verify they were NOT weakened or tampered with!\n", in.TestOrConfigTouched)
	}

	fmt.Fprintf(&sb, "\n## Changed Paths (%d)\n", len(in.Snapshot.ChangedPaths))
	for _, p := range in.Snapshot.ChangedPaths {
		if security.IsSensitivePath(p) {
			fmt.Fprintf(&sb, "- %s [SENSITIVE CONTENT WITHHELD]\n", p)
		} else {
			fmt.Fprintf(&sb, "- %s\n", p)
		}
	}

	sb.WriteString("\n## Canonical Patch (Redacted)\n```diff\n")
	patch := c.redactor.Redact(in.Snapshot.Patch)
	if len(patch) > maxCriticDiffBytes {
		patch = patch[:maxCriticDiffBytes] + "\n... [diff excerpt truncated for LLM context; canonical revision_id hashed full patch]"
	}
	sb.WriteString(patch)
	sb.WriteString("\n```\n")
	return sb.String()
}
