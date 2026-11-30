package decision

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
		// On macOS use sysctl hw.memsize as an estimate of total physical memory
		cmd := exec.Command("sysctl", "-n", "hw.memsize")
		out, err := cmd.Output()
		if err == nil {
			bytes, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
			if err == nil {
				// macOS dynamic paging; treat 50% of total as available baseline
				return int(bytes / (1024 * 1024) / 2), nil
			}
		}
		return 0, err
	default:
		return 0, nil // Unsupported OS; do not block
	}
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
