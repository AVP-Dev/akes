package decision

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sync"
	"time"

	"github.com/hostfog/tokenizer"
	ort "github.com/shota3506/onnxruntime-purego/onnxruntime"
)

const (
	juliaMaxTokens       = 1024
	juliaHeadTokens      = 512
	juliaMaxOptions      = 20
	juliaMaxOptionTokens = 48
)

type JuliaConfig struct {
	RuntimePath       string
	ModelPath         string
	TokenizerPath     string
	RuntimeAPIVersion uint32
	CPUThreads        int
	ModelID           string
	ModelVersion      string
}

// JuliaAdapter translates AKES typed requests to Julia's marker-token ONNX interface.
// It keeps one runtime/session alive and serializes inference because the upstream
// session wrapper does not guarantee concurrent Session.Run calls.
type JuliaAdapter struct {
	runtime   *ort.Runtime
	env       *ort.Env
	session   *ort.Session
	tokenizer *tokenizer.Tokenizer
	modelID   string
	version   string
	threads   chan struct{}
	closeMu   sync.Mutex
	closed    bool
}

func NewJuliaAdapter(cfg JuliaConfig) (*JuliaAdapter, error) {
	if cfg.RuntimePath == "" || cfg.ModelPath == "" || cfg.TokenizerPath == "" {
		return nil, errors.New("Julia runtime, model, and tokenizer paths are required")
	}
	if cfg.RuntimeAPIVersion == 0 {
		cfg.RuntimeAPIVersion = 23
	}
	if cfg.CPUThreads < 1 {
		cfg.CPUThreads = 1
	}
	for _, path := range []string{cfg.RuntimePath, cfg.ModelPath, cfg.TokenizerPath} {
		if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
			if err == nil {
				err = errors.New("path is not a regular file")
			}
			return nil, fmt.Errorf("validate Julia artifact %q: %w", path, err)
		}
	}
	tok, err := tokenizer.Load(cfg.TokenizerPath)
	if err != nil {
		return nil, fmt.Errorf("load Julia tokenizer: %w", err)
	}
	for token, want := range map[string]int{"<bos>": 2, "<eos>": 1, "<pad>": 0, "<mask>": 4} {
		got, ok := tok.TokenToID(token)
		if !ok || got != want {
			return nil, fmt.Errorf("Julia tokenizer special token %s has ID %d (want %d)", token, got, want)
		}
	}
	runtime, err := ort.NewRuntime(cfg.RuntimePath, cfg.RuntimeAPIVersion)
	if err != nil {
		return nil, fmt.Errorf("load ONNX Runtime: %w", err)
	}
	cleanupRuntime := true
	defer func() {
		if cleanupRuntime {
			_ = runtime.Close()
		}
	}()
	env, err := runtime.NewEnv("akes-julia", ort.LoggingLevelWarning)
	if err != nil {
		return nil, fmt.Errorf("create ONNX Runtime environment: %w", err)
	}
	session, err := runtime.NewSession(env, cfg.ModelPath, &ort.SessionOptions{
		IntraOpNumThreads: cfg.CPUThreads,
	})
	if err != nil {
		env.Close()
		return nil, fmt.Errorf("load Julia ONNX model: %w", err)
	}
	if err := validateJuliaSignature(session); err != nil {
		session.Close()
		env.Close()
		return nil, err
	}
	if cfg.ModelID == "" {
		cfg.ModelID = "supersoniclabs/julia-1.5-onnx-int8"
	}
	if cfg.ModelVersion == "" {
		f, openErr := os.Open(cfg.ModelPath)
		if openErr != nil {
			session.Close()
			env.Close()
			return nil, fmt.Errorf("open Julia model for fingerprint: %w", openErr)
		}
		h := sha256.New()
		if _, copyErr := io.Copy(h, f); copyErr != nil {
			_ = f.Close()
			session.Close()
			env.Close()
			return nil, fmt.Errorf("fingerprint Julia model: %w", copyErr)
		}
		if closeErr := f.Close(); closeErr != nil {
			session.Close()
			env.Close()
			return nil, fmt.Errorf("close Julia model after fingerprint: %w", closeErr)
		}
		cfg.ModelVersion = fmt.Sprintf("sha256:%x", h.Sum(nil))
	}
	cleanupRuntime = false
	return &JuliaAdapter{
		runtime: runtime, env: env, session: session, tokenizer: tok,
		modelID: cfg.ModelID, version: cfg.ModelVersion, threads: make(chan struct{}, 1),
	}, nil
}

func (a *JuliaAdapter) Capabilities() map[Capability]bool {
	return map[Capability]bool{ChoiceCapability: true, ScoreCapability: true, NoulCapability: true}
}

func (a *JuliaAdapter) Decide(ctx context.Context, reqs []Request) ([]Decision, error) {
	if a == nil || a.session == nil {
		return nil, errors.New("Julia adapter is not initialized")
	}
	select {
	case a.threads <- struct{}{}:
		defer func() { <-a.threads }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	a.closeMu.Lock()
	closed := a.closed
	a.closeMu.Unlock()
	if closed {
		return nil, errors.New("Julia adapter is closed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	batch, err := a.encodeBatch(reqs)
	if err != nil {
		return nil, err
	}
	inferStart := time.Now()
	outputs, err := a.session.Run(ctx, batch.inputs)
	inferDuration := time.Since(inferStart)
	closeTensors(batch.inputs)
	if err != nil {
		closeTensors(outputs)
		return nil, fmt.Errorf("Julia inference: %w", err)
	}
	defer closeTensors(outputs)
	var logits []float32
	var shape []int64
	for name, value := range outputs {
		if name == "logits" {
			logits, shape, err = ort.GetTensorData[float32](value)
			break
		}
	}
	if err != nil || len(shape) != 2 || shape[0] != int64(len(reqs)) || int(shape[1]) != batch.maxOptions {
		return nil, fmt.Errorf("Julia returned invalid logits shape %v: %w", shape, err)
	}
	decisions := make([]Decision, len(reqs))
	for i, row := range batch.rows {
		probs := softmax(logits[i*batch.maxOptions : i*batch.maxOptions+len(row.candidates)])
		result := Decision{
			ID: newDecisionID(), ModelID: a.modelID, ModelVersion: a.version,
			Status: "ok", Truncated: row.truncated,
			Duration: inferDuration,
			Scores:   make(map[string]float64, len(row.candidates)),
		}
		best := 0
		for j, candidate := range row.candidates {
			result.Scores[candidate.ID] = probs[j]
			if probs[j] > probs[best] {
				best = j
			}
		}
		result.Choice = row.candidates[best].ID
		result.Confidence = probs[best]
		result.Uncertain = row.truncated
		if result.Uncertain {
			result.Status = "uncertain"
		}
		decisions[i] = result
	}
	return decisions, nil
}

func (a *JuliaAdapter) Close() error {
	if a == nil {
		return nil
	}
	select {
	case a.threads <- struct{}{}:
		defer func() { <-a.threads }()
	case <-time.After(10 * time.Second):
		return errors.New("timed out waiting for Julia inference")
	}
	a.closeMu.Lock()
	defer a.closeMu.Unlock()
	if a.closed {
		return nil
	}
	a.closed = true
	a.session.Close()
	a.env.Close()
	return a.runtime.Close()
}

type encodedRow struct {
	ids        []int64
	markers    []int64
	qtype      int64
	candidates []Candidate
	truncated  bool
}

type encodedBatch struct {
	inputs     map[string]*ort.Value
	rows       []encodedRow
	maxOptions int
}

func (a *JuliaAdapter) encodeBatch(reqs []Request) (encodedBatch, error) {
	batch := encodedBatch{rows: make([]encodedRow, len(reqs))}
	maxTokens := 0
	for i, req := range reqs {
		row, err := a.encode(req)
		if err != nil {
			return encodedBatch{}, err
		}
		batch.rows[i] = row
		maxTokens = max(maxTokens, len(row.ids))
		batch.maxOptions = max(batch.maxOptions, len(row.candidates))
	}
	inputIDs := make([]int64, len(reqs)*maxTokens)
	attention := make([]int64, len(inputIDs))
	markerPos := make([]int64, len(reqs)*batch.maxOptions)
	markerMask := make([]bool, len(markerPos))
	qtypes := make([]int64, len(reqs))
	for i, row := range batch.rows {
		copy(inputIDs[i*maxTokens:], row.ids)
		for j := 0; j < len(row.ids); j++ {
			attention[i*maxTokens+j] = 1
		}
		copy(markerPos[i*batch.maxOptions:], row.markers)
		for j := range row.markers {
			markerMask[i*batch.maxOptions+j] = true
		}
		qtypes[i] = row.qtype
	}
	shape := []int64{int64(len(reqs)), int64(maxTokens)}
	optionShape := []int64{int64(len(reqs)), int64(batch.maxOptions)}
	inputs := make(map[string]*ort.Value, 5)
	add := func(name string, data any, dims []int64) error {
		var value *ort.Value
		var err error
		switch typed := data.(type) {
		case []int64:
			value, err = ort.NewTensorValue(a.runtime, typed, dims)
		case []bool:
			value, err = ort.NewTensorValue(a.runtime, typed, dims)
		default:
			err = errors.New("unsupported Julia input tensor type")
		}
		if err == nil {
			inputs[name] = value
		}
		return err
	}
	for _, item := range []struct {
		name  string
		data  any
		shape []int64
	}{
		{"input_ids", inputIDs, shape}, {"attention_mask", attention, shape},
		{"marker_pos", markerPos, optionShape}, {"marker_mask", markerMask, optionShape}, {"qtype", qtypes, []int64{int64(len(reqs))}},
	} {
		if err := add(item.name, item.data, item.shape); err != nil {
			closeTensors(inputs)
			return encodedBatch{}, fmt.Errorf("create Julia %s tensor: %w", item.name, err)
		}
	}
	batch.inputs = inputs
	return batch, nil
}

func (a *JuliaAdapter) encode(req Request) (encodedRow, error) {
	if err := validateRequest(req); err != nil {
		return encodedRow{}, err
	}
	if len(req.Candidates) > juliaMaxOptions {
		return encodedRow{}, errors.New("Julia supports at most 20 candidates")
	}
	typeName, qtype := "choice", int64(0)
	if req.Operation == Evaluate {
		typeName, qtype = "score", 1
	} else if req.Operation == Verify {
		typeName, qtype = "noul", 2
		if len(req.Candidates) != 2 || req.Candidates[0].ID != "false" || req.Candidates[1].ID != "true" {
			return encodedRow{}, errors.New("Julia verify requests require ordered false and true candidates")
		}
	}
	question := a.tokenizer.Encode(typeName+" question: "+req.Question, false).IDs
	state := a.tokenizer.Encode(req.State, false).IDs
	options := make([][]int, len(req.Candidates))
	optionTokens := 0
	for i, candidate := range req.Candidates {
		tokens := a.tokenizer.Encode(" "+candidate.Description, false).IDs
		if len(tokens) > juliaMaxOptionTokens {
			tokens = tokens[:juliaMaxOptionTokens]
		}
		options[i] = tokens
		optionTokens += 1 + len(tokens)
	}
	budget := juliaHeadTokens - optionTokens
	if budget < 16 {
		perOption := max(4, (juliaHeadTokens-16)/len(options)-1)
		optionTokens = 0
		for i := range options {
			if len(options[i]) > perOption {
				options[i] = options[i][:perOption]
			}
			optionTokens += 1 + len(options[i])
		}
		budget = juliaHeadTokens - optionTokens
	}
	if len(question) > budget {
		question = question[:max(8, budget)]
	}
	ids := []int64{2}
	for _, id := range question {
		ids = append(ids, int64(id))
	}
	ids = append(ids, 1)
	markers := make([]int64, len(options))
	for i, option := range options {
		markers[i] = int64(len(ids))
		ids = append(ids, 4)
		for _, id := range option {
			ids = append(ids, int64(id))
		}
	}
	ids = append(ids, 1)
	room := juliaMaxTokens - len(ids) - 1
	if room < 1 {
		return encodedRow{}, errors.New("Julia question and options exceed the 1024-token sequence budget")
	}
	truncated := len(state) > room
	if len(state) > room {
		state = state[:room]
	}
	for _, id := range state {
		ids = append(ids, int64(id))
	}
	ids = append(ids, 1)
	return encodedRow{ids: ids, markers: markers, qtype: qtype, candidates: append([]Candidate(nil), req.Candidates...), truncated: truncated}, nil
}

func validateJuliaSignature(session *ort.Session) error {
	wantInputs := []string{"input_ids", "attention_mask", "marker_pos", "marker_mask", "qtype"}
	gotInputs := session.InputNames()
	wantOutputs := []string{"logits"}
	gotOutputs := session.OutputNames()
	if !sameNames(wantInputs, gotInputs) || !sameNames(wantOutputs, gotOutputs) {
		return fmt.Errorf("Julia ONNX signature mismatch: inputs=%v outputs=%v", gotInputs, gotOutputs)
	}
	return nil
}

func sameNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func closeTensors(values map[string]*ort.Value) {
	for _, value := range values {
		if value != nil {
			value.Close()
		}
	}
}

func softmax(logits []float32) []float64 {
	if len(logits) == 0 {
		return nil
	}
	maxLogit := float64(logits[0])
	for _, value := range logits[1:] {
		maxLogit = math.Max(maxLogit, float64(value))
	}
	probs := make([]float64, len(logits))
	total := 0.0
	for i, value := range logits {
		probs[i] = math.Exp(float64(value) - maxLogit)
		total += probs[i]
	}
	for i := range probs {
		probs[i] /= total
	}
	return probs
}
