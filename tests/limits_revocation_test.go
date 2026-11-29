package tests

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/AVP-Dev/akes/internal/app"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
)

func TestPerUserAttachmentStorageQuotaAndAtomicConcurrentTasks(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	ctx := context.Background()
	h, _ := security.HashPassword("limits-test-secret-15")
	alice, err := application.Users.CreateFirstAdmin(ctx, "alice", h, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	// Set per-user limits: 1 concurrent task, 100 bytes attachment storage quota.
	if err := application.Users.SetLimits(ctx, alice.ID, 1, 100); err != nil {
		t.Fatal(err)
	}
	alice, err = application.Users.GetByID(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	aliceCtx := domain.WithUser(ctx, alice)

	// 1. Per-user attachment storage quota (100 bytes)
	if _, err := application.Attachments.Save(aliceCtx, "", "", "a.txt", bytes.NewReader(bytes.Repeat([]byte("a"), 80))); err != nil {
		t.Fatalf("first upload within quota failed: %v", err)
	}
	if _, err := application.Attachments.Save(aliceCtx, "", "", "b.txt", bytes.NewReader(bytes.Repeat([]byte("b"), 40))); err == nil {
		t.Fatal("NEW-G7-004 / DEF-G7-012: second upload exceeded per-user MaxStorageBytes=100 but succeeded!")
	}

	// 2. Atomic MaxConcurrentTasks=1 under concurrent ApproveAndEnqueue calls
	var taskIDs []string
	for i := 0; i < 4; i++ {
		tsk, err := application.Tasks.CreateDraft(aliceCtx, tasks.DraftInput{
			Title:         fmt.Sprintf("Concurrent %d", i),
			Description:   "test",
			AssignedAgent: "native",
		})
		if err != nil {
			t.Fatal(err)
		}
		taskIDs = append(taskIDs, tsk.ID)
	}

	var okCount atomic.Int32
	var wg sync.WaitGroup
	for _, tid := range taskIDs {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if _, err := application.Tasks.ApproveAndEnqueue(aliceCtx, id, "alice", "go", false); err == nil {
				okCount.Add(1)
			}
		}(tid)
	}
	wg.Wait()
	if okCount.Load() != 1 {
		t.Fatalf("NEW-G7-004 / DEF-G7-012: expected exactly 1 approved task under MaxConcurrentTasks=1, got %d", okCount.Load())
	}
}
