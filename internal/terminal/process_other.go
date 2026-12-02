//go:build !darwin && !linux && !windows

package terminal

import "os/exec"

func configureProcess(cmd *exec.Cmd) {}
