//go:build darwin || linux

package oscompat

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ProcessTree tracks a spawned subprocess and its descendant group for reliable termination.
type ProcessTree struct {
	pid int
}

// ConfigureProcessGroup places cmd in its own OS process group.
func ConfigureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// ConfigureProcessGroupCancel places cmd (created with CommandContext) in its own process group
// and configures cmd.Cancel to SIGKILL the whole process group.
func ConfigureProcessGroupCancel(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	ConfigureProcessGroup(cmd)
	cmd.Cancel = func() error {
		if cmd.Process == nil || cmd.Process.Pid <= 0 {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return nil
		}
		return err
	}
}

// AttachProcessTree creates a handle to manage cmd's process group after Start.
func AttachProcessTree(cmd *exec.Cmd) *ProcessTree {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return &ProcessTree{}
	}
	return &ProcessTree{pid: cmd.Process.Pid}
}

// Kill terminates the process group immediately.
func (t *ProcessTree) Kill() error {
	if t == nil || t.pid <= 0 {
		return nil
	}
	return KillProcessGroup(t.pid)
}

// Release releases any OS handle associated with ProcessTree.
func (t *ProcessTree) Release() {}

// KillProcessGroup sends SIGKILL to the process group led by pid.
func KillProcessGroup(pid int) error {
	if pid <= 0 {
		return nil
	}
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if err == syscall.ESRCH {
		return nil
	}
	return err
}

// IsProcessAlive reports whether pid currently exists.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

// ProcessStartTime returns the formatted start time of pid.
func ProcessStartTime(ctx context.Context, pid int) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
