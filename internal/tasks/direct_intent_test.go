package tasks

import (
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
)

func TestDirectImplementationIntentAndTaskBounds(t *testing.T) {
	for _, request := range []string{
		"Implement the requested feature in this project.",
		"Пожалуйста, доделай и проверь задачу.",
		"Fix the bug; add regression tests.",
	} {
		if !directImplementationIntent(request) {
			t.Errorf("direct implementation request was not recognized: %q", request)
		}
	}
	for _, request := range []string{
		"How should I implement this feature?",
		"Объясни, как исправить эту ошибку.",
		"Составь план реализации, но код не меняй.",
		"Do not implement this until after confirmation.",
		"Это просто вопрос, ничего не исправляй.",
	} {
		if directImplementationIntent(request) {
			t.Errorf("discussion, negated, or gated request authorized execution: %q", request)
		}
	}

	task := Task{
		UserID: "user-1", ConversationID: "conv-1", ExecutionScopeID: "scope-1", ProjectID: "project-1", BaseCommitSHA: "abc123",
		AllowedScope: []string{"internal/feature.go"}, AcceptanceCriteria: []string{"Tests pass"},
		Status: domain.TaskDraft,
	}
	if !canAutoApproveDirectTask("user-1", "conv-1", "scope-1", task, "Implement the requested feature.") {
		t.Fatal("complete current-user project task should be eligible for exact spec-bound authorization")
	}
	for name, mutate := range map[string]func(*Task){
		"wrong owner":           func(t *Task) { t.UserID = "other" },
		"wrong conversation":    func(t *Task) { t.ConversationID = "other" },
		"wrong execution scope": func(t *Task) { t.ExecutionScopeID = "other" },
		"missing project":       func(t *Task) { t.ProjectID = "" },
		"missing commit pin":    func(t *Task) { t.BaseCommitSHA = "" },
		"missing scope":         func(t *Task) { t.AllowedScope = nil },
		"missing criteria":      func(t *Task) { t.AcceptanceCriteria = nil },
		"unisolated":            func(t *Task) { t.AllowUnisolated = true },
		"wrong state":           func(t *Task) { t.Status = domain.TaskCompleted },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := task
			candidate.AllowedScope = append([]string(nil), task.AllowedScope...)
			candidate.AcceptanceCriteria = append([]string(nil), task.AcceptanceCriteria...)
			mutate(&candidate)
			if canAutoApproveDirectTask("user-1", "conv-1", "scope-1", candidate, "Implement the requested feature.") {
				t.Fatalf("unsafe task state %q was auto-approved", name)
			}
		})
	}
}
