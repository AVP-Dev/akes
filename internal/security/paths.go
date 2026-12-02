package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrPathTraversal = errors.New("path escapes allowed root")
	ErrSensitiveFile = errors.New("access to sensitive file is denied")
)

var sensitiveBasenames = map[string]bool{
	".env":             true,
	".npmrc":           true,
	".netrc":           true,
	"_netrc":           true,
	".pypirc":          true,
	".git-credentials": true,
	"id_rsa":           true,
	"id_dsa":           true,
	"id_ecdsa":         true,
	"id_ed25519":       true,
	"credentials":      true,
	"credentials.json": true,
	"secrets.yaml":     true,
	"secrets.yml":      true,
	"akes.yaml":        true,
	"akes.local.yaml":  true,
}

var sensitiveExtensions = map[string]bool{
	".pem":             true,
	".key":             true,
	".p12":             true,
	".pfx":             true,
	".kdb":             true,
	".jks":             true,
	".keystore":        true,
	".p8":              true,
	".ppk":             true,
	".mobileprovision": true,
}

var sensitiveDirs = map[string]bool{
	".git":     true,
	".secrets": true,
	".ssh":     true,
	".aws":     true,
	".gnupg":   true,
	".kube":    true,
	".docker":  true,
}

// SafeJoin resolves rel inside baseRoot and prevents path traversal and symlink escapes,
// including when intermediate or leaf path components do not exist yet.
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

	trimmedRel := strings.TrimSpace(rel)
	if strings.HasPrefix(trimmedRel, "/") || strings.HasPrefix(trimmedRel, `\`) || filepath.VolumeName(trimmedRel) != "" {
		return "", ErrPathTraversal
	}
	cleaned := filepath.Clean(rel)
	if filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, `\`) || filepath.VolumeName(cleaned) != "" {
		return "", ErrPathTraversal
	}
	joined := filepath.Join(absBase, cleaned)
	if !isWithin(absBase, joined) {
		return "", ErrPathTraversal
	}

	// Verify the deepest existing ancestor does not escape absBase via symlink.
	checkPath := joined
	for {
		if realPath, err := filepath.EvalSymlinks(checkPath); err == nil {
			if !isWithin(absBase, realPath) {
				return "", ErrPathTraversal
			}
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", ErrPathTraversal
		}
		parent := filepath.Dir(checkPath)
		if parent == checkPath || !isWithin(absBase, parent) {
			break
		}
		checkPath = parent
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
		if sensitiveDirs[strings.ToLower(part)] {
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
