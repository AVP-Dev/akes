package security

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

var (
	ErrPathTraversal = errors.New("path escapes allowed root")
	ErrSensitiveFile = errors.New("access to sensitive file is denied")
)

var sensitiveBasenames = map[string]bool{
	".env":            true,
	".npmrc":          true,
	".netrc":          true,
	".pypirc":         true,
	"id_rsa":          true,
	"id_dsa":          true,
	"id_ecdsa":        true,
	"id_ed25519":      true,
	"credentials":     true,
	"akes.yaml":       true,
	"akes.local.yaml": true,
}

var sensitiveExtensions = map[string]bool{
	".pem": true,
	".key": true,
	".p12": true,
	".pfx": true,
	".kdb": true,
}

// SafeJoin resolves rel inside baseRoot and prevents path traversal and symlink escapes.
func SafeJoin(baseRoot, rel string) (string, error) {
	if strings.ContainsRune(rel, 0) || strings.ContainsRune(baseRoot, 0) {
		return "", ErrPathTraversal
	}
	absBase, err := filepath.Abs(baseRoot)
	if err != nil {
		return "", fmt.Errorf("resolve base root: %w", err)
	}
	if realBase, err := filepath.EvalSymlinks(absBase); err == nil {
		absBase = realBase
	}

	cleaned := filepath.Clean(rel)
	if filepath.IsAbs(cleaned) {
		return "", ErrPathTraversal
	}
	joined := filepath.Join(absBase, cleaned)
	if !isWithin(absBase, joined) {
		return "", ErrPathTraversal
	}
	if realJoined, err := filepath.EvalSymlinks(joined); err == nil {
		if !isWithin(absBase, realJoined) {
			return "", ErrPathTraversal
		}
	}
	return joined, nil
}

func isWithin(base, target string) bool {
	if target == base {
		return true
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// IsSensitivePath reports whether a relative or absolute path points to secrets/private keys.
func IsSensitivePath(p string) bool {
	norm := filepath.ToSlash(filepath.Clean(p))
	parts := strings.Split(norm, "/")
	for _, part := range parts {
		if part == ".git" || part == ".secrets" || part == ".ssh" {
			return true
		}
	}
	base := strings.ToLower(filepath.Base(norm))
	if sensitiveBasenames[base] || strings.HasPrefix(base, ".env.") {
		// Allow explicitly non-secret example files
		if strings.HasSuffix(base, ".example") || strings.HasSuffix(base, ".sample") || strings.HasSuffix(base, ".template") {
			return false
		}
		return true
	}
	ext := strings.ToLower(filepath.Ext(base))
	return sensitiveExtensions[ext]
}
