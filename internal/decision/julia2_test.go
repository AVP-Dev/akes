package decision

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func setupMockModelFiles(t *testing.T, tmpDir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(tmpDir, "model", "trunk"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmpDir, "model", "tokenizer"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmpDir, "model", "int8"), 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(tmpDir, "model", "config.json"), []byte("{}"), 0644)
	_ = os.WriteFile(filepath.Join(tmpDir, "model", "trunk", "config.json"), []byte("{}"), 0644)
	_ = os.WriteFile(filepath.Join(tmpDir, "model", "tokenizer", "tokenizer.json"), []byte("{}"), 0644)
	_ = os.WriteFile(filepath.Join(tmpDir, "model", "int8", "model.safetensors"), []byte("weights"), 0644)
}

func TestJulia2Adapter_LifecycleAndProtocol(t *testing.T) {
	tmpDir := t.TempDir()
	setupMockModelFiles(t, tmpDir)

	// Create mock python executable that simulates the runner protocol
	mockPyPath := filepath.Join(tmpDir, "mock_python.sh")
	mockPyScript := `#!/bin/sh
# Check if invoked for environment validation
if [ "$1" = "-c" ]; then
    exit 0
fi

# Print ready
echo '{"status": "ready", "precision": "int8"}'

while IFS= read -r line; do
    cmd=$(echo "$line" | grep -o '"cmd":"[^"]*"' | cut -d'"' -f4)
    req_id=$(echo "$line" | grep -o '"req_id":"[^"]*"' | cut -d'"' -f4)
    if [ "$cmd" = "ping" ]; then
        echo "{\"status\": \"ok\", \"req_id\": \"$req_id\"}"
    elif [ "$cmd" = "stop" ]; then
        echo "{\"status\": \"ok\", \"req_id\": \"$req_id\"}"
        exit 0
    elif [ "$cmd" = "decide" ]; then
        echo "{\"status\": \"ok\", \"req_id\": \"$req_id\", \"results\": [{\"id\": \"item-0\", \"choice\": \"allow\", \"confidence\": 0.92, \"scores\": {\"allow\": 0.92, \"deny\": 0.08}}]}"
    else
        echo "{\"status\": \"error\", \"req_id\": \"$req_id\", \"error\": \"unknown\"}"
    fi
done
`
	if err := os.WriteFile(mockPyPath, []byte(mockPyScript), 0755); err != nil {
		t.Fatal(err)
	}

	adapter, err := NewJulia2Adapter(Julia2Config{
		PythonPath:        mockPyPath,
		RunnerPath:        mockPyPath, // reuse mock script
		ModelDir:          filepath.Join(tmpDir, "model"),
		Precision:         "int8",
		IdleTimeout:       50 * time.Millisecond,
		ModelID:           "test-julia-2",
		ModelVersion:      "v1",
		SkipResourceCheck: true,
	})
	if err != nil {
		t.Fatalf("NewJulia2Adapter failed: %v", err)
	}
	defer adapter.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Test Ping
	if err := adapter.Ping(ctx); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}

	// 2. Test Decide
	reqs := []Request{
		{
			Profile:        "action_risk",
			ProfileVersion: 1,
			Operation:      Classify,
			Question:       "Is this safe?",
			State:          "Read file",
			Candidates: []Candidate{
				{ID: "allow", Description: "Safe"},
				{ID: "deny", Description: "Unsafe"},
			},
			Threshold: 0.70,
		},
	}

	decisions, err := adapter.Decide(ctx, reqs)
	if err != nil {
		t.Fatalf("Decide failed: %v", err)
	}
	if len(decisions) != 1 {
		t.Fatalf("expected 1 decision, got %d", len(decisions))
	}
	if decisions[0].Choice != "allow" {
		t.Fatalf("expected choice 'allow', got %q", decisions[0].Choice)
	}
	if decisions[0].Confidence != 0.92 {
		t.Fatalf("expected confidence 0.92, got %f", decisions[0].Confidence)
	}
	if decisions[0].Uncertain {
		t.Fatalf("expected certain decision at 0.92 confidence, got uncertain")
	}

	// 3. Test threshold rejection (low confidence should produce uncertain)
	reqs[0].Threshold = 0.95
	decisionsLow, err := adapter.Decide(ctx, reqs)
	if err != nil {
		t.Fatalf("Decide low threshold failed: %v", err)
	}
	if !decisionsLow[0].Uncertain {
		t.Fatalf("expected decision with threshold 0.95 and confidence 0.92 to be uncertain")
	}
	if decisionsLow[0].Status != "uncertain" {
		t.Fatalf("expected status 'uncertain', got %q", decisionsLow[0].Status)
	}

	// 4. Test Idle Timeout
	time.Sleep(100 * time.Millisecond)
	adapter.mu.Lock()
	if adapter.cmd != nil {
		t.Errorf("expected process to be stopped after idle timeout")
	}
	adapter.mu.Unlock()

	// 5. Test wake up after idle timeout
	if err := adapter.Ping(ctx); err != nil {
		t.Fatalf("Ping after idle timeout failed: %v", err)
	}
}

func TestJulia2Adapter_CrashRecovery(t *testing.T) {
	tmpDir := t.TempDir()

	// Create fake model directory structure
	if err := os.MkdirAll(filepath.Join(tmpDir, "model", "trunk"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmpDir, "model", "tokenizer"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmpDir, "model", "int8"), 0755); err != nil {
		t.Fatal(err)
	}

	_ = os.WriteFile(filepath.Join(tmpDir, "model", "config.json"), []byte("{}"), 0644)
	_ = os.WriteFile(filepath.Join(tmpDir, "model", "trunk", "config.json"), []byte("{}"), 0644)
	_ = os.WriteFile(filepath.Join(tmpDir, "model", "tokenizer", "tokenizer.json"), []byte("{}"), 0644)
	_ = os.WriteFile(filepath.Join(tmpDir, "model", "int8", "model.safetensors"), []byte("weights"), 0644)

	// Mock python that crashes on first decide, then succeeds on second
	crashMarker := filepath.Join(tmpDir, "crashed.flag")
	mockPyPath := filepath.Join(tmpDir, "mock_crashing_python.sh")
	mockPyScript := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "-c" ]; then
    exit 0
fi

echo '{"status": "ready", "precision": "int8"}'

while IFS= read -r line; do
    cmd=$(echo "$line" | grep -o '"cmd":"[^"]*"' | cut -d'"' -f4)
    req_id=$(echo "$line" | grep -o '"req_id":"[^"]*"' | cut -d'"' -f4)
    if [ "$cmd" = "decide" ]; then
        if [ ! -f "%s" ]; then
            touch "%s"
            exit 1
        fi
        echo "{\"status\": \"ok\", \"req_id\": \"$req_id\", \"results\": [{\"id\": \"item-0\", \"choice\": \"recovered\", \"confidence\": 0.99, \"scores\": {\"recovered\": 0.99}}]}"
    fi
done
`, crashMarker, crashMarker)

	if err := os.WriteFile(mockPyPath, []byte(mockPyScript), 0755); err != nil {
		t.Fatal(err)
	}

	adapter, err := NewJulia2Adapter(Julia2Config{
		PythonPath:        mockPyPath,
		RunnerPath:        mockPyPath,
		ModelDir:          filepath.Join(tmpDir, "model"),
		Precision:         "int8",
		SkipResourceCheck: true,
	})
	if err != nil {
		t.Fatalf("NewJulia2Adapter failed: %v", err)
	}
	defer adapter.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	reqs := []Request{
		{
			Profile:        "tool_routing",
			ProfileVersion: 1,
			Operation:      Classify,
			Question:       "Route?",
			State:          "Need tool",
			Candidates:     []Candidate{{ID: "recovered", Description: "Recovered"}},
			Threshold:      0.70,
		},
	}

	// Should recover automatically from crash
	decisions, err := adapter.Decide(ctx, reqs)
	if err != nil {
		t.Fatalf("expected crash recovery to succeed, got error: %v", err)
	}
	if len(decisions) != 1 || decisions[0].Choice != "recovered" {
		t.Fatalf("unexpected result after recovery: %+v", decisions)
	}
}

func TestJulia2Adapter_ContextCancellation(t *testing.T) {
	tmpDir := t.TempDir()
	setupMockModelFiles(t, tmpDir)

	mockPyPath := filepath.Join(tmpDir, "mock_slow_python.sh")
	mockPyScript := `#!/bin/sh
if [ "$1" = "-c" ]; then
    exit 0
fi
echo '{"status": "ready", "precision": "int8"}'

while IFS= read -r line; do
  cmd=$(echo "$line" | grep -o '"cmd": *"[^"]*"' | cut -d'"' -f4)
  req_id=$(echo "$line" | grep -o '"req_id": *"[^"]*"' | cut -d'"' -f4)
  if [ "$cmd" = "ping" ]; then
    echo "{\"status\": \"ok\", \"req_id\": \"$req_id\"}"
  elif [ "$cmd" = "decide" ]; then
    sleep 0.5
    echo "{\"status\": \"ok\", \"req_id\": \"$req_id\", \"results\": [{\"id\": \"item-0\", \"choice\": \"opt1\", \"confidence\": 0.95, \"scores\": {\"opt1\": 0.95}}]}"
  elif [ "$cmd" = "stop" ]; then
    echo "{\"status\": \"ok\", \"req_id\": \"$req_id\"}"
    exit 0
  fi
done
`
	if err := os.WriteFile(mockPyPath, []byte(mockPyScript), 0755); err != nil {
		t.Fatal(err)
	}

	adapter, err := NewJulia2Adapter(Julia2Config{
		PythonPath:        mockPyPath,
		RunnerPath:        mockPyPath,
		ModelDir:          filepath.Join(tmpDir, "model"),
		Precision:         "int8",
		SkipResourceCheck: true,
	})
	if err != nil {
		t.Fatalf("NewJulia2Adapter failed: %v", err)
	}
	defer adapter.Close()

	reqs := []Request{
		{
			Profile:        "request_intent",
			ProfileVersion: 1,
			Operation:      Classify,
			Question:       "Intent?",
			State:          "Hello",
			Candidates:     []Candidate{{ID: "opt1", Description: "Option 1"}},
			Threshold:      0.70,
		},
	}

	// 1. Call with already-cancelled context
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = adapter.Decide(canceledCtx, reqs)
	if err == nil {
		t.Fatal("expected error with cancelled context, got nil")
	}

	// 2. Immediate next call with normal context must succeed without desync
	goodCtx, goodCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer goodCancel()
	decisions, err := adapter.Decide(goodCtx, reqs)
	if err != nil {
		t.Fatalf("expected call after cancellation to succeed, got: %v", err)
	}
	if len(decisions) != 1 || decisions[0].Choice != "opt1" {
		t.Fatalf("unexpected decisions: %+v", decisions)
	}
}

func TestJulia2Adapter_ConcurrentCalls(t *testing.T) {
	tmpDir := t.TempDir()
	setupMockModelFiles(t, tmpDir)

	mockPyPath := filepath.Join(tmpDir, "mock_python.sh")
	mockPyScript := `#!/bin/sh
if [ "$1" = "-c" ]; then
    exit 0
fi
echo '{"status": "ready", "precision": "int8"}'

while IFS= read -r line; do
  cmd=$(echo "$line" | grep -o '"cmd": *"[^"]*"' | cut -d'"' -f4)
  req_id=$(echo "$line" | grep -o '"req_id": *"[^"]*"' | cut -d'"' -f4)
  if [ "$cmd" = "ping" ]; then
    echo "{\"status\": \"ok\", \"req_id\": \"$req_id\"}"
  elif [ "$cmd" = "decide" ]; then
    echo "{\"status\": \"ok\", \"req_id\": \"$req_id\", \"results\": [{\"id\": \"item-0\", \"choice\": \"optA\", \"confidence\": 0.92, \"scores\": {\"optA\": 0.92}}]}"
  elif [ "$cmd" = "stop" ]; then
    echo "{\"status\": \"ok\", \"req_id\": \"$req_id\"}"
    exit 0
  fi
done
`
	if err := os.WriteFile(mockPyPath, []byte(mockPyScript), 0755); err != nil {
		t.Fatal(err)
	}

	adapter, err := NewJulia2Adapter(Julia2Config{
		PythonPath:        mockPyPath,
		RunnerPath:        mockPyPath,
		ModelDir:          filepath.Join(tmpDir, "model"),
		Precision:         "int8",
		SkipResourceCheck: true,
	})
	if err != nil {
		t.Fatalf("NewJulia2Adapter failed: %v", err)
	}
	defer adapter.Close()

	reqs := []Request{
		{
			Profile:        "request_intent",
			ProfileVersion: 1,
			Operation:      Classify,
			Question:       "Intent?",
			State:          "Check concurrently",
			Candidates:     []Candidate{{ID: "optA", Description: "Option A"}},
			Threshold:      0.70,
		},
	}

	const concurrency = 6
	errCh := make(chan error, concurrency)
	for i := 0; i < concurrency; i++ {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			res, err := adapter.Decide(ctx, reqs)
			if err != nil {
				errCh <- err
				return
			}
			if len(res) != 1 || res[0].Choice != "optA" {
				errCh <- fmt.Errorf("bad result: %+v", res)
				return
			}
			errCh <- nil
		}()
	}

	for i := 0; i < concurrency; i++ {
		if err := <-errCh; err != nil {
			t.Errorf("concurrent decide failed: %v", err)
		}
	}
}
