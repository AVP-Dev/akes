package hostmounts

import (
	"context"
	"encoding/xml"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// ExternalVolumes returns mounted removable/external volume roots using OS mount metadata.
// Unsupported or unavailable detection returns an empty list; callers must fail closed.
func ExternalVolumes() ([]string, error) {
	switch runtime.GOOS {
	case "darwin":
		return darwinExternalVolumes()
	case "linux":
		return linuxExternalVolumes()
	default:
		return nil, nil
	}
}

func darwinExternalVolumes() ([]string, error) {
	entries, err := os.ReadDir("/Volumes")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var roots []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		root := filepath.Join("/Volumes", entry.Name())
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		cmd := exec.CommandContext(ctx, "/usr/sbin/diskutil", "info", "-plist", root)
		data, cmdErr := cmd.Output()
		cancel()
		if cmdErr != nil || !plistVolumeIsExternal(data) {
			continue
		}
		if resolved, resolveErr := filepath.EvalSymlinks(root); resolveErr == nil {
			roots = append(roots, resolved)
		}
	}
	return uniqueSorted(roots), nil
}

func plistVolumeIsExternal(data []byte) bool {
	decoder := xml.NewDecoder(strings.NewReader(string(data)))
	for {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "key" {
			continue
		}
		var key string
		if err := decoder.DecodeElement(&key, &start); err != nil {
			return false
		}
		if key == "Internal" {
			return readPlistInternalFlag(decoder)
		}
		if err := skipPlistValue(decoder); err != nil {
			return false
		}
	}
}

func readPlistInternalFlag(decoder *xml.Decoder) bool {
	for {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		if start, ok := token.(xml.StartElement); ok {
			if start.Name.Local == "false" {
				return true
			}
			if start.Name.Local == "true" {
				return false
			}
			return false
		}
	}
}

func skipPlistValue(decoder *xml.Decoder) error {
	depth := 0
	started := false
	for {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		switch token.(type) {
		case xml.StartElement:
			started = true
			depth++
		case xml.EndElement:
			depth--
			if started && depth == 0 {
				return nil
			}
		}
	}
}

func linuxExternalVolumes() ([]string, error) {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return linuxExternalVolumesFrom(string(data), "/sys"), nil
}

type linuxMount struct {
	mountpoint string
	source     string
}

func linuxExternalVolumesFrom(data, sysRoot string) []string {
	var roots []string
	for _, mount := range parseLinuxMountInfo(data) {
		if !linuxDeviceIsExternal(mount.source, sysRoot) {
			continue
		}
		resolved, resolveErr := filepath.EvalSymlinks(mount.mountpoint)
		if resolveErr != nil {
			continue
		}
		info, statErr := os.Stat(resolved)
		if statErr == nil && info.IsDir() {
			roots = append(roots, resolved)
		}
	}
	return uniqueSorted(roots)
}

func parseLinuxMountInfo(data string) []linuxMount {
	mountBases := []string{"/media", "/run/media", "/mnt"}
	var mounts []linuxMount
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		separator := -1
		for i, field := range fields {
			if field == "-" {
				separator = i
				break
			}
		}
		if separator < 0 || separator+2 >= len(fields) || len(fields) < 6 {
			continue
		}
		mountpoint := unescapeMountField(fields[4])
		source := unescapeMountField(fields[separator+2])
		if !strings.HasPrefix(source, "/dev/") {
			continue
		}
		candidate := false
		for _, base := range mountBases {
			if pathWithin(base, mountpoint) && mountpoint != base {
				candidate = true
				break
			}
		}
		if !candidate {
			continue
		}
		mounts = append(mounts, linuxMount{mountpoint: mountpoint, source: source})
	}
	return mounts
}

func linuxDeviceIsExternal(source, sysRoot string) bool {
	if !strings.HasPrefix(source, "/dev/") {
		return false
	}
	devicePath := filepath.Join(sysRoot, "class", "block", filepath.Base(source))
	resolved, err := filepath.EvalSymlinks(devicePath)
	if err != nil {
		return false
	}
	for current := resolved; current != sysRoot && current != filepath.Dir(current); current = filepath.Dir(current) {
		if data, err := os.ReadFile(filepath.Join(current, "removable")); err == nil && strings.TrimSpace(string(data)) == "1" {
			return true
		}
		for _, component := range strings.Split(filepath.ToSlash(current), "/") {
			if strings.HasPrefix(component, "usb") {
				return true
			}
		}
	}
	return false
}

func unescapeMountField(value string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(value)
}

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func uniqueSorted(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}
