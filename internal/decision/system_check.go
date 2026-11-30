package decision

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Required RAM in megabytes for text-only decision models.
// Julia 2 INT8 consumes ~1.8-2.2 GB RAM in text-only inference.
// Julia 2 INT4 consumes ~1.2-1.5 GB RAM in text-only inference.
const (
	RequiredRAMMBInt8 = 2000
	RequiredRAMMBInt4 = 1500

	RequiredDiskBytesInt8 = 2500 * 1024 * 1024
	RequiredDiskBytesInt4 = 2000 * 1024 * 1024
)

// CheckSystemResources verifies available RAM and disk space for Julia 2.
// It avoids hardcoded arbitrary thresholds and checks actual system capacity.
func CheckSystemResources(path string, precision string) error {
	requiredDisk := int64(RequiredDiskBytesInt8)
	requiredRAM := RequiredRAMMBInt8
	if strings.EqualFold(precision, "int4") {
		requiredDisk = RequiredDiskBytesInt4
		requiredRAM = RequiredRAMMBInt4
	}

	// 1. Check disk space
	if path != "" {
		free, err := availableDiskBytes(path)
		if err == nil && free < requiredDisk {
			return fmt.Errorf("insufficient disk space for Julia 2 %s: available %d MB, required %d MB",
				precision, free/(1024*1024), requiredDisk/(1024*1024))
		}
	}

	// 2. Check available RAM
	availRAM, err := availableRAMMB()
	if err == nil && availRAM > 0 && availRAM < requiredRAM {
		return fmt.Errorf("insufficient available RAM for Julia 2 %s: available %d MB, required %d MB",
			precision, availRAM, requiredRAM)
	}

	return nil
}

func availableDiskBytes(path string) (int64, error) {
	checkPath := path
	for {
		if st, err := os.Stat(checkPath); err == nil && st.IsDir() {
			break
		}
		parent := checkPath[:strings.LastIndex(checkPath, string(os.PathSeparator))]
		if parent == "" || parent == checkPath {
			checkPath = "."
			break
		}
		checkPath = parent
	}

	var st syscall.Statfs_t
	if err := syscall.Statfs(checkPath, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

func availableRAMMB() (int, error) {
	switch runtime.GOOS {
	case "linux":
		f, err := os.Open("/proc/meminfo")
		if err != nil {
			return 0, err
		}
		defer f.Close()
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "MemAvailable:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					kb, err := strconv.Atoi(fields[1])
					if err == nil {
						return kb / 1024, nil
					}
				}
			}
		}
		return 0, errors.New("MemAvailable not found in /proc/meminfo")
	case "darwin":
		// On macOS parse vm_stat to calculate actual available memory (free + inactive + purgeable + speculative)
		out, err := exec.Command("vm_stat").Output()
		if err == nil {
			availMB, parseErr := parseVMStatOutput(string(out))
			if parseErr == nil && availMB > 0 {
				return availMB, nil
			}
		}
		// Fallback to sysctl hw.memsize if vm_stat is unavailable
		cmd := exec.Command("sysctl", "-n", "hw.memsize")
		out, err = cmd.Output()
		if err == nil {
			bytes, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
			if err == nil {
				return int(bytes / (1024 * 1024) / 4), nil
			}
		}
		return 0, err
	default:
		return 0, nil // Unsupported OS; do not block
	}
}

// parseVMStatOutput parses macOS vm_stat output to compute available RAM in megabytes.
func parseVMStatOutput(out string) (int, error) {
	pageSize := 4096
	// Match: Mach Virtual Memory Statistics: (page size of 16384 bytes)
	lines := strings.Split(out, "\n")
	if len(lines) > 0 && strings.Contains(lines[0], "page size of") {
		start := strings.Index(lines[0], "page size of ")
		if start != -1 {
			rem := lines[0][start+len("page size of "):]
			end := strings.Index(rem, " bytes")
			if end != -1 {
				if ps, err := strconv.Atoi(rem[:end]); err == nil && ps > 0 {
					pageSize = ps
				}
			}
		}
	}

	var freePages, inactivePages, purgeablePages, speculativePages int64
	for _, line := range lines {
		line = strings.TrimSpace(line)
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		valStr := strings.TrimSpace(parts[1])
		valStr = strings.TrimSuffix(valStr, ".")
		val, err := strconv.ParseInt(valStr, 10, 64)
		if err != nil {
			continue
		}
		switch key {
		case "Pages free":
			freePages = val
		case "Pages inactive":
			inactivePages = val
		case "Pages purgeable":
			purgeablePages = val
		case "Pages speculative":
			speculativePages = val
		}
	}

	availPages := freePages + inactivePages + purgeablePages + speculativePages
	if availPages == 0 {
		return 0, errors.New("no available pages found in vm_stat output")
	}
	availBytes := availPages * int64(pageSize)
	return int(availBytes / (1024 * 1024)), nil
}

// FindPythonExecutable resolves a Python 3 executable capable of running Julia 2.
func FindPythonExecutable(customPath string) (string, error) {
	var candidates []string
	if strings.TrimSpace(customPath) != "" {
		candidates = append(candidates, customPath)
	}
	if env := os.Getenv("AKES_DECISION_PYTHON"); env != "" {
		candidates = append(candidates, env)
	}
	candidates = append(candidates,
		"/tmp/eval-venv/bin/python3",
		"/tmp/eval-venv/bin/python",
	)
	if p, err := exec.LookPath("python3"); err == nil {
		candidates = append(candidates, p)
	}
	if p, err := exec.LookPath("python"); err == nil {
		candidates = append(candidates, p)
	}

	for _, cand := range candidates {
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			if err := validatePythonEnvironment(cand); err == nil {
				return cand, nil
			}
		}
	}

	return "", errors.New("no compatible Python 3 environment found (requires torch, safetensors, tokenizers, numpy)")
}

// EnsurePythonRuntime checks if a valid Python environment exists at venvDir.
// If not, it discovers host python3, creates a virtual environment at venvDir,
// and installs the required packages (torch, safetensors, tokenizers, numpy).
func EnsurePythonRuntime(ctx context.Context, venvDir string) (string, error) {
	if strings.TrimSpace(venvDir) == "" {
		return "", errors.New("empty venv directory")
	}

	pyBin := filepath.Join(venvDir, "bin", "python3")
	if runtime.GOOS == "windows" {
		pyBin = filepath.Join(venvDir, "Scripts", "python.exe")
	}

	// If venv already exists and passes validation, reuse it
	if st, err := os.Stat(pyBin); err == nil && !st.IsDir() {
		if err := validatePythonEnvironment(pyBin); err == nil {
			return pyBin, nil
		}
	}

	// Find host python3
	hostPython, err := exec.LookPath("python3")
	if err != nil {
		hostPython, err = exec.LookPath("python")
	}
	if err != nil {
		return "", fmt.Errorf("host python3 is required for automatic runtime bootstrap: %w", err)
	}

	// 1. Create venv
	if err := os.MkdirAll(filepath.Dir(venvDir), 0o750); err != nil {
		return "", fmt.Errorf("create runtime parent dir: %w", err)
	}

	venvCmd := exec.CommandContext(ctx, hostPython, "-m", "venv", venvDir)
	if out, err := venvCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("create virtual environment at %q: %s (%w)", venvDir, strings.TrimSpace(string(out)), err)
	}

	pipBin := filepath.Join(venvDir, "bin", "pip")
	if runtime.GOOS == "windows" {
		pipBin = filepath.Join(venvDir, "Scripts", "pip.exe")
	}

	// 2. Install dependencies with CPU torch index
	pipArgs := []string{
		"install",
		"--no-cache-dir",
		"--extra-index-url", "https://download.pytorch.org/whl/cpu",
		"torch",
		"safetensors",
		"tokenizers",
		"numpy",
	}
	pipCmd := exec.CommandContext(ctx, pipBin, pipArgs...)
	if out, err := pipCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("install python dependencies in %q: %s (%w)", venvDir, strings.TrimSpace(string(out)), err)
	}

	// 3. Final validation
	if err := validatePythonEnvironment(pyBin); err != nil {
		return "", fmt.Errorf("validate bootstrapped environment: %w", err)
	}

	return pyBin, nil
}

func validatePythonEnvironment(pythonPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, pythonPath, "-c", "import torch, safetensors, tokenizers, numpy")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("python environment validation failed (%s): %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
