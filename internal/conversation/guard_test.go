package conversation

import "testing"

func TestProgressGuardCanonicalArgumentsAndChangedReads(t *testing.T) {
	g := newProgressGuard()
	a := toolSignature("read", `{"b":2,"a":1}`)
	b := toolSignature("read", `{ "a": 1, "b": 2 }`)
	if a != b {
		t.Fatal("equivalent arguments must share a signature")
	}
	for i := 0; i < 20; i++ {
		g.beginBatch()
		if g.blocked(a, true) {
			t.Fatal("changing read results must not be blocked")
		}
		g.observe(a, string(rune('a'+i)), true, true)
		if g.endBatch(false) {
			t.Fatal("productive loop must continue")
		}
	}
	g.beginBatch()
	g.observe(a, "unchanged", true, true)
	g.endBatch(false)
	g.beginBatch()
	g.observe(a, "unchanged", true, true)
	g.endBatch(false)
	if !g.blocked(b, true) {
		t.Fatal("unchanged repeated read must be blocked")
	}
}

func TestProgressGuardStopsStagnationAndProtectsActions(t *testing.T) {
	g := newProgressGuard()
	for i := 0; i < 3; i++ {
		g.beginBatch()
		g.observe(toolSignature("read", string(rune('a'+i))), "error", false, true)
		stop := g.endBatch(false)
		if stop != (i == 2) {
			t.Fatalf("unexpected stop at batch %d", i)
		}
		if i == 1 && g.instruction() == "" {
			t.Fatal("must offer a correction before stopping")
		}
	}
	sig := toolSignature("prepare", "{}")
	g.observe(sig, "first", true, false)
	g.observe(sig, "second", true, false)
	if !g.blocked(sig, false) {
		t.Fatal("non-read repeat protection must remain")
	}
}
