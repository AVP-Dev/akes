// Package buildinfo exposes the identity stamped into an AKES binary.
package buildinfo

import "runtime/debug"

const Version = "0.4.15"

// These values are populated by the project build commands. Commit falls back
// to Go's embedded VCS metadata when a caller builds without linker flags.
var (
	BuildCommit string
	BuildDate   string
)

type Info struct {
	Version       string `json:"version"`
	BuildCommit   string `json:"build_commit"`
	BuildDate     string `json:"build_date"`
	BuildModified string `json:"build_modified"`
}

// Current returns the linker-stamped identity and Go's embedded VCS state.
func Current() Info {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return fromBuildInfo(nil)
	}
	return fromBuildInfo(bi)
}

func fromBuildInfo(bi *debug.BuildInfo) Info {
	info := Info{
		Version:       Version,
		BuildCommit:   "unknown",
		BuildDate:     "unknown",
		BuildModified: "unknown",
	}
	if BuildCommit != "" {
		info.BuildCommit = BuildCommit
	}
	if BuildDate != "" {
		info.BuildDate = BuildDate
	}
	if bi == nil {
		return info
	}
	for _, setting := range bi.Settings {
		switch setting.Key {
		case "vcs.revision":
			if BuildCommit == "" && setting.Value != "" {
				info.BuildCommit = setting.Value
			}
		case "vcs.modified":
			if setting.Value != "" {
				info.BuildModified = setting.Value
			}
		}
	}
	return info
}
