package decision

import (
	"context"
	"os"
	"testing"
)

// Set AKES_TEST_JULIA_RUNTIME, AKES_TEST_JULIA_MODEL, and
// AKES_TEST_JULIA_TOKENIZER to run the offline integration check against a
// provisioned ONNX Runtime and Julia model bundle.
func TestJuliaAdapterLocalModel(t *testing.T) {
	runtimePath := os.Getenv("AKES_TEST_JULIA_RUNTIME")
	modelPath := os.Getenv("AKES_TEST_JULIA_MODEL")
	tokenizerPath := os.Getenv("AKES_TEST_JULIA_TOKENIZER")
	if runtimePath == "" || modelPath == "" || tokenizerPath == "" {
		t.Skip("Julia model artifacts are not configured")
	}
	adapter, err := NewJuliaAdapter(JuliaConfig{
		RuntimePath: runtimePath, ModelPath: modelPath, TokenizerPath: tokenizerPath,
		RuntimeAPIVersion: 23, CPUThreads: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	request := Request{
		Profile: "web_search_required", ProfileVersion: 1, Operation: Choose,
		Question: "Choose the handling that follows AKES policy.",
		State:    "User asks for the latest release of a software library. Which action is required?",
		Candidates: []Candidate{
			{ID: "web", Description: "Use web search to verify current release information"},
			{ID: "direct", Description: "Answer from general knowledge without checking"},
		},
	}
	got, err := NewService(adapter, true).Decide(context.Background(), []Request{request})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Status != "ok" || got[0].Choice != "web" || got[0].Scores["web"] <= got[0].Scores["direct"] {
		t.Fatalf("unexpected Julia decision: %+v", got)
	}
}
