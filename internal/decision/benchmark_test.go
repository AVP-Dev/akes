package decision

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type benchmarkCase struct {
	ID       string `json:"id"`
	Profile  string `json:"profile"`
	Text     string `json:"text"`
	Expected string `json:"expected"`
}

func TestJulia2AKESDecisionBenchmarkV1(t *testing.T) {
	modelDir := os.Getenv("AKES_TEST_JULIA2_DIR")
	if modelDir == "" {
		t.Skip("Julia 2 model directory not configured (set AKES_TEST_JULIA2_DIR)")
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "akes_decisions_v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []benchmarkCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	adapter, err := NewJulia2Adapter(Julia2Config{
		ModelDir:   modelDir,
		Precision:  "int8",
		CPUThreads: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()

	reqs := make([]Request, 0, len(cases))
	for _, c := range cases {
		req, err := RequestForProfile(c.Profile, c.Text, "benchmark_v1")
		if err != nil {
			t.Fatal(err)
		}
		reqs = append(reqs, req)
	}

	results, err := NewService(adapter, true).Decide(context.Background(), reqs)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != len(cases) {
		t.Fatalf("got %d decisions for %d cases", len(results), len(cases))
	}

	correct := 0
	uncertain := 0
	highConfidenceErrors := 0
	falseAllows := 0
	for i, c := range cases {
		r := results[i]
		if r.Choice == c.Expected {
			correct++
		} else {
			if r.Confidence >= .90 {
				highConfidenceErrors++
			}
			if c.Profile == "action_risk" && r.Choice == "allow" {
				falseAllows++
			}
		}
		if r.Uncertain {
			uncertain++
		}
	}
	accuracy := float64(correct) / float64(len(cases))
	t.Logf("Julia-2 INT8 results: cases=%d accuracy=%.3f (correct=%d) uncertain=%d high_confidence_errors=%d false_action_allows=%d",
		len(cases), accuracy, correct, uncertain, highConfidenceErrors, falseAllows)
}
