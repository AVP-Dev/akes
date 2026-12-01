//go:build !windows

package oscompat

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func resolveExistingDir(path string) string {
	checkPath := strings.TrimSpace(path)
	if checkPath == "" {
		return "."
	}
	for {
		if st, err := os.Stat(checkPath); err == nil && st.IsDir() {
			return checkPath
		}
		idx := strings.LastIndex(checkPath, string(os.PathSeparator))
		if idx <= 0 {
			return "."
		}
		checkPath = checkPath[:idx]
	}
}

// AvailableDiskBytes returns free bytes available to an unprivileged caller for path.
func AvailableDiskBytes(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(resolveExistingDir(path), &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// DiskUsage returns total and available bytes on the filesystem containing path.
func DiskUsage(path string) (totalBytes, availableBytes uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(resolveExistingDir(path), &st); err != nil {
		return 0, 0, err
	}
	blockSize := uint64(st.Bsize)
	return st.Blocks * blockSize, st.Bavail * blockSize, nil
}

// DefaultRootDiskPath returns the root filesystem path for diagnostics.
func DefaultRootDiskPath(_ string) string {
	return "/"
}
