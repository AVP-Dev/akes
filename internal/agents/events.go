package agents

// Structured JSON event parsing & auth/rate-limit diagnostics for external CLI agents.
// Adapted from AVP-Dev/talos (commit e08b8192ce094a39531daa2447014c2609af459d, src/adapter/mod.rs & codex.rs).

import (
	"encoding/json"
	"strings"
)

// ParsedEvent captures structured telemetry extracted from a single CLI JSON/text output line.
type ParsedEvent struct {
	EventType     string `json:"event_type"` // agent_progress, agent_output, agent_error
	SessionID     string `json:"session_id,omitempty"`
	Summary       string `json:"summary,omitempty"`
	IsAuthFailure bool   `json:"is_auth_failure,omitempty"`
	IsRateLimit   bool   `json:"is_rate_limit,omitempty"`
}

// MentionsAuthFailure returns true when CLI output reports missing login, expired session, or invalid credentials.
func MentionsAuthFailure(text string) bool {
	low := strings.ToLower(text)
	for _, marker := range []string{
		"not logged in",
		"authentication required",
		"authentication_required",
		"unauthorized",
		"status 401",
		"api key is missing",
		"invalid api key",
		"please run /login",
		"re-authenticate",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// MentionsRateLimit returns true when CLI output reports quota/429 throttling.
func MentionsRateLimit(text string) bool {
	low := strings.ToLower(text)
	for _, marker := range []string{
		"rate limit",
		"rate_limit",
		"too many requests",
		"status 429",
		"quota exceeded",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// ParseStructuredLine extracts unified progress/output/error/session_id events from a single line
// emitted by --json / --output-format stream-json CLI adapters.
func ParseStructuredLine(adapterType, line string) (ParsedEvent, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return ParsedEvent{}, false
	}
	isAuth := MentionsAuthFailure(trimmed)
	isRate := MentionsRateLimit(trimmed)

	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		var raw map[string]any
		if err := json.Unmarshal([]byte(trimmed), &raw); err == nil {
			ev := ParsedEvent{
				EventType:     "agent_progress",
				IsAuthFailure: isAuth,
				IsRateLimit:   isRate,
			}
			for _, key := range []string{"session_id", "sessionId", "thread_id", "conversation_id"} {
				if v, ok := raw[key].(string); ok && strings.TrimSpace(v) != "" {
					ev.SessionID = strings.TrimSpace(v)
					break
				}
			}
			if typ, _ := raw["type"].(string); typ != "" {
				lowT := strings.ToLower(typ)
				switch {
				case strings.Contains(lowT, "error") || strings.Contains(lowT, "fail"):
					ev.EventType = "agent_error"
				case strings.Contains(lowT, "result") || strings.Contains(lowT, "message") || strings.Contains(lowT, "assistant"):
					ev.EventType = "agent_output"
				default:
					ev.EventType = "agent_progress"
				}
			}
			for _, key := range []string{"message", "text", "content", "summary", "error", "type"} {
				if v, ok := raw[key].(string); ok && strings.TrimSpace(v) != "" {
					ev.Summary = truncateEventSummary(v, 280)
					break
				}
			}
			if ev.IsAuthFailure || ev.IsRateLimit {
				ev.EventType = "agent_error"
			}
			return ev, ev.SessionID != "" || ev.Summary != "" || ev.IsAuthFailure || ev.IsRateLimit
		}
	}

	if isAuth || isRate {
		return ParsedEvent{
			EventType:     "agent_error",
			Summary:       truncateEventSummary(trimmed, 280),
			IsAuthFailure: isAuth,
			IsRateLimit:   isRate,
		}, true
	}
	return ParsedEvent{}, false
}

func truncateEventSummary(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
