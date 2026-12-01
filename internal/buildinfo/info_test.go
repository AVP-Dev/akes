package buildinfo

import (
	"runtime/debug"
	"testing"
)

func TestFromBuildInfoUsesVCSMetadataAndBuildTimestamp(t *testing.T) {
	oldCommit, oldDate := BuildCommit, BuildDate
	BuildCommit = ""
	BuildDate = "2026-12-01T18:00:00Z"
	t.Cleanup(func() { BuildCommit, BuildDate = oldCommit, oldDate })

	got := fromBuildInfo(&debug.BuildInfo{Settings: []debug.BuildSetting{
		{Key: "vcs.revision", Value: "abc123"},
		{Key: "vcs.time", Value: "2026-12-01T17:00:00Z"},
		{Key: "vcs.modified", Value: "false"},
	}})
	if got.Version != Version || got.BuildCommit != "abc123" || got.BuildDate != "2026-12-01T18:00:00Z" || got.BuildModified != "false" {
		t.Fatalf("unexpected build info: %+v", got)
	}
}

func TestFromBuildInfoReportsUnknownMetadataAndUsesInjectedCommit(t *testing.T) {
	oldCommit, oldDate := BuildCommit, BuildDate
	BuildCommit, BuildDate = "0123456789abcdef", ""
	t.Cleanup(func() { BuildCommit, BuildDate = oldCommit, oldDate })

	got := fromBuildInfo(nil)
	if got.BuildCommit != BuildCommit || got.BuildDate != "unknown" || got.BuildModified != "unknown" {
		t.Fatalf("unexpected missing build info: %+v", got)
	}
}
