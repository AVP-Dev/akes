//go:build linux

package security

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

func capturePlatformProcessIdentity(pid int) (string, error) {
	statRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	repPID, pgid, startTicks, err := parseLinuxProcStat(string(statRaw))
	if err != nil || repPID != pid {
		return "", fmt.Errorf("invalid /proc/%d/stat record: %w", pid, err)
	}
	bootRaw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrProcessIdentityUnavailable, err)
	}
	bootID, err := normalizeLinuxBootID(string(bootRaw))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("linux-proc-v1:%s:%d:%d:%d", bootID, repPID, pgid, startTicks), nil
}

func parseLinuxProcStat(value string) (pid int, pgid int, startTicks uint64, err error) {
	openParen := strings.IndexByte(value, '(')
	closeParen := strings.LastIndexByte(value, ')')
	if openParen < 0 || closeParen <= openParen {
		return 0, 0, 0, fmt.Errorf("malformed proc stat record")
	}
	pid, err = strconv.Atoi(strings.TrimSpace(value[:openParen]))
	if err != nil || pid <= 0 {
		return 0, 0, 0, fmt.Errorf("invalid pid in proc stat")
	}
	fields := strings.Fields(value[closeParen+1:])
	// After "(comm)": field[0]=state, field[1]=ppid, field[2]=pgrp, ..., field[19]=starttime
	if len(fields) <= 19 {
		return 0, 0, 0, fmt.Errorf("incomplete proc stat fields")
	}
	pgid, err = strconv.Atoi(fields[2])
	if err != nil || pgid <= 0 {
		return 0, 0, 0, fmt.Errorf("invalid pgid in proc stat")
	}
	startTicks, err = strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("invalid starttime in proc stat")
	}
	return pid, pgid, startTicks, nil
}

func normalizeLinuxBootID(value string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(value))
	if len(v) != 36 {
		return "", fmt.Errorf("malformed linux boot_id length")
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return "", fmt.Errorf("malformed linux boot_id separator")
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", fmt.Errorf("malformed linux boot_id hex")
		}
	}
	return v, nil
}
