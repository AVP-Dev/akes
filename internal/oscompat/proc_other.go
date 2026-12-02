//go:build !darwin && !linux && !windows

package oscompat

import (
	"context"
	"os/exec"
)

type ProcessTree struct {
	cmd *exec.Cmd
}

func ConfigureProcessGroup(_ *exec.Cmd) {}

func ConfigureProcessGroupCancel(_ *exec.Cmd) {}

func AttachProcessTree(cmd *exec.Cmd) *ProcessTree {
	return &ProcessTree{cmd: cmd}
}

func (t *ProcessTree) Kill() error {
	if t != nil && t.cmd != nil && t.cmd.Process != nil {
		return t.cmd.Process.Kill()
	}
	return nil
}

func (t *ProcessTree) Release() {}

func KillProcessGroup(_ int) error { return nil }

func IsProcessAlive(_ int) bool { return false }

func ProcessStartTime(_ context.Context, _ int) string { return "" }
