package web

import (
	"context"
	"testing"
	"time"

	akestimezone "github.com/AVP-Dev/akes/internal/timezone"
)

func TestFormatDateInUsesEffectiveZone(t *testing.T) {
	msk, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		t.Fatal(err)
	}
	// 18:30 UTC -> 21:30 MSK (+03:00), rendered without the raw Z suffix.
	got := formatDateIn("2026-12-13T18:30:00Z", msk)
	if got != "2026-12-13 21:30 MSK" {
		t.Fatalf("got %q", got)
	}
	// RFC3339Nano and legacy space-separated values parse too.
	if got := formatDateIn("2026-12-13T18:30:00.123Z", msk); got != "2026-12-13 21:30 MSK" {
		t.Fatalf("nano: got %q", got)
	}
	if got := formatDateIn("2026-12-13 18:30:00", msk); got != "2026-12-13 21:30 MSK" {
		t.Fatalf("legacy: got %q", got)
	}
	// Unparseable and empty values pass through unchanged.
	if got := formatDateIn("not-a-date", msk); got != "not-a-date" {
		t.Fatalf("passthrough: got %q", got)
	}
	if got := formatDateIn("", msk); got != "" {
		t.Fatalf("empty: got %q", got)
	}
}

func TestServerTimezoneResolutionFromConfig(t *testing.T) {
	srv, _ := newTestServer(t, true)
	srv.cfg.UI.Timezone = "Asia/Almaty"
	srv.cfg.UI.TimezoneSet = true
	srv.SetTimezoneResolver(akestimezone.NewConfigResolver(func() string { return srv.cfg.UI.Timezone }))
	res := srv.tzResolution(context.Background())
	if res.IANAName != "Asia/Almaty" || res.Source != akestimezone.SourceConfig {
		t.Fatalf("got %+v", res)
	}
	// 18:30 UTC -> 23:30 in Almaty (UTC+5).
	if got := formatDateIn("2026-12-13T18:30:00Z", srv.tzLocation(context.Background())); got != "2026-12-13 23:30 +05" && got != "2026-12-13 23:30 ALMT" {
		t.Fatalf("got %q", got)
	}
}
