package policy

import (
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type Override struct {
	Mode              *string  `yaml:"mode,omitempty" json:"mode,omitempty"`
	TrustedRoots      []string `yaml:"trusted_roots,omitempty" json:"trusted_roots,omitempty"`
	DeniedRoots       []string `yaml:"denied_roots,omitempty" json:"denied_roots,omitempty"`
	AllowUnrestricted *bool    `yaml:"allow_unrestricted,omitempty" json:"allow_unrestricted,omitempty"`
}

func LoadOverride(path string) (Override, error) {
	var o Override
	b, err := os.ReadFile(path)
	if err != nil {
		return o, err
	}
	if err := yaml.Unmarshal(b, &o); err != nil {
		return o, err
	}
	return o, nil
}

func (c Config) ApplyOverride(o Override) Config {
	out := c
	if o.Mode != nil && strings.TrimSpace(*o.Mode) != "" {
		out.Mode = ParseMode(*o.Mode)
	}
	if len(o.TrustedRoots) > 0 {
		out.TrustedRoots = append(append([]string{}, out.TrustedRoots...), o.TrustedRoots...)
	}
	if len(o.DeniedRoots) > 0 {
		out.DeniedRoots = append(append([]string{}, out.DeniedRoots...), o.DeniedRoots...)
	}
	if o.AllowUnrestricted != nil {
		v := *o.AllowUnrestricted
		out.AllowUnrestricted = &v
	}
	return out
}

// DiscoverOverride searches for .akes/policy.yaml starting from start dirs and walking up.
// It only accepts overrides found within allowedRoots (trusted/workspace roots) to prevent
// untrusted directories from escalating policy.
func DiscoverOverride(startDirs []string, allowedRoots []string) (Override, string, bool) {
	allowed := normalizeRoots(allowedRoots)
	for _, start := range startDirs {
		start = strings.TrimSpace(start)
		if start == "" {
			continue
		}
		canon, err := CanonicalizePath(start, PathMayCreate)
		if err != nil {
			continue
		}
		cur := canon
		for i := 0; i < 32; i++ {
			// Only consider directories that are within allowed roots (or equal) to avoid
			// reading untrusted .akes/policy.yaml from arbitrary parent paths.
			if !pathWithinAnyRoot(cur, allowed) {
				parent := filepath.Dir(cur)
				if parent == cur {
					break
				}
				cur = parent
				continue
			}
			candidate := filepath.Join(cur, ".akes", "policy.yaml")
			canonCandidate, err := CanonicalizePath(candidate, PathMayCreate)
			if err == nil {
				akesDir := filepath.Dir(canonCandidate)
				if pathWithinAnyRoot(akesDir, allowed) {
					if st, statErr := os.Stat(canonCandidate); statErr == nil && !st.IsDir() {
						ov, loadErr := LoadOverride(canonCandidate)
						if loadErr == nil {
							return ov, canonCandidate, true
						}
					}
				}
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}
	return Override{}, "", false
}

func pathWithinAnyRoot(path string, roots []string) bool {
	for _, r := range roots {
		if isWithin(r, path) {
			return true
		}
	}
	return false
}
