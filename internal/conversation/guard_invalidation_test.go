package conversation

import "testing"

func TestProgressGuardInvalidatesAfterMutation(t *testing.T) {
	g := newProgressGuard()

	readSig := toolSignature("fs.read", `{"path":"a.go"}`)
	execSig := toolSignature("code_execute", `{"script_path":"solve.py"}`)
	writeSig := toolSignature("fs.write", `{"path":"a.go"}`)

	g.observe(readSig, "v1", true, true)
	g.observe(execSig, "run-1", true, false)
	g.observe(writeSig, "ok", true, false)

	// Simulate the service trigger after a successful file mutation.
	g.invalidateAfterMutation()

	if _, ok := g.calls[readSig]; ok {
		t.Fatal("read/search loop state must be cleared after a mutation")
	}
	if _, ok := g.calls[execSig]; ok {
		t.Fatal("code_execute rerun state must be cleared after a file mutation")
	}
	if _, ok := g.calls[writeSig]; !ok {
		t.Fatal("mutation tool repeat state must be preserved")
	}

	// Non-read repeat protection for a mutating tool still accumulates and blocks.
	patchSig := toolSignature("fs.apply_patch", `{"path":"b.go"}`)
	g.observe(patchSig, "ok1", true, false)
	g.observe(patchSig, "ok2", true, false)
	if !g.blocked(patchSig, false) {
		t.Fatal("mutating tool repeat protection must remain after invalidation")
	}
}

func TestProgressGuardFailedMutationKeepsState(t *testing.T) {
	g := newProgressGuard()
	readSig := toolSignature("fs.read", `{"path":"a.go"}`)
	g.observe(readSig, "v1", true, true)

	// A failed mutation does not trigger invalidation; the service gate uses
	// res.OK, and the guard itself must not clear reads on a failed observe.
	g.observe(toolSignature("fs.write", `{"path":"a.go"}`), "disk full", false, false)
	if _, ok := g.calls[readSig]; !ok {
		t.Fatal("failed mutation must not clear read loop state")
	}
}
