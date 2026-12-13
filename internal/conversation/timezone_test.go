package conversation

import (
	"context"
	"strings"
	"testing"
	"time"

	akestimezone "github.com/AVP-Dev/akes/internal/timezone"
)

func TestCurrentDateLineIncludesZoneAndFullUTC(t *testing.T) {
	svc := &Service{}
	svc.SetTimezoneResolver(akestimezone.NewConfigResolver(func() string { return "Europe/Moscow" }))
	line := svc.currentDateLine(context.Background())
	if !strings.Contains(line, "Europe/Moscow") {
		t.Fatalf("expected IANA zone in prompt date, got %q", line)
	}
	if !strings.Contains(line, "UTC: ") {
		t.Fatalf("expected UTC part, got %q", line)
	}
	// Full UTC date (not just HH:MM) prevents day-boundary mistakes.
	utcPart := line[strings.Index(line, "UTC: ")+len("UTC: "):]
	if len(utcPart) != len("2006-01-02 15:04") {
		t.Fatalf("expected full UTC date+time, got %q (line %q)", utcPart, line)
	}
	if _, err := time.Parse("2006-01-02 15:04", utcPart); err != nil {
		t.Fatalf("UTC part unparseable: %v", err)
	}
	// Local part is the same instant shifted by +03:00: its clock must equal
	// UTC clock + 3h (minute precision).
	localClock := line[:16]
	lt, err := time.Parse("2006-01-02 15:04", localClock)
	if err != nil {
		t.Fatalf("local part unparseable: %v (%q)", err, line)
	}
	ut, err := time.Parse("2006-01-02 15:04", utcPart)
	if err != nil {
		t.Fatal(err)
	}
	if diff := lt.Sub(ut); diff != 3*time.Hour {
		t.Fatalf("expected +03:00 Moscow offset, got diff %v (line %q)", diff, line)
	}
}

func TestCurrentDateLineWithoutResolver(t *testing.T) {
	svc := &Service{}
	line := svc.currentDateLine(context.Background())
	if !strings.Contains(line, "UTC: ") {
		t.Fatalf("expected UTC part without resolver, got %q", line)
	}
}
