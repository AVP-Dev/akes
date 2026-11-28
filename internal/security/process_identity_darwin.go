//go:build darwin

package security

import (
	"bytes"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

func capturePlatformProcessIdentity(pid int) (string, error) {
	bootCmd := exec.Command("sysctl", "-n", "kern.bootsessionuuid")
	var bootOut bytes.Buffer
	bootCmd.Stdout = &bootOut
	if err := bootCmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %v", ErrProcessIdentityUnavailable, err)
	}
	bootID := strings.ToLower(strings.TrimSpace(bootOut.String()))
	if bootID == "" {
		return "", ErrProcessIdentityUnavailable
	}

	psCmd := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "pid=,pgid=,lstart=")
	var psOut bytes.Buffer
	psCmd.Stdout = &psOut
	if err := psCmd.Run(); err != nil {
		return "", err
	}
	line := strings.TrimSpace(psOut.String())
	fields := strings.Fields(line)
	if len(fields) < 4 {
		return "", fmt.Errorf("process %d not active", pid)
	}
	repPID, err := strconv.Atoi(fields[0])
	if err != nil || repPID != pid {
		return "", fmt.Errorf("mismatched ps pid")
	}
	pgid, err := strconv.Atoi(fields[1])
	if err != nil || pgid <= 0 {
		return "", fmt.Errorf("invalid ps pgid")
	}
	lstart := strings.Join(fields[2:], "_")
	return fmt.Sprintf("darwin-proc-v1:%s:%d:%d:%s", bootID, repPID, pgid, lstart), nil
}
