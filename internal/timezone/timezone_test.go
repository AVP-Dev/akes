package timezone

import (
	"context"
	"testing"
	"time"
)

func TestConfigResolverExplicitZone(t *testing.T) {
	r := NewConfigResolver(func() string { return "Europe/Moscow" })
	res := r.LocationForUser(context.Background(), "u1")
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if res.Source != SourceConfig || res.IANAName != "Europe/Moscow" {
		t.Fatalf("got source=%q name=%q", res.Source, res.IANAName)
	}
	// 12:00 UTC is 15:00 in Moscow (UTC+3, no DST).
	got := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC).In(res.Location)
	if got.Hour() != 15 {
		t.Fatalf("expected 15:00 local, got %v", got)
	}
}

func TestConfigResolverInvalidZoneReportsError(t *testing.T) {
	r := NewConfigResolver(func() string { return "Mars/Olympus" })
	res := r.LocationForUser(context.Background(), "")
	if res.Err == nil {
		t.Fatal("expected error for unloadable configured zone")
	}
	if res.Source != SourceFallback {
		t.Fatalf("expected fallback source, got %q", res.Source)
	}
	if res.Location == nil {
		t.Fatal("fallback must still provide a location")
	}
}

func TestConfigResolverUnsetUsesHostOrUTC(t *testing.T) {
	r := NewConfigResolver(func() string { return "" })
	res := r.LocationForUser(context.Background(), "")
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if res.Location == nil {
		t.Fatal("location must not be nil")
	}
	if res.Source != SourceHost && res.Source != SourceUTC {
		t.Fatalf("unexpected source %q", res.Source)
	}
}

func TestLoadLocationAliasesAndValidation(t *testing.T) {
	for _, name := range []string{"", "UTC", "Etc/UTC", "Local", "America/New_York", "Asia/Almaty"} {
		if err := ValidateName(name); err != nil {
			t.Fatalf("ValidateName(%q): %v", name, err)
		}
	}
	if err := ValidateName("Not/AZone"); err == nil {
		t.Fatal("expected validation error for unknown zone")
	}
	loc, err := LoadLocation("UTC")
	if err != nil || loc != time.UTC {
		t.Fatalf("UTC alias: loc=%v err=%v", loc, err)
	}
}

func TestStaticResolverDefaultsUTC(t *testing.T) {
	res := Static(Resolution{}).LocationForUser(context.Background(), "u")
	if res.Location != time.UTC || res.IANAName != "UTC" || res.Source != SourceUTC {
		t.Fatalf("got %+v", res)
	}
}

func TestConfigResolverReadsLiveValue(t *testing.T) {
	name := "Europe/Moscow"
	r := NewConfigResolver(func() string { return name })
	if got := r.LocationForUser(context.Background(), "").IANAName; got != "Europe/Moscow" {
		t.Fatalf("first resolution: %q", got)
	}
	name = "Asia/Almaty"
	if got := r.LocationForUser(context.Background(), "").IANAName; got != "Asia/Almaty" {
		t.Fatalf("second resolution must re-read provider, got %q", got)
	}
}
