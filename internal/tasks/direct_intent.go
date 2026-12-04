package tasks

import (
	"strings"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/tools"
)

// directImplementationIntent recognizes an affirmative implementation request in the current
// authenticated user turn. It deliberately rejects discussion/plan requests and explicit gates.
func directImplementationIntent(request string) bool {
	text := strings.ToLower(strings.Join(strings.Fields(request), " "))
	if text == "" {
		return false
	}
	for _, phrase := range []string{
		"how do i", "how to", "how should", "what if", "explain", "describe", "brainstorm", "plan only",
		"как реализовать", "как исправить", "как добавить", "объясни", "расскажи", "обсудим", "составь план",
		"не реализуй", "не исправляй", "не добавляй", "не меняй", "не вноси изменения",
		"do not implement", "don't implement", "do not change", "don't change", "only after approval", "after confirmation",
		"только после подтверждения", "только после одобрения", "сначала подтверди",
	} {
		if strings.Contains(text, phrase) {
			return false
		}
	}
	for _, verb := range []string{
		"implement", "build", "fix", "add", "change", "modify", "refactor", "finish", "complete", "proceed with implementation",
		"реализуй", "реализовать", "исправь", "исправить", "добавь", "добавить", "измени", "изменить", "поменяй", "поменять",
		"доделай", "доделать", "внеси изменения", "сделай", "приступай к реализации",
	} {
		if strings.Contains(text, verb) {
			return true
		}
	}
	return false
}

func directTaskGrantNote(binding tools.DirectIntentBinding) string {
	return binding.AuditMarker() + "; one task; execute scope bound to spec_hash; sandbox required"
}

func canAutoApproveDirectTask(ctxUserID, conversationID, executionScopeID string, task Task, request string) bool {
	if ctxUserID == "" || conversationID == "" || executionScopeID == "" || task.UserID != ctxUserID || task.ConversationID != conversationID || task.ExecutionScopeID != executionScopeID ||
		task.ProjectID == "" || task.BaseCommitSHA == "" || len(task.AllowedScope) == 0 || len(task.AcceptanceCriteria) == 0 ||
		task.AllowUnisolated || (task.Status != domain.TaskDraft && task.Status != domain.TaskAwaitingApproval) {
		return false
	}
	return directImplementationIntent(request)
}
