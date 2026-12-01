//go:build windows

package security

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func capturePlatformProcessIdentity(pid int) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrProcessIdentityUnavailable, err)
	}
	defer windows.CloseHandle(h)

	var exitCode uint32
	if err := windows.GetExitCodeProcess(h, &exitCode); err == nil && exitCode != 259 {
		return "", fmt.Errorf("process %d not active", pid)
	}

	var ct, et, kt, ut windows.Filetime
	if err := windows.GetProcessTimes(h, &ct, &et, &kt, &ut); err != nil {
		return "", fmt.Errorf("%w: %v", ErrProcessIdentityUnavailable, err)
	}
	return fmt.Sprintf("windows-proc-v1:%d:%d:%d", pid, ct.HighDateTime, ct.LowDateTime), nil
}
