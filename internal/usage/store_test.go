package usage

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/users"
)

func TestUsageAccountingAndBudgetEnforcement(t *testing.T) {
	st, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	us := users.NewStore(st)
	hash, _ := security.HashPassword("usage-test-passphrase-15")
	u1, _ := us.CreateFirstAdmin(context.Background(), "alice", hash, "en", "dark")
	u2, _ := us.CreateUser(context.Background(), "bob", domain.RoleUser, hash, false, "en", "dark")
	ctx1 := domain.WithUser(context.Background(), u1)
	ctx2 := domain.WithUser(context.Background(), u2)

	uStore := NewStore(st)
	_ = uStore.RecordEvent(ctx1, Event{
		ConnectionID: "conn_1",
		ModelID:      "gpt-4o-mini",
		InputTokens:  1000,
		OutputTokens: 500,
		CostUSD:      0.01,
		CostStatus:   "provider_reported",
	})
	_ = uStore.RecordEvent(ctx1, Event{
		ConnectionID: "conn_1",
		ModelID:      "local-qwen",
		InputTokens:  500,
		OutputTokens: 200,
		CostStatus:   "unknown",
	})

	sum1, err := uStore.Summarize(ctx1, "")
	if err != nil {
		t.Fatal(err)
	}
	if sum1.Requests != 2 || sum1.TotalTokens != 2200 || sum1.ConfirmedCostUSD != 0.01 || sum1.UnknownCostEvents != 1 {
		t.Fatalf("unexpected usage summary: %+v", sum1)
	}

	// Bob's usage must be 0
	sum2, _ := uStore.Summarize(ctx2, "")
	if sum2.Requests != 0 {
		t.Fatalf("expected bob usage=0, got %+v", sum2)
	}

	// Budget enforcement: strict block on unknown cost and token cap
	if err := uStore.SetBudget(ctx1, Budget{
		MaxTokens:        2500,
		SoftWarnPct:      80,
		BlockUnknownCost: true,
	}); err != nil {
		t.Fatal(err)
	}
	resUnknown, _ := uStore.CheckBudget(ctx1, "", "unknown")
	if resUnknown.Allowed {
		t.Fatal("expected unknown cost call blocked by strict budget policy")
	}
	resSoft, _ := uStore.CheckBudget(ctx1, "", "provider_reported")
	if !resSoft.Allowed || !resSoft.SoftWarning {
		t.Fatalf("expected allowed with soft warning (2200/2500 >= 80%%), got %+v", resSoft)
	}
}
