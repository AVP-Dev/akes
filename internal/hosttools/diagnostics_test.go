package hosttools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

func TestParseLoadAverageAndMemoryInfo(t *testing.T) {
	load, err := parseLoadAverage(strings.NewReader("0.42 0.30 0.20 1/100 1234\n"))
	if err != nil || load.OneMinute != 0.42 || load.FiveMinutes != 0.30 || load.FifteenMinutes != 0.20 {
		t.Fatalf("load=%+v err=%v", load, err)
	}
	memory, err := parseMemoryInfo(strings.NewReader("MemTotal:       1000 kB\nMemFree:        200 kB\nMemAvailable:   600 kB\n"))
	if err != nil || memory.TotalBytes != 1024000 || memory.FreeBytes != 204800 || memory.AvailableBytes != 614400 {
		t.Fatalf("memory=%+v err=%v", memory, err)
	}
}

func TestHealthEndpointURLOnlyTargetsLocalListener(t *testing.T) {
	if got := healthEndpointURL("0.0.0.0:8090"); got != "http://127.0.0.1:8090/healthz" {
		t.Fatalf("wildcard listener URL = %q", got)
	}
	if got := healthEndpointURL("127.0.0.1:8091"); got != "http://127.0.0.1:8091/healthz" {
		t.Fatalf("loopback listener URL = %q", got)
	}
	if got := healthEndpointURL("localhost:8092"); got != "http://127.0.0.1:8092/healthz" {
		t.Fatalf("localhost must resolve to numeric loopback: %q", got)
	}
	if got := healthEndpointURL("192.0.2.1:8090"); got != "" {
		t.Fatalf("non-local listener must not be probed: %q", got)
	}
}

func TestProbeHealthEndpointReadsBuildIdentity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","version":"0.3.2","build_commit":"abc123","build_date":"2026-12-01T18:00:00Z","build_modified":"false"}`))
	}))
	defer server.Close()
	url := strings.Replace(server.URL, "127.0.0.1", "127.0.0.1", 1) + "/healthz"
	got := probeHealthEndpoint(t.Context(), url)
	if got.Status != "ok" || got.BuildCommit != "abc123" || got.BuildDate != "2026-12-01T18:00:00Z" {
		t.Fatalf("unexpected health result: %+v", got)
	}
}

func TestErrorLogSummaryCountsOnlyRecentErrorsWithoutReturningMessages(t *testing.T) {
	now := time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "akes.log")
	contents := "{\"time\":\"2026-12-01T17:59:00Z\",\"level\":\"ERROR\",\"msg\":\"sensitive prompt data\"}\n" +
		"{\"time\":\"2026-12-01T17:00:00Z\",\"level\":\"ERROR\",\"msg\":\"old error\"}\n" +
		"{\"time\":\"2026-12-01T17:58:00Z\",\"level\":\"INFO\",\"msg\":\"healthy\"}\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	got := summarizeErrorLog(path, now)
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if got.ErrorCount != 1 || got.LatestErrorAt != "2026-12-01T17:59:00Z" || strings.Contains(string(raw), "sensitive prompt data") {
		t.Fatalf("unexpected log summary: %+v", got)
	}
}

func TestDiagnosticsToolIsReadOnlyAndDoesNotReturnLogMessages(t *testing.T) {
	tmp := t.TempDir()
	store, err := storage.Open(filepath.Join(tmp, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logPath := filepath.Join(tmp, "akes.log")
	if err := os.WriteFile(logPath, []byte("{\"time\":\""+time.Now().UTC().Format(time.RFC3339)+"\",\"level\":\"ERROR\",\"msg\":\"private diagnostic prompt payload\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry(64<<10, nil, nil, store)
	if err := RegisterDiagnostics(reg, store, tmp, logPath, ""); err != nil {
		t.Fatal(err)
	}
	defs := reg.DefinitionsForAccess(domain.AccessRead)
	if len(defs) != 1 || defs[0].Function.Name != "host.diagnostics" {
		t.Fatalf("diagnostics tool is not exposed as read-only: %+v", defs)
	}
	for _, phrase := range []string{"load average is not CPU utilization", "only the AKES service is queried", "root and data paths may share a filesystem", "at most the final 1 MiB", "/healthz and SQLite checks do not cover every subsystem"} {
		if !strings.Contains(defs[0].Function.Description, phrase) {
			t.Errorf("diagnostics tool description is missing interpretation limit %q", phrase)
		}
	}
	res := reg.Execute(domain.WithUser(t.Context(), &domain.User{ID: "u1", Role: domain.RoleAdmin}), "host.diagnostics", `{}`)
	if !res.OK {
		t.Fatalf("diagnostics failed: %+v", res)
	}
	var report DiagnosticReport
	if err := json.Unmarshal([]byte(res.Output), &report); err != nil {
		t.Fatalf("decode diagnostics report: %v", err)
	}
	if report.SQLite != "ok" || report.Logs.ErrorCount != 1 {
		t.Fatalf("diagnostics report missing expected evidence: %s", res.Output)
	}
	if strings.Contains(res.Output, "private diagnostic prompt payload") {
		t.Fatalf("diagnostic report exposed a log message: %s", res.Output)
	}
}
