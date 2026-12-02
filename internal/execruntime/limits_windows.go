//go:build windows

package execruntime

import (
	"context"
	"os/exec"

	"github.com/AVP-Dev/akes/internal/oscompat"
)

func systemdUserSessionEnv(baseEnv []string, _ string) []string {
	return baseEnv
}

func probeSystemdCgroup(_ context.Context) bool {
	return false
}

func wrapWithLinuxCgroup(_ string, binary string, args []string, _, _ int) (string, []string) {
	return binary, args
}

func measureProcessTree(rootPID int) (int, int64) {
	return oscompat.MeasureWindowsProcessTree(rootPID)
}

func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return
	}
	_ = oscompat.KillProcessGroup(cmd.Process.Pid)
}
