package hosttools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/hostmounts"
	"github.com/AVP-Dev/akes/internal/tools"
)

type volumeInfo struct {
	Path     string `json:"path"`
	Writable bool   `json:"writable"`
	Reason   string `json:"reason,omitempty"`
}

func probeWritable(dir string) (bool, string) {
	f, err := os.CreateTemp(dir, ".akes-write-probe-*")
	if err != nil {
		return false, err.Error()
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true, ""
}

// RegisterVolumes exposes bounded read-only external-volume discovery for the AKES server host.
func RegisterVolumes(reg *tools.Registry) error {
	return reg.Register(tools.Tool{
		Name:        "host.volumes",
		Description: "List mounted external/removable volume roots on the AKES server host. Read-only; reports server-side mounts (not remote browser drives). Each entry includes writable status for the AKES process so the agent can choose a safe target or explain permission limits. Use only to resolve a user-requested external-storage target; ask which volume if multiple candidates match.",
		AccessLevel: domain.AccessRead,
		Timeout:     5 * time.Second,
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			if domain.UserIDFromContext(ctx) == "" {
				return nil, errors.New("authenticated user required")
			}
			volumes, err := hostmounts.ExternalVolumes()
			if err != nil {
				return nil, err
			}
			infos := make([]volumeInfo, 0, len(volumes))
			paths := make([]string, 0, len(volumes))
			for _, v := range volumes {
				paths = append(paths, v)
				writable, reason := probeWritable(filepath.Clean(v))
				infos = append(infos, volumeInfo{Path: v, Writable: writable, Reason: reason})
			}
			return map[string]any{"volumes": paths, "volume_details": infos, "supported": runtime.GOOS == "darwin" || runtime.GOOS == "linux", "scope": "AKES server host only"}, nil
		},
	})
}
