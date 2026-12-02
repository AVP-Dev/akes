package oscompat

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ResolveDesktopDirs returns OS-standard user configuration and data directories for Desktop mode.
func ResolveDesktopDirs(appName string) (configDir, dataDir string, err error) {
	if strings.TrimSpace(appName) == "" {
		appName = "AKES"
	}
	baseCfg, err := os.UserConfigDir()
	if err != nil {
		return "", "", err
	}
	switch runtime.GOOS {
	case "windows":
		localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
		if localAppData == "" {
			if home, hErr := os.UserHomeDir(); hErr == nil && home != "" {
				localAppData = filepath.Join(home, "AppData", "Local")
			} else {
				localAppData = baseCfg
			}
		}
		return filepath.Join(baseCfg, appName), filepath.Join(localAppData, appName), nil
	case "darwin":
		dir := filepath.Join(baseCfg, appName)
		return dir, filepath.Join(dir, "data"), nil
	default:
		lower := strings.ToLower(appName)
		xdgData := strings.TrimSpace(os.Getenv("XDG_DATA_HOME"))
		if xdgData == "" {
			if home, hErr := os.UserHomeDir(); hErr == nil && home != "" {
				xdgData = filepath.Join(home, ".local", "share")
			} else {
				xdgData = baseCfg
			}
		}
		return filepath.Join(baseCfg, lower), filepath.Join(xdgData, lower), nil
	}
}

// IsExecutableFile checks whether path refers to an existing regular executable file on the host OS.
func IsExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}

// ExecutableCandidates returns candidate filenames for a bare CLI binary name on the current OS.
func ExecutableCandidates(base string) []string {
	if runtime.GOOS != "windows" {
		return []string{base}
	}
	lower := strings.ToLower(base)
	for _, ext := range []string{".exe", ".cmd", ".bat", ".com"} {
		if strings.HasSuffix(lower, ext) {
			return []string{base}
		}
	}
	return []string{base + ".exe", base + ".cmd", base + ".bat", base}
}
