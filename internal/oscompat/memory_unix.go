//go:build !windows

package oscompat

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

// MemoryStatus holds host physical memory counters in bytes.
type MemoryStatus struct {
	TotalBytes     uint64
	FreeBytes      uint64
	AvailableBytes uint64
}

// SystemMemory reads host memory statistics on Linux (/proc/meminfo).
func SystemMemory() (*MemoryStatus, error) {
	if runtime.GOOS != "linux" {
		return nil, errors.New("RAM source unavailable on this platform")
	}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseLinuxMemInfo(f)
}

// ParseLinuxMemInfo parses MemTotal, MemFree, and MemAvailable from /proc/meminfo format.
func ParseLinuxMemInfo(r io.Reader) (*MemoryStatus, error) {
	values := make(map[string]uint64, 3)
	s := bufio.NewScanner(r)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) < 3 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		if key != "MemTotal" && key != "MemFree" && key != "MemAvailable" {
			continue
		}
		value, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return nil, err
		}
		if fields[2] == "kB" {
			value *= 1024
		}
		values[key] = value
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if _, ok := values["MemTotal"]; !ok {
		return nil, errors.New("MemTotal missing")
	}
	if _, ok := values["MemFree"]; !ok {
		return nil, errors.New("MemFree missing")
	}
	if _, ok := values["MemAvailable"]; !ok {
		return nil, errors.New("MemAvailable missing")
	}
	return &MemoryStatus{
		TotalBytes:     values["MemTotal"],
		FreeBytes:      values["MemFree"],
		AvailableBytes: values["MemAvailable"],
	}, nil
}

// AvailableRAMMB returns estimated available physical RAM in MiB.
func AvailableRAMMB() (int, error) {
	switch runtime.GOOS {
	case "linux":
		st, err := SystemMemory()
		if err != nil {
			return 0, err
		}
		return int(st.AvailableBytes / (1024 * 1024)), nil
	case "darwin":
		out, err := exec.Command("vm_stat").Output()
		if err == nil {
			if availMB, parseErr := ParseDarwinVMStat(string(out)); parseErr == nil && availMB > 0 {
				return availMB, nil
			}
		}
		out, err = exec.Command("sysctl", "-n", "hw.memsize").Output()
		if err == nil {
			totalBytes, pErr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
			if pErr == nil {
				return int(totalBytes / (1024 * 1024) / 4), nil
			}
		}
		return 0, err
	default:
		return 0, nil
	}
}

// ParseDarwinVMStat computes available MiB from macOS vm_stat output.
func ParseDarwinVMStat(out string) (int, error) {
	pageSize := 4096
	lines := strings.Split(out, "\n")
	if len(lines) > 0 && strings.Contains(lines[0], "page size of") {
		if start := strings.Index(lines[0], "page size of "); start != -1 {
			rem := lines[0][start+len("page size of "):]
			if end := strings.Index(rem, " bytes"); end != -1 {
				if ps, err := strconv.Atoi(rem[:end]); err == nil && ps > 0 {
					pageSize = ps
				}
			}
		}
	}
	var freePages, inactivePages, purgeablePages, speculativePages int64
	for _, line := range lines {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		valStr := strings.TrimSuffix(strings.TrimSpace(parts[1]), ".")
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
	return int((availPages * int64(pageSize)) / (1024 * 1024)), nil
}
