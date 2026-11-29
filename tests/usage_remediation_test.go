package tests

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/usage"
	"github.com/AVP-Dev/akes/internal/users"
)

func TestBudgetJointUserAndConnectionAndRestartPersistence(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "akes.db")
	st, err := storage.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	uStore := users.NewStore(st)
	ctx := context.Background()
	h, _ := security.HashPassword("usage-test-secret-15")
	alice, err := uStore.CreateFirstAdmin(ctx, "alice", h, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	aliceCtx := domain.WithUser(ctx, alice)
	usg := usage.NewStore(st)

	// User budget: max 1 request; Connection budget: max 10 requests.
	if err := usg.SetBudget(aliceCtx, usage.Budget{ConnectionID: "", MaxRequests: 1}); err != nil {
		t.Fatal(err)
	}
	if err := usg.SetBudget(aliceCtx, usage.Budget{ConnectionID: "conn_1", MaxRequests: 10}); err != nil {
		t.Fatal(err)
	}

	resID, res1, err := usg.ReserveBudget(aliceCtx, "conn_1", "unknown")
	if err != nil || !res1.Allowed || resID == "" {
		t.Fatalf("first reserve failed: %+v err=%v", res1, err)
	}

	// Second request MUST be blocked by user-level MaxRequests=1 even though connection allows 10!
	_, res2, err := usg.ReserveBudget(aliceCtx, "conn_1", "unknown")
	if err != nil {
		t.Fatal(err)
	}
	if res2.Allowed {
		t.Fatal("NEW-G7-007: connection budget overrode stricter user budget")
	}

	// Reopen DB (simulate restart) while resID is still un-committed (in-flight): reserve MUST persist!
	_ = st.Close()
	st2, err := storage.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	usg2 := usage.NewStore(st2)

	_, resAfterRestart, err := usg2.ReserveBudget(aliceCtx, "conn_1", "unknown")
	if err != nil {
		t.Fatal(err)
	}
	if resAfterRestart.Allowed {
		t.Fatal("NEW-G7-007: in-flight budget reservation was lost across restart!")
	}

	// Double CommitReservation with same resID must NOT double-count!
	if err := usg2.CommitReservation(aliceCtx, resID, usage.Event{
		UserID: alice.ID, ConnectionID: "conn_1", ModelID: "m", RoleName: "conversation", InputTokens: 50, OutputTokens: 50, CostStatus: "unknown",
	}); err != nil {
		t.Fatal(err)
	}
	if err := usg2.CommitReservation(aliceCtx, resID, usage.Event{
		UserID: alice.ID, ConnectionID: "conn_1", ModelID: "m", RoleName: "conversation", InputTokens: 50, OutputTokens: 50, CostStatus: "unknown",
	}); err != nil {
		t.Fatal(err)
	}
	sum, err := usg2.Summarize(aliceCtx, "")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Requests != 1 {
		t.Fatalf("NEW-G7-007: expected 1 request after idempotent commit, got %d", sum.Requests)
	}
}
