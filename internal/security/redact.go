package security

import (
	"regexp"
	"strings"
	"sync"
)

var (
	secretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`nvapi-[A-Za-z0-9_-]{16,}`),
		regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`),
		regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
		regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{16,}`),
		regexp.MustCompile(`sk-(proj|svcacct)-[A-Za-z0-9_-]{16,}`),
		regexp.MustCompile(`sk-[A-Za-z0-9]{20,}`),
		regexp.MustCompile(`AIza[0-9A-Za-z_-]{35}`),
		regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
		regexp.MustCompile(`(?i)(authorization\s*:\s*bearer\s+)[A-Za-z0-9._~+/=-]{8,}`),
		regexp.MustCompile(`(?i)((?:api[_-]?key|access[_-]?token|auth[_-]?token|secret[_-]?key|password|passwd|token)\s*[:=]\s*["']?)([^\s"']{6,})`),
		regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	}
)

// Redactor masks known secret values and common secret patterns in text.
type Redactor struct {
	mu      sync.RWMutex
	secrets []string
}

// NewRedactor creates a Redactor seeded with explicit secret strings.
func NewRedactor(secrets ...string) *Redactor {
	r := &Redactor{}
	r.AddSecrets(secrets...)
	return r
}

// AddSecrets registers additional exact secret values to mask.
func (r *Redactor) AddSecrets(secrets ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if len(s) >= 6 {
			r.secrets = append(r.secrets, s)
		}
	}
}

// Redact replaces exact secrets and known secret patterns with [REDACTED].
func (r *Redactor) Redact(input string) string {
	if input == "" {
		return ""
	}
	out := input
	if r != nil {
		r.mu.RLock()
		secrets := make([]string, len(r.secrets))
		copy(secrets, r.secrets)
		r.mu.RUnlock()
		for _, s := range secrets {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
	}
	for i, re := range secretPatterns {
		switch i {
		case 8, 9:
			out = re.ReplaceAllString(out, "${1}[REDACTED]")
		default:
			out = re.ReplaceAllString(out, "[REDACTED]")
		}
	}
	return out
}
