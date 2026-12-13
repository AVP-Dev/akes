//go:build darwin || linux

package execruntime

import (
	"bytes"
	"context"
	"fmt"
	"github.com/AVP-Dev/akes/internal/oscompat"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type procSample struct {
	pid      int
	ppid     int
	pgrp     int
	rssBytes int64
	zombie   bool
}

func systemdUserSessionEnv(baseEnv []string, launchBin string) []string {
	if runtime.GOOS != "linux" || launchBin != "systemd-run" {
		return baseEnv
	}
	out := append([]string(nil), baseEnv...)
	for _, k := range []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
		if v := os.Getenv(k); v != "" {
			prefix := k + "="
			replaced := false
			for i, existing := range out {
				if strings.HasPrefix(existing, prefix) {
					out[i] = prefix + v
					replaced = true
					break
				}
			}
			if !replaced {
				out = append(out, prefix+v)
			}
		}
	}
	return out
}

func probeSystemdCgroup(ctx context.Context) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return false
	}
	sessionEnv := systemdUserSessionEnv(nil, "systemd-run")
	if len(sessionEnv) == 0 {
		return false
	}
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pCtx, "systemd-run", "--user", "--scope", "--quiet", "--collect", "--", "true")
	cmd.Env = sessionEnv
	return cmd.Run() == nil
}

func wrapWithLinuxCgroup(cgroupBackend, binary string, args []string, maxMemoryMB, maxProcesses int) (string, []string) {
	if runtime.GOOS != "linux" || cgroupBackend != "systemd-user-scope" || binary == "docker" {
		return binary, args
	}
	wrapped := []string{"--user", "--scope", "--quiet", "--collect", "--same-dir"}
	if maxMemoryMB > 0 {
		wrapped = append(wrapped,
			fmt.Sprintf("--property=MemoryMax=%dM", maxMemoryMB),
			"--property=MemorySwapMax=0",
		)
	}
	if maxProcesses > 0 {
		// Linux cgroups v2 TasksMax counts OS threads as well as processes; keep headroom for compiler/runtime threads
		// while blocking fork bombs. Host-side measureProcessTree enforces exact MaxProcesses on processes.
		tasksMax := maxProcesses * 4
		if tasksMax < 64 {
			tasksMax = 64
		}
		wrapped = append(wrapped, fmt.Sprintf("--property=TasksMax=%d", tasksMax))
	}
	wrapped = append(wrapped, "--property=CPUQuota=100%", "--", "env", "-u", "DBUS_SESSION_BUS_ADDRESS", "-u", "XDG_RUNTIME_DIR", binary)
	wrapped = append(wrapped, args...)
	return "systemd-run", wrapped
}

func collectProcessSamples() []procSample {
	if runtime.GOOS == "linux" {
		return collectLinuxProcSamples()
	}
	return collectPSProcSamples()
}

func collectLinuxProcSamples() []procSample {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	pageSize := int64(os.Getpagesize())
	var out []procSample
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		statBytes, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		rp := bytes.LastIndexByte(statBytes, ')')
		if rp < 0 || rp+2 >= len(statBytes) {
			continue
		}
		fields := strings.Fields(string(statBytes[rp+2:]))
		if len(fields) < 3 {
			continue
		}
		zombie := fields[0] == "Z"
		ppid, err1 := strconv.Atoi(fields[1])
		pgrp, err2 := strconv.Atoi(fields[2])
		if err1 != nil || err2 != nil {
			continue
		}
		var rssBytes int64
		if statmBytes, mErr := os.ReadFile(filepath.Join("/proc", entry.Name(), "statm")); mErr == nil {
			mFields := strings.Fields(string(statmBytes))
			if len(mFields) >= 2 {
				if pages, pErr := strconv.ParseInt(mFields[1], 10, 64); pErr == nil && pages > 0 {
					rssBytes = pages * pageSize
				}
			}
		}
		out = append(out, procSample{
			pid:      pid,
			ppid:     ppid,
			pgrp:     pgrp,
			rssBytes: rssBytes,
			zombie:   zombie,
		})
	}
	return out
}

func collectPSProcSamples() []procSample {
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	outBytes, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,pgid=,state=,rss=").Output()
	if err != nil {
		return nil
	}
	lines := strings.Split(string(outBytes), "\n")
	out := make([]procSample, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		pgid, err3 := strconv.Atoi(fields[2])
		rssKB, err4 := strconv.ParseInt(fields[4], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || pid <= 0 {
			continue
		}
		out = append(out, procSample{
			pid:      pid,
			ppid:     ppid,
			pgrp:     pgid,
			rssBytes: rssKB * 1024,
			zombie:   strings.HasPrefix(fields[3], "Z"),
		})
	}
	return out
}

func findProcessTree(rootPID int, samples []procSample) []procSample {
	if rootPID <= 0 || len(samples) == 0 {
		return nil
	}
	byPID := make(map[int]procSample, len(samples))
	children := make(map[int][]int, len(samples))
	var queue []int
	seen := make(map[int]bool)

	for _, s := range samples {
		byPID[s.pid] = s
		children[s.ppid] = append(children[s.ppid], s.pid)
		if s.pid == rootPID || s.pgrp == rootPID {
			if !seen[s.pid] {
				seen[s.pid] = true
				queue = append(queue, s.pid)
			}
		}
	}
	var tree []procSample
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if s, ok := byPID[cur]; ok {
			tree = append(tree, s)
		}
		for _, ch := range children[cur] {
			if !seen[ch] {
				seen[ch] = true
				queue = append(queue, ch)
			}
		}
	}
	return tree
}

func measureProcessTree(rootPID int) (procCount int, totalRSSBytes int64) {
	tree := findProcessTree(rootPID, collectProcessSamples())
	for _, s := range tree {
		if s.zombie {
			continue
		}
		procCount++
		if s.rssBytes > 0 {
			totalRSSBytes += s.rssBytes
		}
	}
	return procCount, totalRSSBytes
}

func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return
	}
	rootPID := cmd.Process.Pid
	_ = oscompat.KillProcessGroup(rootPID)
	tree := findProcessTree(rootPID, collectProcessSamples())
	// Kill descendants leaf-up/best-effort so sessions started by bwrap/setsid also terminate.
	for i := len(tree) - 1; i >= 0; i-- {
		_ = syscall.Kill(tree[i].pid, syscall.SIGKILL)
	}
	_ = syscall.Kill(rootPID, syscall.SIGKILL)
}
