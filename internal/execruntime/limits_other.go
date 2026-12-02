//go:build !darwin && !linux && !windows

package execruntime

import (
	"context"
	"os/exec"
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

func measureProcessTree(_ int) (int, int64) {
	return 0, 0
}

func killProcessTree(cmd *exec.Cmd) {
	killProcessGroup(cmd)
}
