//go:build !darwin && !linux

package terminal

import "os/exec"

func configureProcess(cmd *exec.Cmd) {}
