//go:build !windows

package main

import "syscall"

func execUpdatedBinary(execPath string, argv []string, env []string) error {
	return syscall.Exec(execPath, argv, env)
}
