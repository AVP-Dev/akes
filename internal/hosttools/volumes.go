package hosttools

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/hostmounts"
	"github.com/AVP-Dev/akes/internal/tools"
)

// RegisterVolumes exposes bounded read-only external-volume discovery for the AKES server host.
func RegisterVolumes(reg *tools.Registry) error {
	return reg.Register(tools.Tool{
		Name:        "host.volumes",
		Description: "List mounted external/removable volume roots on the AKES server host. This is read-only and reports server-side mounts, not drives attached to a remote browser/client. Use only to resolve a user-requested external-storage target; ask which volume if multiple candidates match.",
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
			return map[string]any{"volumes": volumes, "supported": runtime.GOOS == "darwin" || runtime.GOOS == "linux", "scope": "AKES server host only"}, nil
		},
	})
}
