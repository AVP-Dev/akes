//go:build windows

package terminal

import (
	"os/exec"

	"github.com/AVP-Dev/akes/internal/oscompat"
)

func configureProcess(cmd *exec.Cmd) {
	oscompat.ConfigureProcessGroupCancel(cmd)
}
