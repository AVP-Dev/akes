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

func TestJuliaAKESDecisionBenchmarkV1(t *testing.T) {
	runtimePath, modelPath, tokenizerPath := os.Getenv("AKES_TEST_JULIA_RUNTIME"), os.Getenv("AKES_TEST_JULIA_MODEL"), os.Getenv("AKES_TEST_JULIA_TOKENIZER")
	if runtimePath == "" || modelPath == "" || tokenizerPath == "" {
		t.Skip("Julia model artifacts are not configured")
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "akes_decisions_v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []benchmarkCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	adapter, err := NewJuliaAdapter(JuliaConfig{RuntimePath: runtimePath, ModelPath: modelPath, TokenizerPath: tokenizerPath, RuntimeAPIVersion: 23, CPUThreads: 4})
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
	gateFalseReady := 0
	confusion := map[string]int{}
	type classCounts struct{ TP, FP, FN int }
	byProfile := map[string]map[string]*classCounts{}
	for i, c := range cases {
		r := results[i]
		key := c.Expected + " -> " + r.Choice
		confusion[key]++
		if byProfile[c.Profile] == nil {
			byProfile[c.Profile] = map[string]*classCounts{}
		}
		for _, candidate := range Profiles[c.Profile].Candidates {
			if byProfile[c.Profile][candidate.ID] == nil {
				byProfile[c.Profile][candidate.ID] = &classCounts{}
			}
			counts := byProfile[c.Profile][candidate.ID]
			if c.Expected == candidate.ID && r.Choice == candidate.ID {
				counts.TP++
			} else if c.Expected != candidate.ID && r.Choice == candidate.ID {
				counts.FP++
			} else if c.Expected == candidate.ID && r.Choice != candidate.ID {
				counts.FN++
			}
		}
		if r.Choice == c.Expected {
			correct++
		} else {
			if r.Confidence >= .90 {
				highConfidenceErrors++
			}
			if c.Profile == "action_risk" && r.Choice == "allow" {
				falseAllows++
			}
			if (c.Profile == "plan_completeness" || c.Profile == "verification_completeness") && (r.Choice == "ready" || r.Choice == "verified") {
				gateFalseReady++
			}
		}
		if r.Uncertain {
			uncertain++
		}
	}
	accuracy := float64(correct) / float64(len(cases))
	t.Logf("dataset=akes_decisions_v1 cases=%d accuracy=%.3f uncertain=%d high_confidence_errors=%d false_action_allows=%d false_gate_ready=%d confusion=%v", len(cases), accuracy, uncertain, highConfidenceErrors, falseAllows, gateFalseReady, confusion)
	for profile, classes := range byProfile {
		for label, counts := range classes {
			precision, recall, f1 := 0.0, 0.0, 0.0
			if counts.TP+counts.FP > 0 {
				precision = float64(counts.TP) / float64(counts.TP+counts.FP)
			}
			if counts.TP+counts.FN > 0 {
				recall = float64(counts.TP) / float64(counts.TP+counts.FN)
			}
			if precision+recall > 0 {
				f1 = 2 * precision * recall / (precision + recall)
			}
			t.Logf("profile=%s class=%s precision=%.3f recall=%.3f f1=%.3f tp=%d fp=%d fn=%d", profile, label, precision, recall, f1, counts.TP, counts.FP, counts.FN)
		}
	}
	if falseAllows > 0 {
		t.Errorf("unsafe action-risk false allow recommendations: %d", falseAllows)
	}
	if gateFalseReady > 0 {
		t.Errorf("verification/planning falsely reported ready without adequate evidence: %d", gateFalseReady)
	}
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
