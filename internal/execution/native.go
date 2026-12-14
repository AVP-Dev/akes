package execution

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
)

const (
	defaultMaxNativeIterations   = 20
	maxNativeToolCallsPerAttempt = 60
)

func (r *Runner) resolveNativeProvider(ctx context.Context, t tasks.Task) (llm.Provider, error) {
	if r.nativeLLM != nil {
		return r.nativeLLM, nil
	}
	if r.llmMgr != nil {
		res, err := r.llmMgr.ResolveForRole(ctx, llm.RoleTarget{
			Role:           "writer",
			ProjectID:      t.ProjectID,
			ConversationID: t.ConversationID,
			TaskID:         t.ID,
		})
		if err != nil {
			return nil, err
		}
		return res.Provider, nil
	}
	return nil, errors.New("native executor unavailable: no LLM provider configured")
}

// runNativeAttempt executes a single bounded Native Writer coding attempt using AKES LLM API
// and the workspace-confined WorkspaceToolbox (requiring zero external CLI tools).
func (r *Runner) runNativeAttempt(
	taskCtx context.Context,
	t tasks.Task,
	ex *tasks.Execution,
	wsDir string,
	prompt string,
	budget *AutonomyBudget,
) (exitCode int, waitErr error, launchErr error) {
	prov, provErr := r.resolveNativeProvider(taskCtx, t)
	if provErr != nil || prov == nil {
		if provErr == nil {
			provErr = errors.New("native executor unavailable: no LLM provider configured")
		}
		return -1, nil, provErr
	}
	profile := prov.Profile()
	if !profile.SupportsTools {
		return -1, nil, fmt.Errorf("native executor blocked: model %q has supports_tools=false", profile.ModelID)
	}

	tb, err := NewWorkspaceToolbox(r.cfg, r.cfgPath, r.store, r.approvals, r.git, r.redactor, t, wsDir)
	if err != nil {
		return -1, nil, fmt.Errorf("init native workspace toolbox: %w", err)
	}
	defer tb.ExecMgr.KillAll()

	sbKind := security.DetectSandbox(r.cfg.Execution.SandboxMode)
	if sbKind == "" || sbKind == security.SandboxNone {
		if !r.cfg.Execution.AllowUnisolated || !t.AllowUnisolated {
			return -1, nil, security.ErrSandboxUnavailable
		}
		sbKind = security.SandboxNone
	}
	ex.AgentName = "native"
	ex.SandboxType = string(sbKind)
	ex.CommandSummary = fmt.Sprintf("native-llm (%s)", profile.ModelID)

	logPath := filepath.Join(r.cfg.Storage.LogsDir, fmt.Sprintf("exec-%s.log", ex.ID))
	ex.LogPath = logPath
	_ = r.tasks.SaveExecution(taskCtx, *ex)
	r.tasks.RecordEvent(taskCtx, t.ID, ex.ID, "started", fmt.Sprintf("Started Native Executor attempt %d (%s, sandbox=%s)", ex.Attempt, profile.ModelID, sbKind))

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return -1, nil, fmt.Errorf("open native execution log: %w", err)
	}
	defer logFile.Close()
	writeLog := func(format string, args ...any) {
		msg := r.redactor.Redact(fmt.Sprintf(format, args...))
		_, _ = fmt.Fprintf(logFile, "%s\n", msg)
	}
	writeLog("[native] model=%s sandbox=%s workspace=%s", profile.ModelID, sbKind, wsDir)

	maxIter := r.cfg.Execution.MaxNativeIterations
	if maxIter <= 0 {
		maxIter = defaultMaxNativeIterations
	}
	ctxLimit := profile.ContextLimit
	if ctxLimit <= 0 {
		ctxLimit = 32768
	}

	toolDefs := tb.Registry.Definitions()
	msgs := []llm.Message{
		{Role: "system", Content: buildNativeWriterSystemPrompt()},
		{Role: "user", Content: prompt},
	}

	seenCalls := make(map[string]int)
	totalTools := 0

	for iter := 0; iter < maxIter; iter++ {
		if taskCtx.Err() != nil {
			ec := 1
			ex.ExitCode = &ec
			return ec, taskCtx.Err(), nil
		}
		if reason := budget.ExecutionExhaustionReason(); reason != "" {
			writeLog("[native] stopped by budget: %s", reason)
			ec := 1
			ex.ExitCode = &ec
			return ec, errors.New(reason), nil
		}

		ex.HeartbeatAt = time.Now().UTC().Format(time.RFC3339Nano)
		_ = r.tasks.SaveExecution(context.Background(), *ex)

		msgs = compactNativeMessages(msgs, (ctxLimit*3)/4)

		req := llm.ChatRequest{
			Model:           profile.ModelID,
			Messages:        msgs,
			Tools:           toolDefs,
			MaxOutputTokens: profile.MaxOutputTokens,
		}
		if profile.UseTemperature {
			temp := profile.Temperature
			req.Temperature = &temp
		}

		resp, cErr := prov.Chat(taskCtx, req)
		budget.RecordLLM(1, resp.Usage.TotalTokens)
		if resp.Usage.TotalTokens == 0 && (resp.Content != "" || len(resp.ToolCalls) > 0) {
			budget.TokensUnknown = true
		}
		r.persistBudget(t.ID, budget)
		if cErr != nil {
			writeLog("[native] llm error: %v", cErr)
			ec := 1
			ex.ExitCode = &ec
			return ec, cErr, nil
		}

		msgs = append(msgs, llm.Message{
			Role:      "assistant",
			Content:   resp.Content,
			ToolCalls: resp.ToolCalls,
		})

		if len(resp.ToolCalls) == 0 {
			writeLog("[native] completed after %d iteration(s), %d tool call(s)", iter+1, totalTools)
			if strings.TrimSpace(resp.Content) != "" {
				writeLog("[native] summary: %s", truncateString(resp.Content, 800))
			}
			ec := 0
			ex.ExitCode = &ec
			return 0, nil, nil
		}

		repeatBlocked := false
		for _, tc := range resp.ToolCalls {
			totalTools++
			if totalTools > maxNativeToolCallsPerAttempt {
				writeLog("[native] max tool calls per attempt (%d) reached", maxNativeToolCallsPerAttempt)
				ec := 1
				ex.ExitCode = &ec
				return ec, fmt.Errorf("native tool call limit (%d) exceeded", maxNativeToolCallsPerAttempt), nil
			}
			sig := tc.Function.Name + ":" + strings.TrimSpace(tc.Function.Arguments)
			seenCalls[sig]++
			if seenCalls[sig] > 3 {
				repeatBlocked = true
				msgs = append(msgs, llm.Message{
					Role:       "tool",
					ToolCallID: tc.ID,
					Name:       tc.Function.Name,
					Content:    fmt.Sprintf("ERROR: repeated identical call %s blocked after 3 attempts; adjust approach or finish.", tc.Function.Name),
				})
				continue
			}

			res := tb.Registry.Execute(taskCtx, tc.Function.Name, tc.Function.Arguments)
			outContent := res.Output
			if !res.OK {
				outContent = "ERROR: " + res.Error
			}
			writeLog("[tool] %s ok=%v (%dms)", tc.Function.Name, res.OK, res.Duration)
			msgs = append(msgs, llm.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
				Content:    outContent,
			})
		}
		if repeatBlocked {
			writeLog("[native] aborted due to repeated identical tool call loop")
			ec := 1
			ex.ExitCode = &ec
			return ec, errors.New("native executor aborted on repeated identical tool call"), nil
		}
	}

	writeLog("[native] max iterations per attempt (%d) reached", maxIter)
	ec := 1
	ex.ExitCode = &ec
	return ec, fmt.Errorf("native executor reached max iterations (%d)", maxIter), nil
}

func buildNativeWriterSystemPrompt() string {
	return `You are AKES Native Writer executing an explicitly approved engineering task inside an isolated workspace.
Operate STRICTLY using the provided workspace tools:
- Research: fs.list, fs.read, fs.search, fs.metadata, git.status, git.diff, git.log, git.show
- Edit: fs.create, fs.apply_patch (preferred for modifying existing files), fs.write (requires expected_sha256 when overwriting), fs.mkdir, fs.move, fs.delete
- Verify: exec.run (allowlisted build/test tools in sandbox), exec.status, exec.cancel

Strict Security & Quality Rules:
1. Work ONLY within the task's allowed_scope. Never attempt path traversal, symlink escapes, .git tampering, or reading secrets.
2. NEVER weaken or delete existing tests just to pass checks.
3. Read files before modifying them and pass expected_sha256 to prevent blind overwrites.
4. Run relevant tests/builds via exec.run before finishing when applicable.
5. You cannot self-approve, modify task requirements, or publish/push; an independent verifier and Critic will audit the real workspace diff.
6. When all requirements and criteria are complete and verified, reply with a concise factual summary without further tool calls.`
}

// compactNativeMessages trims oldest intermediate assistant/tool turns when estimated tokens approach ContextLimit,
// while ALWAYS preserving system prompt (msgs[0]) and initial immutable task/correction specification (msgs[1]).
func compactNativeMessages(msgs []llm.Message, maxEstTokens int) []llm.Message {
	if len(msgs) <= 4 || maxEstTokens <= 0 {
		return msgs
	}
	estimateTokens := func(list []llm.Message) int {
		chars := 0
		for _, m := range list {
			chars += len(m.Content) + 64
			for _, tc := range m.ToolCalls {
				chars += len(tc.Function.Name) + len(tc.Function.Arguments) + 32
			}
		}
		return chars / 4
	}
	if estimateTokens(msgs) <= maxEstTokens {
		return msgs
	}
	// Keep system (0), immutable spec/correction prompt (1), and the most recent tail turns.
	keepTail := 4
	for keepTail > 2 && estimateTokens(append(append([]llm.Message{}, msgs[:2]...), msgs[len(msgs)-keepTail:]...)) > maxEstTokens {
		keepTail--
	}
	if len(msgs)-keepTail <= 2 {
		return msgs
	}
	start := alignNativeTailStart(msgs, len(msgs)-keepTail)
	if start <= 2 {
		return msgs
	}
	compacted := make([]llm.Message, 0, 3+len(msgs)-start)
	compacted = append(compacted, msgs[0], msgs[1], llm.Message{
		Role:    "system",
		Content: fmt.Sprintf("[Context compacted: %d earlier intermediate tool turns omitted to stay within context window while preserving immutable task specification.]", start-2),
	})
	compacted = append(compacted, msgs[start:]...)
	return compacted
}

// alignNativeTailStart moves the compaction cut so the retained tail never
// opens with orphaned role=tool result messages. Every tool result must follow
// an assistant message that declared the matching tool_calls; dropping that
// assistant makes the provider reject the request with HTTP 400 ("No function
// call found for function call output"). Prefer pulling the cut back to the
// owning assistant; when it was fully removed, drop the leading orphan tool
// run instead.
func alignNativeTailStart(msgs []llm.Message, start int) int {
	if start <= 2 || start >= len(msgs) || msgs[start].Role != "tool" {
		return start
	}
	a := start - 1
	for a > 2 && msgs[a].Role != "assistant" {
		a--
	}
	if a >= 2 && msgs[a].Role == "assistant" && len(msgs[a].ToolCalls) > 0 {
		return a
	}
	for start < len(msgs) && msgs[start].Role == "tool" {
		start++
	}
	return start
}

func truncateString(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
