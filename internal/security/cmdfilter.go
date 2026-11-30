package security

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

var (
	pipeToInterpRe = regexp.MustCompile(`(?i)\b(curl|wget|fetch)\b[^|]*\|\s*(sudo\s+)?(sh|bash|zsh|dash|ksh|python\d*|perl|ruby|node)\b`)
	obfuscatedRe   = regexp.MustCompile(`(?i)(\bbase64\s+(-d|--decode)\b.*\|\s*(sudo\s+)?(sh|bash|python|perl)|\beval\s+\$\(|\$'\\x[0-9a-f]{2})`)
	destructiveRe  = regexp.MustCompile(`(?i)(\brm\s+-([a-z]*r[a-z]*f[a-z]*|[a-z]*f[a-z]*r[a-z]*)\s+(/\*?|~|\$HOME|\.\.)(\s|$)|\bmkfs(\.[a-z0-9]+)?\b|\bdd\s+if=/dev/|\bgit\s+push\s+.*(--force|-f)(\s|$))`)
	sensitiveRe    = regexp.MustCompile(`(?i)(\.env\b|/\.ssh/|id_rsa|id_ed25519|vault\.key|master\.key)`)
	networkToolRe  = regexp.MustCompile(`(?i)\b(curl|wget|nc|ncat|netcat|scp|rsync|ssh)\b`)
	urlRe          = regexp.MustCompile(`https?://[^\s'"]+`)
)

// InspectExecCommand performs static pre-execution content inspection on a command and its arguments.
// It complements (never replaces) command allowlists and OS/container sandboxes.
func InspectExecCommand(toolName string, args []string) error {
	joined := strings.TrimSpace(toolName + " " + strings.Join(args, " "))
	if joined == "" {
		return fmt.Errorf("blocked by pre-execution security filter: empty command")
	}

	// 1. Terminal escape sequence injection (OSC / CSI).
	for _, r := range joined {
		if r == '\x1b' || r == '\x07' {
			return fmt.Errorf("blocked by pre-execution security filter: terminal escape sequence detected")
		}
	}

	// 2. Pipe-to-interpreter (e.g. curl ... | bash).
	if pipeToInterpRe.MatchString(joined) {
		return fmt.Errorf("blocked by pre-execution security filter: pipe-to-interpreter execution is not allowed")
	}

	// 3. Obfuscated payload execution.
	if obfuscatedRe.MatchString(joined) {
		return fmt.Errorf("blocked by pre-execution security filter: obfuscated command execution is not allowed")
	}

	// 4. Catastrophic filesystem / git force-push patterns.
	if destructiveRe.MatchString(joined) {
		return fmt.Errorf("blocked by pre-execution security filter: destructive operation is not allowed")
	}

	// 5. Credential / secret file access combined with network tools.
	if sensitiveRe.MatchString(joined) && (networkToolRe.MatchString(joined) || strings.Contains(joined, "|")) {
		return fmt.Errorf("blocked by pre-execution security filter: potential credential exfiltration")
	}

	// 6. Homograph / punycode / non-ASCII lookalike hostnames in URLs.
	for _, rawURL := range urlRe.FindAllString(joined, -1) {
		u, err := url.Parse(rawURL)
		if err != nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if strings.Contains(host, "xn--") || hasNonASCII(host) {
			return fmt.Errorf("blocked by pre-execution security filter: homograph or punycode URL host %q is not allowed", host)
		}
	}

	return nil
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return true
		}
	}
	return false
}
