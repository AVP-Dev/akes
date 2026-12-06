package policy

import (
	"path/filepath"
	"sort"
	"strings"
)

// ClassifyShellCommand returns an impact class and normalized command name for a host shell command.
// It is conservative: unknown commands default to MODIFY.
func ClassifyShellCommand(command string, args []string) (Impact, string) {
	cmd := strings.ToLower(strings.TrimSpace(command))
	base := strings.ToLower(filepath.Base(cmd))
	if base == "" {
		base = cmd
	}
	argv := append([]string(nil), args...)

	// wrappers
	if base == "sudo" {
		if len(argv) == 0 {
			return ImpactModify, base
		}
		return ClassifyShellCommand(argv[0], argv[1:])
	}
	if base == "env" {
		i := 0
		for i < len(argv) {
			a := argv[i]
			if a == "--" {
				i++
				break
			}
			if strings.Contains(a, "=") || strings.HasPrefix(a, "-") {
				i++
				continue
			}
			break
		}
		if i < len(argv) {
			return ClassifyShellCommand(argv[i], argv[i+1:])
		}
		return ImpactModify, base
	}

	inspect := map[string]bool{
		"ls": true, "pwd": true, "whoami": true, "id": true, "date": true, "uname": true,
		"df": true, "du": true, "free": true, "ps": true, "top": true, "uptime": true,
		"stat": true, "file": true, "wc": true, "head": true, "tail": true, "cat": true,
		"grep": true, "rg": true, "find": true, "which": true, "whereis": true, "env": true,
		"printenv": true, "echo": true, "hostname": true, "lsblk": true, "mount": true,
		"docker": false, // handled specially
		"git":    false,
	}
	additive := map[string]bool{
		"mkdir": true,
	}
	modify := map[string]bool{
		"touch": true, "cp": true, "mv": true, "ln": true, "chmod": true, "chown": true, "chgrp": true,
		"tee": true, "sed": true, "awk": true, "perl": true, "python": true, "python3": true, "node": true,
		"npm": true, "pnpm": true, "yarn": true, "go": true, "cargo": true, "make": true,
	}
	destructive := map[string]bool{
		"rm": true, "rmdir": true, "dd": true, "mkfs": true, "shutdown": true, "reboot": true,
		"kill": true, "killall": true, "pkill": true,
	}

	if destructive[base] {
		return ImpactDestructive, base
	}
	if additive[base] {
		return ImpactAdditive, base
	}
	if inspect[base] {
		return ImpactInspect, base
	}
	if modify[base] {
		return ImpactModify, base
	}

	switch base {
	case "git":
		return classifyGit(argv)
	case "docker":
		return classifyDocker(argv)
	case "systemctl":
		if len(argv) > 0 && (argv[0] == "status" || argv[0] == "show" || argv[0] == "list-units" || argv[0] == "list-unit-files") {
			return ImpactInspect, base
		}
		return ImpactModify, base
	case "launchctl":
		if len(argv) > 0 && (argv[0] == "list" || argv[0] == "print") {
			return ImpactInspect, base
		}
		return ImpactModify, base
	default:
		return ImpactModify, base
	}
}

func classifyGit(args []string) (Impact, string) {
	sub := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				sub = args[i+1]
			}
			break
		}
		if strings.HasPrefix(a, "-") {
			// skip common options with values
			if a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" {
				i++
			}
			continue
		}
		sub = a
		break
	}
	sub = strings.ToLower(strings.TrimSpace(sub))
	switch sub {
	case "status", "diff", "log", "show", "branch", "remote", "rev-parse", "ls-files", "ls-tree", "cat-file", "describe", "blame", "grep", "config", "version", "help":
		// `git branch -D/-d` is destructive, `git remote add/remove` is modify; refine below.
		if sub == "branch" {
			for _, a := range args {
				if a == "-d" || a == "-D" || a == "--delete" {
					return ImpactDestructive, "git"
				}
			}
		}
		if sub == "remote" {
			for _, a := range args {
				if a == "remove" || a == "rm" || a == "set-url" || a == "add" || a == "rename" || a == "prune" {
					return ImpactModify, "git"
				}
			}
		}
		return ImpactInspect, "git"
	case "clone", "init":
		return ImpactAdditive, "git"
	case "fetch", "pull", "checkout", "switch", "restore", "add", "commit", "merge", "rebase", "cherry-pick", "tag", "stash", "apply", "am", "submodule", "worktree":
		// worktree remove/prune can be destructive-ish but usually managed by AKES; classify as modify unless explicit remove.
		if sub == "worktree" {
			for _, a := range args {
				if a == "remove" || a == "prune" {
					return ImpactDestructive, "git"
				}
			}
		}
		if sub == "stash" {
			for _, a := range args {
				if a == "drop" || a == "clear" {
					return ImpactDestructive, "git"
				}
			}
		}
		return ImpactModify, "git"
	case "clean":
		return ImpactDestructive, "git"
	case "reset":
		for _, a := range args {
			if a == "--hard" {
				return ImpactDestructive, "git"
			}
		}
		return ImpactModify, "git"
	case "push":
		for _, a := range args {
			if a == "--force" || a == "--force-with-lease" || strings.HasPrefix(a, "--force=") {
				return ImpactDestructive, "git"
			}
			if a == "--delete" || a == "-d" {
				return ImpactDestructive, "git"
			}
		}
		return ImpactModify, "git"
	case "rm":
		return ImpactDestructive, "git"
	default:
		return ImpactModify, "git"
	}
}

func classifyDocker(args []string) (Impact, string) {
	sub := ""
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		sub = strings.ToLower(a)
		break
	}
	switch sub {
	case "ps", "images", "version", "info", "logs", "inspect", "stats":
		return ImpactInspect, "docker"
	case "rm", "rmi", "prune", "kill", "compose":
		if sub == "compose" {
			for _, a := range args {
				if a == "down" || a == "rm" {
					return ImpactDestructive, "docker"
				}
				if a == "ps" || a == "logs" {
					return ImpactInspect, "docker"
				}
			}
			return ImpactModify, "docker"
		}
		return ImpactDestructive, "docker"
	case "build", "run", "pull", "start", "stop", "restart", "exec", "create", "network", "volume":
		if sub == "network" || sub == "volume" {
			for _, a := range args {
				if a == "rm" || a == "prune" {
					return ImpactDestructive, "docker"
				}
				if a == "ls" || a == "inspect" {
					return ImpactInspect, "docker"
				}
			}
		}
		if sub == "stop" || sub == "restart" || sub == "kill" {
			return ImpactModify, "docker"
		}
		return ImpactModify, "docker"
	default:
		return ImpactModify, "docker"
	}
}

// ExtractShellPaths returns best-effort absolute/relative paths referenced by a command.
func ExtractShellPaths(command string, args []string, workDir string) []string {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(command)))
	out := []string{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || p == "-" {
			return
		}
		// ignore URLs/remote git refs
		if strings.Contains(p, "://") || strings.HasPrefix(p, "git@") {
			return
		}
		if looksLikeOption(p) {
			return
		}
		if filepath.IsAbs(p) || strings.HasPrefix(p, "~") || strings.HasPrefix(p, ".") || strings.ContainsRune(p, filepath.Separator) {
			out = append(out, p)
			return
		}
		// For common file/path-taking commands, treat bare args as path-like.
		if commandTakesPathArgs(base) {
			out = append(out, p)
		}
	}

	switch base {
	case "mkdir", "rmdir", "rm", "ls", "cat", "stat", "file", "touch", "chmod", "chown", "cp", "mv", "ln":
		for _, a := range args {
			add(a)
		}
	case "git":
		// handle clone target path and -C path
		for i := 0; i < len(args); i++ {
			a := args[i]
			if a == "-C" && i+1 < len(args) {
				out = append(out, args[i+1])
				i++
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			// positional: git clone <repo> <dir>
		}
		// collect positional non-option non-url args; for clone last is likely target dir.
		var pos []string
		skipNext := false
		for i, a := range args {
			if skipNext {
				skipNext = false
				continue
			}
			if a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" {
				skipNext = true
				_ = i
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			pos = append(pos, a)
		}
		if len(pos) >= 1 {
			sub := strings.ToLower(pos[0])
			if sub == "clone" {
				if len(pos) >= 3 {
					add(pos[2]) // target dir
				} else if len(pos) == 2 {
					// clone <url> => creates ./<repo> in workdir
					repo := pos[1]
					name := strings.TrimSuffix(filepath.Base(strings.TrimSuffix(repo, ".git")), ".git")
					if name != "" && name != "." && name != string(filepath.Separator) {
						out = append(out, filepath.Join(workDir, name))
					}
				}
			} else if sub == "-C" && len(pos) > 2 {
				// already handled
			}
		}
	case "find":
		// first non-option args that exist as paths/expressions boundary
		for _, a := range args {
			if a == "-name" || a == "-type" || a == "-maxdepth" || a == "-mindepth" || a == "-exec" || a == "-print" || a == "-delete" {
				break
			}
			add(a)
		}
	default:
		for _, a := range args {
			add(a)
		}
	}

	// de-dup
	seen := map[string]bool{}
	uniq := make([]string, 0, len(out))
	for _, p := range out {
		p = filepath.Clean(p)
		if p == "." || p == "" || seen[p] {
			continue
		}
		seen[p] = true
		uniq = append(uniq, p)
	}
	sort.Strings(uniq)
	return uniq
}

func looksLikeOption(s string) bool {
	return strings.HasPrefix(s, "-") && s != "-" && s != "--"
}

func commandTakesPathArgs(base string) bool {
	switch base {
	case "mkdir", "rmdir", "rm", "touch", "cat", "ls", "cp", "mv", "ln", "stat", "file", "chmod", "chown", "tee":
		return true
	default:
		return false
	}
}
