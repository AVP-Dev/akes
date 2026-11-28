package speech

// Bilingual RU/EN technical ASR prompting & verbatim post-ASR transcript normalization.
// Adapted from AVP-Dev/nyx-vox (commit 8665230592409b29b6b3a49b00eb5d3a2b658fcd, src-tauri/src/prompts.rs).

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/security"
)

const (
	maxASRPromptChars = 600

	baseTechnicalASRPrompt = "Привет! Обсуждаем проект и задачи: AKES, TALOS, NYX Vox, Go, SQLite, FTS5, HTMX, Docker, Linux, GitHub, API, JSON, CLI, Codex, Claude Code, OpenCode, Pi, OMP, worktree, pull request, commit, main, master, dev, endpoint, баг, тест, деплой."

	transcriptRefinementSystemPrompt = `Ты — специализированный модуль пунктуации и нормализации устной технической речи (Speech-to-Text post-formatter).
ПРАВИЛА:
1. Исправляй только пунктуацию, капитализацию, абзацы и очевидные опечатки в распознанных IT-терминах (AKES, Git, SQLite, API, Go, JSON, HTTP, CLI и т.п.).
2. Убирай только явные звуки хезитации ("э-э", "а-а", "ну-у", "хм-м", "ммм"), но СОХРАНЯЙ 100% авторского смысла.
3. КАТЕГОРИЧЕСКИ ЗАПРЕЩЕНО менять или терять: числа, отрицания ("не", "нет", "ни", "not", "never", "no"), имена файлов, ветки, идентификаторы, команды и требования.
4. КАТЕГОРИЧЕСКИ ЗАПРЕЩЕНО отвечать на вопрос пользователя вместо его транскрибации.
5. Верни ТОЛЬКО отформатированный текст без комментариев и пояснений.`
)

var (
	numberTokenRe   = regexp.MustCompile(`\d+(?:[.,:/-]\d+)*`)
	negationTokenRe = regexp.MustCompile(`(?i)(?:^|[\s,.;:!?()\[\]"'«»])(не|нет|ни|нельзя|без|not|no|never|without)(?:$|[\s,.;:!?()\[\]"'«»])`)
)

// BuildTechnicalASRPrompt builds a safe, bounded RU/EN technical vocabulary hint string
// without leaking secrets or private file contents.
func BuildTechnicalASRPrompt(hints []string, redactor *security.Redactor) string {
	var extras []string
	seen := make(map[string]bool)
	for _, h := range hints {
		h = strings.TrimSpace(h)
		if h == "" || len(h) > 64 {
			continue
		}
		if redactor != nil {
			h = redactor.Redact(h)
		}
		// Never include potential key=value assignments or paths with secrets.
		if strings.ContainsAny(h, "=/\\") || security.IsSensitivePath(h) {
			continue
		}
		low := strings.ToLower(h)
		if seen[low] || strings.Contains(strings.ToLower(baseTechnicalASRPrompt), low) {
			continue
		}
		seen[low] = true
		extras = append(extras, h)
		if len(extras) >= 12 {
			break
		}
	}
	prompt := baseTechnicalASRPrompt
	if len(extras) > 0 {
		prompt += " Контекст: " + strings.Join(extras, ", ") + "."
	}
	if len(prompt) > maxASRPromptChars {
		prompt = prompt[:maxASRPromptChars]
	}
	return prompt
}

// NormalizeTranscript applies optional LLM punctuation/term normalization while preserving
// numbers, negations, identifiers, and forbidding assistant Q&A replies.
// If LLM is unavailable or breaks semantic invariants, it falls back safely to rawText.
func NormalizeTranscript(
	ctx context.Context,
	prov llm.Provider,
	redactor *security.Redactor,
	rawText string,
	hints []string,
) (normalized string, formatted bool, fallback bool) {
	rawTrim := strings.TrimSpace(rawText)
	if rawTrim == "" || prov == nil {
		return rawTrim, false, prov == nil
	}

	userMsg := rawTrim
	if len(hints) > 0 {
		safeHint := BuildTechnicalASRPrompt(hints, redactor)
		userMsg = fmt.Sprintf("Контекстные термины: %s\n---\n%s\n---", safeHint, rawTrim)
	}
	temp := 0.0
	resp, err := prov.Chat(ctx, llm.ChatRequest{
		Model: prov.Profile().ModelID,
		Messages: []llm.Message{
			{Role: "system", Content: transcriptRefinementSystemPrompt},
			{Role: "user", Content: userMsg},
		},
		MaxOutputTokens: 1024,
		Temperature:     &temp,
	})
	if err != nil {
		return rawTrim, false, true
	}

	cand := strings.TrimSpace(resp.Content)
	if redactor != nil {
		cand = redactor.Redact(cand)
	}
	if !preservesTranscriptInvariants(rawTrim, cand) {
		return rawTrim, false, true
	}
	return cand, true, false
}

func preservesTranscriptInvariants(raw, candidate string) bool {
	if strings.TrimSpace(candidate) == "" {
		return false
	}
	// Reject bloated Q&A / hallucinated assistant explanations.
	maxLen := len(raw)*2 + 120
	if maxLen < 350 {
		maxLen = 350
	}
	if len(candidate) > maxLen {
		return false
	}

	// Preserve all numeric sequences (versions, ports, counts, issue numbers).
	rawNums := numberTokenRe.FindAllString(raw, -1)
	candNums := numberTokenRe.FindAllString(candidate, -1)
	if len(rawNums) != len(candNums) {
		return false
	}
	for i := range rawNums {
		if rawNums[i] != candNums[i] {
			return false
		}
	}

	// Preserve negation counts so formatting never flips "не удаляй" -> "удаляй".
	rawNeg := negationTokenRe.FindAllString(raw, -1)
	candNeg := negationTokenRe.FindAllString(candidate, -1)
	if len(candNeg) < len(rawNeg) {
		return false
	}
	return true
}
