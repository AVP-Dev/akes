//go:build windows

package oscompat

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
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
		parent := filepath.Dir(checkPath)
		if parent == "" || parent == checkPath {
			return "."
		}
		checkPath = parent
	}
}

// AvailableDiskBytes returns free bytes available to the caller for path.
func AvailableDiskBytes(path string) (int64, error) {
	_, avail, err := DiskUsage(path)
	if err != nil {
		return 0, err
	}
	return int64(avail), nil
}

// DiskUsage returns total and available bytes on the volume containing path.
func DiskUsage(path string) (totalBytes, availableBytes uint64, err error) {
	dir := resolveExistingDir(path)
	ptr, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, err
	}
	var freeAvail, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeAvail, &total, &totalFree); err != nil {
		return 0, 0, err
	}
	return total, freeAvail, nil
}

// DefaultRootDiskPath returns the volume root path (e.g. C:\) for diagnostics.
func DefaultRootDiskPath(dataDir string) string {
	if abs, err := filepath.Abs(dataDir); err == nil {
		if vol := filepath.VolumeName(abs); vol != "" {
			return vol + `\`
		}
	}
	if sysDrive := strings.TrimSpace(os.Getenv("SystemDrive")); sysDrive != "" {
		return sysDrive + `\`
	}
	return `C:\`
}
