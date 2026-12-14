package conversation

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
)

type callProgress struct {
	attempts int
	stable   int
	readOnly bool
	last     [32]byte
}

type progressGuard struct {
	calls      map[string]callProgress
	results    map[[32]byte]bool
	progress   bool
	stagnant   int
	correction bool
}

func newProgressGuard() *progressGuard {
	return &progressGuard{
		calls:   make(map[string]callProgress),
		results: make(map[[32]byte]bool),
	}
}

func toolSignature(name, args string) string {
	var value any
	decoder := json.NewDecoder(strings.NewReader(args))
	decoder.UseNumber()
	if json.Valid([]byte(args)) && decoder.Decode(&value) == nil {
		if canonical, err := json.Marshal(value); err == nil {
			args = string(canonical)
		}
	}
	return name + ":" + strings.TrimSpace(args)
}

func (g *progressGuard) beginBatch() {
	g.progress = false
}

func (g *progressGuard) blocked(sig string, readOnly bool) bool {
	state := g.calls[sig]
	if readOnly {
		return state.stable >= 2
	}
	return state.attempts >= 2
}

func (g *progressGuard) observe(sig, output string, ok, readOnly bool) {
	state := g.calls[sig]
	result := sha256.Sum256([]byte(output))
	if state.attempts > 0 && state.last == result {
		state.stable++
	} else {
		state.stable = 1
	}
	state.attempts++
	state.last = result
	state.readOnly = readOnly
	g.calls[sig] = state

	// Failed calls do not establish progress even if their arguments vary.
	// For read-only tools, identical output from different queries is not novelty.
	key := result
	if !readOnly {
		key = sha256.Sum256([]byte(sig + "\x00" + output))
	}
	if ok && !g.results[key] {
		g.progress = true
		g.results[key] = true
	}
}

// invalidateAfterMutation clears loop state that becomes stale after a
// successful file/workspace mutation: read/search results and command
// reruns. Re-running the same build/test command after an edit is expected, so
// code_execute/exec.run repeat counters are reset too. Other mutating action
// counters are preserved so genuinely identical write loops stay blocked.
func (g *progressGuard) invalidateAfterMutation() {
	for key, st := range g.calls {
		if st.readOnly ||
			strings.HasPrefix(key, "code_execute:") ||
			strings.HasPrefix(key, "exec.run:") {
			delete(g.calls, key)
		}
	}
}

// isMutationTool reports tools whose successful execution may change file
// contents, invalidating prior read and command-execution loop state.
func isMutationTool(name string) bool {
	switch name {
	case "file_write", "workspace_create", "file_create", "file_delete",
		"fs.write", "fs.create", "fs.apply_patch", "fs.delete", "fs.move",
		"fs.mkdir", "fs.copy":
		return true
	}
	return false
}

func (g *progressGuard) endBatch(blocked bool) bool {
	if g.progress {
		g.stagnant = 0
		g.correction = blocked
		return false
	}
	g.stagnant++
	g.correction = blocked || g.stagnant >= 2
	return g.stagnant >= 3
}

func (g *progressGuard) instruction() string {
	if g.correction {
		return "Loop guard: recent calls are repeated or unproductive. Change approach, avoid repeating blocked calls, or give the final answer using existing evidence."
	}
	return ""
}
