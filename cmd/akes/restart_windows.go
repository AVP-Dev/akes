//go:build windows

package main

import "os/exec"

func execUpdatedBinary(execPath string, argv []string, env []string) error {
	var args []string
	if len(argv) > 1 {
		args = argv[1:]
	}
	cmd := exec.Command(execPath, args...)
	cmd.Env = env
	return cmd.Start()
}
