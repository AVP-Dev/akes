package tasks

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
	"github.com/AVP-Dev/akes/internal/users"
)

func TestTaskRequestApprovalAutoGrantsOnlyExactDirectTaskSpec(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	user, err := users.NewStore(store).CreateUser(context.Background(), "intent-user", domain.RoleUser, "test-hash", false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	projectID, conversationID := "intent-project", "intent-conversation"
	if _, err := store.DB().Exec(`INSERT INTO projects(id,user_id,name,slug,local_path,default_branch,last_sync_status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`, projectID, user.ID, "Intent Project", "intent-project", t.TempDir(), "main", "registered", now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO conversations(id,project_id,title,created_at,updated_at,user_id) VALUES(?,?,?,?,?,?)`, conversationID, projectID, "Implement feature", now, now, user.ID); err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithUser(context.Background(), user)
	ctx = domain.WithConversationID(ctx, conversationID)
	ctx = domain.WithExecutionScopeID(ctx, "implementation-scope")
	ctx = tools.WithDirectUserIntent(ctx, true)
	ctx = tools.WithTurnRequest(ctx, "Implement the requested feature and run its tests.")
	approvalService := approvals.NewService(store)
	taskService := NewService(store, approvalService)
	task, err := taskService.CreateDraft(ctx, DraftInput{
		ProjectID: projectID, ConversationID: conversationID,
		Title: "Implement requested feature", Description: "Implement the directly requested feature in the isolated project worktree.",
		Requirements:       []string{"Implement the requested behavior"},
		AcceptanceCriteria: []string{"The targeted tests pass"}, AllowedScope: []string{"internal/feature.go", "internal/feature_test.go"},
		BaseCommitSHA: "0123456789abcdef",
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry(8192, nil, security.NewRedactor(), store)
	if err := RegisterTools(reg, taskService); err != nil {
		t.Fatal(err)
	}
	result := reg.Execute(ctx, "task.request_approval", `{"task_id":"`+task.ID+`"}`)
	if !result.OK {
		t.Fatalf("direct task request failed: %s", result.Error)
	}
	var response struct {
		Status              string `json:"status"`
		AuthorizationSource string `json:"authorization_source"`
		ApprovedSpecHash    string `json:"approved_spec_hash"`
		SandboxRequired     bool   `json:"sandbox_required"`
		PublicationAllowed  bool   `json:"publication_authorized"`
	}
	if err := json.Unmarshal([]byte(result.Output), &response); err != nil {
		t.Fatal(err)
	}
	if response.Status != "queued" || response.AuthorizationSource != "direct_user_request" || response.ApprovedSpecHash != task.SpecHash || !response.SandboxRequired || response.PublicationAllowed {
		t.Fatalf("direct request did not produce only the exact sandboxed task grant: %+v", response)
	}
	queued, err := taskService.Get(ctx, task.ID)
	if err != nil || queued.Status != domain.TaskQueued {
		t.Fatalf("task was not queued: task=%+v err=%v", queued, err)
	}
	grant, err := approvalService.Verify(ctx, task.ID, task.SpecHash, domain.AccessExecute)
	if err != nil || grant.GrantedBy != user.ID || !strings.Contains(grant.Note, "authorization_source=direct_user_request") || !strings.Contains(grant.Note, "request_sha256=") || !strings.Contains(grant.Note, "sandbox required") {
		t.Fatalf("missing auditable spec-bound direct authorization: grant=%+v err=%v", grant, err)
	}
}

func TestTaskRequestApprovalDiscussionRemainsHumanReviewed(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	user, err := users.NewStore(store).CreateUser(context.Background(), "discussion-user", domain.RoleUser, "test-hash", false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	conversationID := "discussion-conversation"
	if _, err := store.DB().Exec(`INSERT INTO conversations(id,title,created_at,updated_at,user_id) VALUES(?,?,?,?,?)`, conversationID, "Discuss implementation", now, now, user.ID); err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithUser(context.Background(), user)
	ctx = domain.WithConversationID(ctx, conversationID)
	ctx = domain.WithExecutionScopeID(ctx, "discussion-scope")
	ctx = tools.WithDirectUserIntent(ctx, true)
	ctx = tools.WithTurnRequest(ctx, "How should I implement this feature?")
	taskService := NewService(store, approvals.NewService(store))
	task, err := taskService.CreateDraft(ctx, DraftInput{
		ConversationID: conversationID, Title: "Possible implementation", Description: "A draft task for later review.",
		BaseCommitSHA: "0123456789abcdef", AllowedScope: []string{"internal/feature.go"}, AcceptanceCriteria: []string{"Behavior verified"},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), store)
	if err := RegisterTools(reg, taskService); err != nil {
		t.Fatal(err)
	}
	result := reg.Execute(ctx, "task.request_approval", `{"task_id":"`+task.ID+`"}`)
	if !result.OK {
		t.Fatalf("task submission failed: %s", result.Error)
	}
	updated, err := taskService.Get(ctx, task.ID)
	if err != nil || updated.Status != domain.TaskAwaitingApproval {
		t.Fatalf("discussion unexpectedly auto-approved: task=%+v err=%v", updated, err)
	}
	if _, err := (approvals.NewService(store)).Verify(ctx, task.ID, task.SpecHash, domain.AccessExecute); err == nil {
		t.Fatal("discussion created an execution approval")
	}
}
