package projects

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// CheckDef configures a deterministic verification command associated with a project.
type CheckDef struct {
	Name           string   `json:"name"`
	Tool           string   `json:"tool"`
	Args           []string `json:"args,omitempty"`
	WorkingDir     string   `json:"working_dir,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	Required       bool     `json:"required"`
}

// AllowedCheckTools explicitly allowlists executables permitted for deterministic project checks.
// Adapted from TALOS (AVP-Dev/talos, commit e08b8192ce094a39531daa2447014c2609af459d, src/checks.rs):
// shell interpreters (sh, bash, zsh) are intentionally omitted to block arbitrary command strings.
var AllowedCheckTools = map[string]bool{
	"go":      true,
	"cargo":   true,
	"npm":     true,
	"pnpm":    true,
	"bun":     true,
	"yarn":    true,
	"npx":     true,
	"node":    true,
	"python3": true,
	"pytest":  true,
	"ruff":    true,
	"make":    true,
	"cmake":   true,
	"ctest":   true,
	"mvn":     true,
	"gradle":  true,
	"dotnet":  true,
	"true":    true,
	"false":   true,
}

// ValidateCheckDefs verifies check definitions against tool allowlist, unique names, and relative paths.
func ValidateCheckDefs(defs []CheckDef) error {
	seen := make(map[string]bool, len(defs))
	for i := range defs {
		name := strings.TrimSpace(defs[i].Name)
		if name == "" {
			return fmt.Errorf("check[%d]: name is required", i)
		}
		if seen[name] {
			return fmt.Errorf("check[%d]: duplicate check name %q", i, name)
		}
		seen[name] = true

		tool := strings.TrimSpace(defs[i].Tool)
		if tool == "" {
			return fmt.Errorf("check %q: tool is required", name)
		}
		if strings.ContainsAny(tool, `/\`) {
			return fmt.Errorf("check %q: tool must be a bare allowlisted command name, not a path", name)
		}
		if !AllowedCheckTools[tool] {
			return fmt.Errorf("check %q: tool %q is not in allowlist", name, tool)
		}

		wd := strings.TrimSpace(defs[i].WorkingDir)
		if wd != "" && wd != "." {
			if filepath.IsAbs(wd) {
				return fmt.Errorf("check %q: working_dir must be relative", name)
			}
			clean := filepath.ToSlash(filepath.Clean(wd))
			if clean == ".." || strings.HasPrefix(clean, "../") {
				return fmt.Errorf("check %q: working_dir escapes workspace", name)
			}
		}
		if defs[i].TimeoutSeconds < 0 || defs[i].TimeoutSeconds > 600 {
			return errors.New("check timeout_seconds must be between 0 and 600")
		}
	}
	return nil
}
