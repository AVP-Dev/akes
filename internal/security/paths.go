package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrPathTraversal       = errors.New("path escapes allowed root")
	ErrSensitiveFile       = errors.New("access to sensitive file is denied")
	ErrGitMetadata         = errors.New("modifying or reading .git internals directly is forbidden")
	ErrOutOfScope          = errors.New("path is outside allowed scope")
	ErrReservedPath        = errors.New("reserved path segment")
	ErrPathRequired        = errors.New("file path is required")
	ErrRootContainsSymlink = errors.New("root contains a symlink or changed while opening")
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

// WorkspacePathOptions controls optional ValidateWorkspaceRelPath checks.
type WorkspacePathOptions struct {
	// ForbidGit rejects .git paths (and symlink targets resolving into .git).
	ForbidGit bool
	// AllowedScope, when CheckScope is true and non-empty, restricts paths to the listed prefixes.
	AllowedScope []string
	CheckScope   bool
	// ReservedPrefixes rejects any path segment starting with one of these prefixes.
	ReservedPrefixes []string
	// CheckSymlinkTarget resolves an existing target (or nearest existing ancestor
	// handling is left to SafeJoin) and rejects escapes/sensitive/git targets.
	// Enabled by default semantics for both former consumers; set
	// DisableSymlinkTargetCheck to skip (not used by current callers).
	DisableSymlinkTargetCheck bool
}

func isGitRelPath(rel string) bool {
	s := filepath.ToSlash(filepath.Clean(rel))
	return s == ".git" || strings.HasPrefix(s, ".git/")
}

func matchesScopePrefixes(norm string, allowed []string) bool {
	for _, prefix := range allowed {
		p := strings.TrimSuffix(filepath.ToSlash(filepath.Clean(prefix)), "/")
		if p == "." || p == "*" || norm == p || strings.HasPrefix(norm, p+"/") {
			return true
		}
	}
	return false
}

// ValidateWorkspaceRelPath validates a relative path inside root and returns the
// cleaned slash-normalized relative path. It rejects empty/absolute/traversal
// paths, paths escaping root via symlinks (SafeJoin + existing-target check),
// and sensitive files. Optional checks (.git, allowed scope, reserved segment
// prefixes) are enabled via WorkspacePathOptions.
func ValidateWorkspaceRelPath(root, rel string, opts WorkspacePathOptions) (string, error) {
	p := strings.TrimSpace(rel)
	if p == "" {
		return "", ErrPathRequired
	}
	if strings.ContainsRune(p, 0) {
		return "", ErrPathTraversal
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return "", ErrPathTraversal
	}
	norm := filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
	if norm == "." || norm == ".." || strings.HasPrefix(norm, "../") {
		return "", ErrPathTraversal
	}
	if opts.ForbidGit && isGitRelPath(norm) {
		return "", ErrGitMetadata
	}
	if IsSensitivePath(norm) {
		return "", ErrSensitiveFile
	}
	for _, seg := range strings.Split(norm, "/") {
		for _, prefix := range opts.ReservedPrefixes {
			if prefix != "" && strings.HasPrefix(seg, prefix) {
				return "", fmt.Errorf("%w: %s", ErrReservedPath, prefix)
			}
		}
	}
	if opts.CheckScope && len(opts.AllowedScope) > 0 && !matchesScopePrefixes(norm, opts.AllowedScope) {
		return "", fmt.Errorf("%w: %s not in %v", ErrOutOfScope, norm, opts.AllowedScope)
	}
	full, err := SafeJoin(root, norm)
	if err != nil {
		return "", err
	}
	if !opts.DisableSymlinkTargetCheck {
		if realTarget, err := filepath.EvalSymlinks(full); err == nil {
			realBase := root
			if resolved, rErr := filepath.EvalSymlinks(root); rErr == nil {
				realBase = resolved
			}
			realRel, relErr := filepath.Rel(realBase, realTarget)
			if relErr != nil || realRel == ".." || strings.HasPrefix(filepath.ToSlash(realRel), "../") {
				return "", ErrPathTraversal
			}
			if opts.ForbidGit && isGitRelPath(realRel) {
				return "", ErrGitMetadata
			}
			if IsSensitivePath(realRel) {
				return "", ErrSensitiveFile
			}
		}
	}
	return norm, nil
}

// OpenRootNoFollow opens abs as an os.Root by descending component-by-component
// from the filesystem root, rejecting any symlinked component or a root that
// changes during opening (TOCTOU guard).
func OpenRootNoFollow(abs string) (*os.Root, error) {
	if !filepath.IsAbs(abs) {
		return nil, errors.New("root path is not absolute")
	}
	volume := filepath.VolumeName(abs)
	base := volume + string(os.PathSeparator)
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	current := base
	rest := strings.TrimPrefix(filepath.Clean(abs), base)
	for _, component := range strings.Split(rest, string(os.PathSeparator)) {
		if component == "" || component == "." {
			continue
		}
		next, openErr := root.OpenRoot(component)
		_ = root.Close()
		if openErr != nil {
			return nil, openErr
		}
		current = filepath.Join(current, component)
		pathInfo, pathErr := os.Lstat(current)
		rootInfo, rootErr := next.Stat(".")
		if pathErr != nil || rootErr != nil || pathInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(pathInfo, rootInfo) {
			_ = next.Close()
			return nil, ErrRootContainsSymlink
		}
		root = next
	}
	return root, nil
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
