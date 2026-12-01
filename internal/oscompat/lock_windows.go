//go:build windows

package oscompat

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// FileLock holds an exclusive non-blocking lock on a lockfile.
type FileLock struct {
	file *os.File
}

// AcquireFileLock opens lockPath and acquires a non-blocking exclusive lock via LockFileEx.
func AcquireFileLock(lockPath string) (*FileLock, error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open instance lock %s: %w", lockPath, err)
	}
	var ol windows.Overlapped
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY)
	if err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &ol); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("another AKES instance appears to be running (lock %s held): %w", lockPath, err)
	}
	return &FileLock{file: f}, nil
}

// Release unlocks and closes the underlying lockfile.
func (l *FileLock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	var ol windows.Overlapped
	err1 := windows.UnlockFileEx(windows.Handle(l.file.Fd()), 0, 1, 0, &ol)
	err2 := l.file.Close()
	l.file = nil
	if err1 != nil {
		return err1
	}
	return err2
}

// Close implements io.Closer by releasing the file lock.
func (l *FileLock) Close() error {
	return l.Release()
}
