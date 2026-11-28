package execution

// Autonomy budget accounting, stagnation/oscillation detection, and scoped correction packets.
// Adapted from pair-mailbox (commit bea6f30acf903a07b6b3a49f00eb5d3a2b658fcd, budget.py)
// and TALOS (commit e08b8192ce094a39531daa2447014c2609af459d, src/revision.rs).

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/review"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
)

const (
	defaultMaxLLMCallsPerTask = 24
	defaultMaxTokensPerTask   = 250000
)

// AutonomyBudget tracks bounded correction iterations, LLM calls, tokens, and elapsed duration.
type AutonomyBudget struct {
	MaxCorrections  int
	CorrectionsUsed int
	MaxLLMCalls     int
	LLMCallsUsed    int
	MaxTokens       int
	TokensUsed      int
	TokensUnknown   bool
	PriorElapsed    time.Duration
	StartedAt       time.Time
	MaxDuration     time.Duration
}

func newAutonomyBudget(t tasks.Task, maxLLMCalls, maxTokens int, maxDuration time.Duration) *AutonomyBudget {
	maxCorr := t.MaxCorrections
	if maxCorr < 0 {
		maxCorr = 0
	}
	if maxLLMCalls <= 0 {
		maxLLMCalls = defaultMaxLLMCallsPerTask
	}
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokensPerTask
	}
	return &AutonomyBudget{
		MaxCorrections:  maxCorr,
		CorrectionsUsed: t.CorrectionCount,
		MaxLLMCalls:     maxLLMCalls,
		LLMCallsUsed:    t.LLMCallsUsed,
		MaxTokens:       maxTokens,
		TokensUsed:      t.TokensUsed,
		TokensUnknown:   t.TokensUnknown,
		PriorElapsed:    time.Duration(t.ElapsedSeconds) * time.Second,
		StartedAt:       time.Now().UTC(),
		MaxDuration:     maxDuration,
	}
}

func (b *AutonomyBudget) RecordLLM(calls, tokens int) {
	b.LLMCallsUsed += calls
	b.TokensUsed += tokens
}

// RecordExternalUnknownTokens marks that an external CLI execution occurred whose token usage is not reported.
func (b *AutonomyBudget) RecordExternalUnknownTokens() {
	b.TokensUnknown = true
}

// Elapsed returns cumulative elapsed execution duration across restarts/switches.
func (b *AutonomyBudget) Elapsed() time.Duration {
	return b.PriorElapsed + time.Since(b.StartedAt)
}

// ExecutionExhaustionReason checks ceilings that apply while an attempt is actively executing.
// CorrectionsUsed == MaxCorrections is allowed during the final scheduled correction attempt.
func (b *AutonomyBudget) ExecutionExhaustionReason() string {
	if b.CorrectionsUsed > b.MaxCorrections {
		return fmt.Sprintf("correction budget exhausted (%d/%d corrections used)", b.CorrectionsUsed, b.MaxCorrections)
	}
	if b.LLMCallsUsed >= b.MaxLLMCalls {
		return fmt.Sprintf("LLM call budget exhausted (%d/%d calls used)", b.LLMCallsUsed, b.MaxLLMCalls)
	}
	if b.TokensUsed >= b.MaxTokens {
		return fmt.Sprintf("token budget exhausted (%d/%d tokens used)", b.TokensUsed, b.MaxTokens)
	}
	if b.MaxDuration > 0 && b.Elapsed() >= b.MaxDuration {
		return fmt.Sprintf("duration budget exhausted (%s)", b.MaxDuration)
	}
	return ""
}

// ExhaustionReason returns a non-empty reason if any autonomy ceiling has been reached for scheduling another correction.
func (b *AutonomyBudget) ExhaustionReason() string {
	if b.CorrectionsUsed >= b.MaxCorrections {
		return fmt.Sprintf("correction budget exhausted (%d/%d corrections used)", b.CorrectionsUsed, b.MaxCorrections)
	}
	return b.ExecutionExhaustionReason()
}

// StagnationTracker detects unchanged patches, A->B->A oscillations, and repeating Critic findings.
type StagnationTracker struct {
	seenPatchHashes     []string
	lastFindingsDigest  string
	repeatedFindingRuns int
}

func seedStagnationFromHistory(prevExecs []tasks.Execution, prevReviews []review.StoredReview) *StagnationTracker {
	st := &StagnationTracker{}
	// prevExecs is newest-first; collect oldest-first non-empty patch hashes
	for i := len(prevExecs) - 1; i >= 0; i-- {
		if prevExecs[i].PatchSHA256 != "" {
			st.seenPatchHashes = append(st.seenPatchHashes, prevExecs[i].PatchSHA256)
		}
	}
	if len(prevReviews) > 0 && len(prevReviews[0].Findings) > 0 {
		st.lastFindingsDigest = computeFindingsDigest(prevReviews[0].Findings)
		st.repeatedFindingRuns = 1
	}
	return st
}

// ObserveAttempt checks whether the latest patch hash stagnated or oscillated back to an earlier state.
// Only checks after at least one prior attempt exists.
func (s *StagnationTracker) ObservePatch(patchSHA256 string) (reason string, ok bool) {
	if patchSHA256 == "" {
		return "", true
	}
	n := len(s.seenPatchHashes)
	if n > 0 {
		if s.seenPatchHashes[n-1] == patchSHA256 {
			return fmt.Sprintf("stagnation detected: patch_sha256 unchanged (%s) after correction", patchSHA256), false
		}
		for i := 0; i < n-1; i++ {
			if s.seenPatchHashes[i] == patchSHA256 {
				return fmt.Sprintf("oscillation detected (A->B->A): patch_sha256 reverted to earlier revision hash %s", patchSHA256), false
			}
		}
	}
	s.seenPatchHashes = append(s.seenPatchHashes, patchSHA256)
	return "", true
}

// ObserveFindings checks whether the exact same blocking findings repeat after a patch attempt.
func (s *StagnationTracker) ObserveFindings(findings []review.Finding) (reason string, ok bool) {
	if len(findings) == 0 {
		s.lastFindingsDigest = ""
		s.repeatedFindingRuns = 0
		return "", true
	}
	sig := computeFindingsDigest(findings)
	if sig == s.lastFindingsDigest && sig != "" {
		s.repeatedFindingRuns++
		if s.repeatedFindingRuns >= 2 {
			return fmt.Sprintf("repeated unresolved Critic findings across consecutive correction iterations (%d finding(s))", len(findings)), false
		}
	} else {
		s.lastFindingsDigest = sig
		s.repeatedFindingRuns = 1
	}
	return "", true
}

func computeFindingsDigest(findings []review.Finding) string {
	parts := make([]string, 0, len(findings))
	for _, f := range findings {
		if f.Severity == review.SeverityBlocker || f.Severity == review.SeverityMajor {
			parts = append(parts, fmt.Sprintf("%s|%s|%s|%s", f.Severity, f.Path, f.CriterionID, strings.TrimSpace(f.Reason)))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:])
}

// buildCorrectionPrompt constructs a tightly scoped correction packet for the Writer containing ONLY
// the agreed specification, current revision identity, failed checks, and open Critic findings
// (never full conversation history or AKES secrets).
func buildCorrectionPrompt(
	t tasks.Task,
	wsDir string,
	projRules string,
	correctionNum int,
	snap git.RevisionSnapshot,
	failedChecks []tasks.Check,
	rev *review.StoredReview,
	redactor *security.Redactor,
) string {
	var sb strings.Builder
	sb.WriteString(buildAgentPrompt(t, wsDir, projRules))
	fmt.Fprintf(&sb, "\n## Correction Packet (Iteration %d of %d)\n", correctionNum, t.MaxCorrections)
	if snap.RevisionID != "" {
		fmt.Fprintf(&sb, "- Current Revision ID: %s\n", snap.RevisionID)
	}
	if snap.PatchSHA256 != "" {
		fmt.Fprintf(&sb, "- Current Patch SHA-256: %s\n", snap.PatchSHA256)
	}

	var badChecks []tasks.Check
	for _, c := range failedChecks {
		if c.Ran && !c.Passed {
			badChecks = append(badChecks, c)
		}
	}
	if len(badChecks) > 0 {
		sb.WriteString("\n### Failed Deterministic Checks (Must Fix)\n")
		for _, c := range badChecks {
			details := c.Details
			if redactor != nil {
				details = redactor.Redact(details)
			}
			fmt.Fprintf(&sb, "- %s: %s\n", c.Name, details)
		}
	}

	if rev != nil {
		fmt.Fprintf(&sb, "\n### Critic Review Feedback (%s)\nSummary: %s\n", rev.Decision, rev.Summary)
		if len(rev.Criteria) > 0 {
			for _, cr := range rev.Criteria {
				if cr.Status == review.CriterionFailed || cr.Status == review.CriterionNotVerified {
					fmt.Fprintf(&sb, "- Criterion %s (%s): %s\n", cr.ID, cr.Status, cr.Evidence)
				}
			}
		}
		if len(rev.Findings) > 0 {
			sb.WriteString("Open Findings:\n")
			for _, f := range rev.Findings {
				loc := f.Path
				if f.Line > 0 {
					loc = fmt.Sprintf("%s:%d", f.Path, f.Line)
				}
				fmt.Fprintf(&sb, "- [%s] %s (%s) %s: %s\n", f.ID, f.Severity, loc, f.CriterionID, f.Reason)
			}
		}
	}
	sb.WriteString("\nFix ONLY the open findings and failed checks within the allowed scope. Do not modify unrelated files or weaken tests.\n")
	return sb.String()
}
