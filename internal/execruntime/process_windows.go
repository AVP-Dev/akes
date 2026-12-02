//go:build windows

package execruntime

import (
	"os/exec"

	"github.com/AVP-Dev/akes/internal/oscompat"
)

func configureProcessGroup(cmd *exec.Cmd) {
	oscompat.ConfigureProcessGroupCancel(cmd)
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil && cmd.Process.Pid > 0 {
		_ = oscompat.KillProcessGroup(cmd.Process.Pid)
	}
}
