// Package timezone resolves the effective display/schedule location.
//
// Stored timestamps stay UTC instants (ADR-039); this package only decides
// which location wall-clock interpretations (schedule expressions, UI dates,
// the LLM prompt date) use. Priority: per-user zone (reserved for a future
// migration) -> ui.timezone config -> host local -> UTC.
package timezone

import (
	"context"
	"fmt"
	"strings"
	"time"

	_ "time/tzdata" // embed zoneinfo so LoadLocation works in minimal containers
)

// Source identifies where the effective location came from.
type Source string

const (
	SourceUser     Source = "user"
	SourceConfig   Source = "config"
	SourceHost     Source = "host"
	SourceUTC      Source = "utc"
	SourceFallback Source = "fallback"
)

// Resolution is the outcome of resolving an effective location. Err is set
// when an explicitly configured zone failed to load; Location then holds the
// safe fallback (host local or UTC) and Source says where it came from.
type Resolution struct {
	Location *time.Location
	IANAName string
	Source   Source
	Err      error
}

// Resolver returns the effective location for a user. The userID parameter is
// reserved for the future per-user layer (migration 027); current
// implementations ignore it.
type Resolver interface {
	LocationForUser(ctx context.Context, userID string) Resolution
}

type staticResolver struct {
	res Resolution
}

func (r staticResolver) LocationForUser(context.Context, string) Resolution { return r.res }

// Static returns a resolver pinned to res (nil Location becomes UTC).
func Static(res Resolution) Resolver {
	if res.Location == nil {
		res = Resolution{Location: time.UTC, IANAName: "UTC", Source: SourceUTC}
	}
	return staticResolver{res: res}
}

// ConfigProvider supplies the currently configured IANA zone name ("" = unset).
// It is re-read on every resolution so runtime settings updates apply live.
type ConfigProvider func() string

type configResolver struct {
	provider ConfigProvider
}

// NewConfigResolver creates a resolver backed by the timezone config: explicit
// zone when configured, otherwise the host local zone, otherwise UTC.
func NewConfigResolver(provider ConfigProvider) Resolver {
	return configResolver{provider: provider}
}

func (r configResolver) LocationForUser(context.Context, string) Resolution {
	name := ""
	if r.provider != nil {
		name = strings.TrimSpace(r.provider())
	}
	if name != "" {
		loc, err := LoadLocation(name)
		if err != nil {
			return Resolution{
				Location: fallbackLocation(),
				IANAName: fallbackName(),
				Source:   SourceFallback,
				Err:      fmt.Errorf("load configured timezone %q: %w", name, err),
			}
		}
		return Resolution{Location: loc, IANAName: loc.String(), Source: SourceConfig}
	}
	if loc := time.Local; loc != nil && loc.String() != "UTC" && loc.String() != "" {
		return Resolution{Location: loc, IANAName: loc.String(), Source: SourceHost}
	}
	return Resolution{Location: time.UTC, IANAName: "UTC", Source: SourceUTC}
}

func fallbackLocation() *time.Location {
	if loc := time.Local; loc != nil {
		return loc
	}
	return time.UTC
}

func fallbackName() string {
	if n := fallbackLocation().String(); n != "" {
		return n
	}
	return "UTC"
}

// LoadLocation loads an IANA zone by name, accepting "UTC"/"Local" aliases.
func LoadLocation(name string) (*time.Location, error) {
	name = strings.TrimSpace(name)
	switch name {
	case "", "UTC", "Etc/UTC":
		return time.UTC, nil
	case "Local":
		return time.Local, nil
	}
	return time.LoadLocation(name)
}

// ValidateName reports whether name is a loadable IANA zone ("" is valid: unset).
func ValidateName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	_, err := LoadLocation(name)
	return err
}

// UTCResolver is a resolver that always returns UTC.
func UTCResolver() Resolver {
	return Static(Resolution{Location: time.UTC, IANAName: "UTC", Source: SourceUTC})
}
