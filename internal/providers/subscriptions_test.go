package providers

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestSubscriptionsMatrixHonestBoundaries(t *testing.T) {
	for _, sub := range BuiltinSubscriptions {
		if sub.SupportsControlLLM {
			t.Fatalf("consumer subscription %s must not claim SupportsControlLLM without verified official API", sub.ID)
		}
		if sub.CheckedAt == "" || sub.Notes == "" {
			t.Fatalf("subscription %s missing CheckedAt or Notes", sub.ID)
		}
	}
}

func TestPerUserCLIHomeIsolation(t *testing.T) {
	dir := t.TempDir()
	st, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed auth marker ONLY for usr_alice, NOT for usr_bob
	aliceHome := agents.CLIHomeForUser(dir, "usr_alice")
	if err := os.MkdirAll(filepath.Join(aliceHome, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aliceHome, ".codex", "auth.json"), []byte(`{"token":"synthetic"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	aliceStatus := agents.CheckUserCLIAuth(context.Background(), st, dir, "usr_alice", "codex", true)
	if aliceStatus.AuthStatus != "authenticated" {
		t.Fatalf("expected alice authenticated, got %s", aliceStatus.AuthStatus)
	}

	bobStatus := agents.CheckUserCLIAuth(context.Background(), st, dir, "usr_bob", "codex", true)
	if bobStatus.AuthStatus != "unauthenticated" {
		t.Fatalf("expected bob unauthenticated (must not inherit alice or host HOME), got %s", bobStatus.AuthStatus)
	}
}
