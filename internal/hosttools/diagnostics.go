package hosttools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/buildinfo"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
	"golang.org/x/sys/unix"
)

const (
	diagnosticsLookback = 15 * time.Minute
	maxLogTailBytes     = 1 << 20
)

type LoadAverage struct {
	OneMinute      float64 `json:"one_minute"`
	FiveMinutes    float64 `json:"five_minutes"`
	FifteenMinutes float64 `json:"fifteen_minutes"`
}

type MemoryStatus struct {
	TotalBytes     uint64 `json:"total_bytes"`
	FreeBytes      uint64 `json:"free_bytes"`
	AvailableBytes uint64 `json:"available_bytes"`
}

type DiskStatus struct {
	Scope          string `json:"scope"`
	TotalBytes     uint64 `json:"total_bytes"`
	AvailableBytes uint64 `json:"available_bytes"`
}

type ServiceStatus struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	ActiveState string `json:"active_state,omitempty"`
	SubState    string `json:"sub_state,omitempty"`
	MainPID     int    `json:"main_pid,omitempty"`
	ActiveSince string `json:"active_since,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

type ProcessStatus struct {
	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
}

type HealthStatus struct {
	Status        string `json:"status"`
	HTTPStatus    int    `json:"http_status,omitempty"`
	Version       string `json:"version,omitempty"`
	BuildCommit   string `json:"build_commit,omitempty"`
	BuildDate     string `json:"build_date,omitempty"`
	BuildModified string `json:"build_modified,omitempty"`
	Detail        string `json:"detail,omitempty"`
}

type LogStatus struct {
	Status        string `json:"status"`
	Lookback      string `json:"lookback"`
	ErrorCount    int    `json:"error_count"`
	LatestErrorAt string `json:"latest_error_at,omitempty"`
	TailTruncated bool   `json:"tail_truncated"`
}

type DiagnosticReport struct {
	GeneratedAt string         `json:"generated_at"`
	Hostname    string         `json:"hostname"`
	OS          string         `json:"os"`
	Arch        string         `json:"arch"`
	CPUCount    int            `json:"cpu_count"`
	LoadAverage *LoadAverage   `json:"load_average,omitempty"`
	Memory      *MemoryStatus  `json:"memory,omitempty"`
	Disks       []DiskStatus   `json:"disks"`
	Service     ServiceStatus  `json:"service"`
	Process     ProcessStatus  `json:"process"`
	Build       buildinfo.Info `json:"build"`
	Healthcheck HealthStatus   `json:"healthcheck"`
	SQLite      string         `json:"sqlite_integrity"`
	Logs        LogStatus      `json:"recent_logs"`
	Unavailable []string       `json:"unavailable,omitempty"`
}

// RegisterDiagnostics exposes one bounded, read-only snapshot for server-health questions.
func RegisterDiagnostics(reg *tools.Registry, store *storage.Store, dataDir, logPath, listenAddr string) error {
	if reg == nil {
		return errors.New("tool registry is required")
	}
	return reg.Register(tools.Tool{
		Name:        "host.diagnostics",
		Description: "Collect a factual, read-only diagnostic snapshot of the AKES host and running service: hostname, OS/logical CPU count/load average/RAM, root and data filesystem capacity, the AKES systemd user service and process, embedded build identity, local /healthz, SQLite integrity, and recent application error counts. Interpret fields narrowly: load average is not CPU utilization; only the AKES service is queried; root and data paths may share a filesystem and do not report mount points; recent logs cover 15 minutes and at most the final 1 MiB, with tail_truncated/status indicating incomplete samples; /healthz and SQLite checks do not cover every subsystem. Use for current AKES server diagnostics. The report never returns log messages or secrets.",
		AccessLevel: domain.AccessRead,
		Timeout:     8 * time.Second,
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return collectDiagnostics(ctx, store, dataDir, logPath, listenAddr), nil
		},
	})
}

func collectDiagnostics(ctx context.Context, store *storage.Store, dataDir, logPath, listenAddr string) DiagnosticReport {
	now := time.Now().UTC()
	hostname, _ := os.Hostname()
	report := DiagnosticReport{
		GeneratedAt: now.Format(time.RFC3339),
		Hostname:    hostname,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		CPUCount:    runtime.NumCPU(),
		Disks:       make([]DiskStatus, 0, 2),
		Service:     readUserServiceStatus(ctx),
		Process:     ProcessStatus{PID: os.Getpid(), StartedAt: processStartTime(ctx)},
		Build:       buildinfo.Current(),
		Logs:        summarizeErrorLog(logPath, now),
	}
	if report.Process.StartedAt == "" {
		report.Process.StartedAt = "unknown"
		report.Unavailable = append(report.Unavailable, "process start time")
	}
	if report.LoadAverage, _ = readLoadAverage(); report.LoadAverage == nil {
		report.Unavailable = append(report.Unavailable, "load average")
	}
	if report.Memory, _ = readMemoryStatus(); report.Memory == nil {
		report.Unavailable = append(report.Unavailable, "RAM metrics")
	}
	for _, target := range []struct{ scope, path string }{{"root", "/"}, {"data", dataDir}} {
		if target.path == "" {
			continue
		}
		if disk, err := statDisk(target.scope, target.path); err == nil {
			report.Disks = append(report.Disks, disk)
		} else {
			report.Unavailable = append(report.Unavailable, target.scope+" filesystem metrics")
		}
	}
	if report.SQLite = "unavailable"; store != nil {
		if err := store.IntegrityCheck(ctx); err == nil {
			report.SQLite = "ok"
		} else {
			report.SQLite = "failed"
		}
	} else {
		report.Unavailable = append(report.Unavailable, "SQLite integrity")
	}
	report.Healthcheck = probeHealthEndpoint(ctx, healthEndpointURL(listenAddr))
	if report.Healthcheck.Status == "unavailable" {
		report.Unavailable = append(report.Unavailable, "HTTP /healthz")
	}
	return report
}

func readLoadAverage() (*LoadAverage, error) {
	if runtime.GOOS != "linux" {
		return nil, errors.New("load average source unavailable on this platform")
	}
	f, err := os.Open("/proc/loadavg")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseLoadAverage(f)
}

func parseLoadAverage(r io.Reader) (*LoadAverage, error) {
	var one, five, fifteen float64
	if _, err := fmt.Fscan(r, &one, &five, &fifteen); err != nil {
		return nil, err
	}
	return &LoadAverage{OneMinute: one, FiveMinutes: five, FifteenMinutes: fifteen}, nil
}

func readMemoryStatus() (*MemoryStatus, error) {
	if runtime.GOOS != "linux" {
		return nil, errors.New("RAM source unavailable on this platform")
	}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseMemoryInfo(f)
}

func parseMemoryInfo(r io.Reader) (*MemoryStatus, error) {
	values := make(map[string]uint64, 3)
	s := bufio.NewScanner(r)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) < 3 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		if key != "MemTotal" && key != "MemFree" && key != "MemAvailable" {
			continue
		}
		value, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return nil, err
		}
		if fields[2] == "kB" {
			value *= 1024
		}
		values[key] = value
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if _, ok := values["MemTotal"]; !ok {
		return nil, errors.New("MemTotal missing")
	}
	if _, ok := values["MemFree"]; !ok {
		return nil, errors.New("MemFree missing")
	}
	if _, ok := values["MemAvailable"]; !ok {
		return nil, errors.New("MemAvailable missing")
	}
	return &MemoryStatus{TotalBytes: values["MemTotal"], FreeBytes: values["MemFree"], AvailableBytes: values["MemAvailable"]}, nil
}

func statDisk(scope, path string) (DiskStatus, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return DiskStatus{}, err
	}
	blockSize := uint64(stat.Bsize)
	return DiskStatus{Scope: scope, TotalBytes: stat.Blocks * blockSize, AvailableBytes: stat.Bavail * blockSize}, nil
}

func readUserServiceStatus(ctx context.Context) ServiceStatus {
	status := ServiceStatus{Name: "akes.service", Status: "unavailable"}
	if runtime.GOOS != "linux" {
		status.Detail = "systemd user services are only queried on Linux"
		return status
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl", "--user", "show", "akes.service", "--property=LoadState", "--property=ActiveState", "--property=SubState", "--property=MainPID", "--property=ActiveEnterTimestamp", "--no-pager")
	out, err := cmd.Output()
	if err != nil {
		status.Detail = "systemd user manager did not return unit state"
		return status
	}
	values := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			values[key] = value
		}
	}
	status.ActiveState = values["ActiveState"]
	status.SubState = values["SubState"]
	status.ActiveSince = values["ActiveEnterTimestamp"]
	status.MainPID, _ = strconv.Atoi(values["MainPID"])
	if values["LoadState"] == "not-found" || values["LoadState"] == "" {
		status.Status = "not_found"
	} else if status.ActiveState == "active" {
		status.Status = "active"
	} else {
		status.Status = "inactive"
	}
	return status
}

func processStartTime(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func healthEndpointURL(listenAddr string) string {
	host, port, err := net.SplitHostPort(strings.TrimSpace(listenAddr))
	if err != nil || port == "" || port == "0" {
		return ""
	}
	if host == "" {
		host = "127.0.0.1"
	} else if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() {
			if ip.To4() == nil {
				host = "::1"
			} else {
				host = "127.0.0.1"
			}
		} else if !ip.IsLoopback() {
			return ""
		}
	} else if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	} else {
		return ""
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz"
}

func probeHealthEndpoint(ctx context.Context, endpoint string) HealthStatus {
	if endpoint == "" {
		return HealthStatus{Status: "unavailable", Detail: "configured listener is not safely probeable on loopback"}
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 1500 * time.Millisecond, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return HealthStatus{Status: "unavailable", Detail: "could not construct local health request"}
	}
	resp, err := client.Do(req)
	if err != nil {
		return HealthStatus{Status: "unavailable", Detail: "local /healthz request failed"}
	}
	defer resp.Body.Close()
	result := HealthStatus{Status: "unhealthy", HTTPStatus: resp.StatusCode}
	if resp.StatusCode != http.StatusOK {
		return result
	}
	var payload struct {
		Status        string `json:"status"`
		Version       string `json:"version"`
		BuildCommit   string `json:"build_commit"`
		BuildDate     string `json:"build_date"`
		BuildModified string `json:"build_modified"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&payload); err != nil {
		result.Detail = "health response was not valid JSON"
		return result
	}
	result.Status = payload.Status
	result.Version = payload.Version
	result.BuildCommit = payload.BuildCommit
	result.BuildDate = payload.BuildDate
	result.BuildModified = payload.BuildModified
	return result
}

func summarizeErrorLog(path string, now time.Time) LogStatus {
	status := LogStatus{Status: "unavailable", Lookback: diagnosticsLookback.String()}
	if strings.TrimSpace(path) == "" {
		return status
	}
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return status
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return status
	}
	start := int64(0)
	if info.Size() > maxLogTailBytes {
		start = info.Size() - maxLogTailBytes
		status.TailTruncated = true
	}
	if _, err := f.Seek(start, 0); err != nil {
		return status
	}
	status.Status = "ok"
	cutoff := now.Add(-diagnosticsLookback)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 256*1024)
	for scanner.Scan() {
		var entry struct {
			Time  string `json:"time"`
			Level string `json:"level"`
		}
		if json.Unmarshal(scanner.Bytes(), &entry) != nil || !strings.EqualFold(entry.Level, "ERROR") {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, entry.Time)
		if err != nil || at.Before(cutoff) || at.After(now.Add(time.Minute)) {
			continue
		}
		status.ErrorCount++
		if status.LatestErrorAt == "" || at.After(parseTime(status.LatestErrorAt)) {
			status.LatestErrorAt = at.UTC().Format(time.RFC3339)
		}
	}
	if scanner.Err() != nil {
		status.Status = "partial"
	}
	return status
}

func parseTime(value string) time.Time {
	t, _ := time.Parse(time.RFC3339, value)
	return t
}
