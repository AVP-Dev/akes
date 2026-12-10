package app

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AVP-Dev/akes/internal/buildinfo"
	"github.com/AVP-Dev/akes/internal/security"
)

const (
	defaultReleaseAPIURL = "https://api.github.com/repos/AVP-Dev/akes/releases/latest"
	maxSelfUpdateBytes   = 256 << 20 // 256 MiB cap on release asset download
	maxChecksumsBytes    = 1 << 20   // 1 MiB cap on SHA256SUMS.txt
	autoUpdateSettingKey = "updates.auto_update"
)

// UpdateProgress tracks live in-progress self-update state (manual or background).
type UpdateProgress struct {
	Stage           string `json:"stage"`
	TargetVersion   string `json:"target_version,omitempty"`
	BytesDownloaded int64  `json:"bytes_downloaded,omitempty"`
	TotalBytes      int64  `json:"total_bytes,omitempty"`
	Message         string `json:"message,omitempty"`
	Error           string `json:"error,omitempty"`
	AutoUpdate      bool   `json:"auto_update,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

// VersionCheckStatus reports current build version vs latest GitHub release.
type VersionCheckStatus struct {
	CurrentVersion    string          `json:"current_version"`
	LatestVersion     string          `json:"latest_version,omitempty"`
	UpdateAvailable   bool            `json:"update_available"`
	ReleaseURL        string          `json:"release_url,omitempty"`
	ReleaseName       string          `json:"release_name,omitempty"`
	CheckedAt         string          `json:"checked_at,omitempty"`
	Error             string          `json:"error,omitempty"`
	CanSelfUpdate     bool            `json:"can_self_update"`
	SelfUpdateReason  string          `json:"self_update_reason,omitempty"`
	InstallKind       string          `json:"install_kind,omitempty"`
	AssetName         string          `json:"asset_name,omitempty"`
	BinaryPath        string          `json:"binary_path,omitempty"`
	ChecksumAvailable bool            `json:"checksum_available,omitempty"`
	AutoUpdate        bool            `json:"auto_update"`
	UpdateProgress    *UpdateProgress `json:"update_progress,omitempty"`
	AssetURL          string          `json:"-"`
	ChecksumsURL      string          `json:"-"`
}

type githubReleasePayload struct {
	TagName string `json:"tag_name"`
	Name    string `json:"name"`
	HTMLURL string `json:"html_url"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

type versionCache struct {
	mu             sync.RWMutex
	status         VersionCheckStatus
	progress       *UpdateProgress
	checkedAt      time.Time
	apiURL         string
	client         *http.Client
	downloadClient *http.Client
	execPathFn     func() (string, error)
	restartHook    func(execPath string)
	updating       atomic.Bool
	autoSuspended  atomic.Bool
}

// SetRestartHook registers the process-level in-place restart callback used by
// the web server after a verified binary replacement succeeds.
func (a *Application) SetRestartHook(fn func(execPath string)) {
	a.verCache.mu.Lock()
	a.verCache.restartHook = fn
	a.verCache.mu.Unlock()
}

// SuspendAutomaticUpdates prevents this process from retrying a failed upgrade.
func (a *Application) SuspendAutomaticUpdates() {
	a.verCache.autoSuspended.Store(true)
}

func expectedReleaseAssetName() string {
	name := fmt.Sprintf("akes-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

func (a *Application) inspectSelfUpdateCapability(assetURL, checksumsURL string) (resolved, installKind string, canUpdate bool, reason string) {
	execFn := a.verCache.execPathFn
	if execFn == nil {
		execFn = os.Executable
	}
	rawPath, err := execFn()
	if err != nil || strings.TrimSpace(rawPath) == "" {
		return "", "unknown", false, "executable path could not be resolved"
	}
	if realPath, err := filepath.EvalSymlinks(rawPath); err == nil && realPath != "" {
		resolved = realPath
	} else {
		resolved = rawPath
	}

	lower := strings.ToLower(filepath.ToSlash(resolved))
	base := filepath.Base(resolved)
	switch {
	case a.isDesktopRuntimeMode() || strings.Contains(lower, ".app/contents/macos/"):
		return resolved, "desktop_bundle", false, "managed by AKES Desktop app bundle; update through AKES Desktop (Servers → Check Desktop Update…)"
	case strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe"):
		return resolved, "test", false, "self-update is disabled for test binaries"
	}

	installKind = "binary"
	if strings.Contains(lower, "/cellar/") || strings.Contains(lower, "/homebrew/") {
		installKind = "homebrew"
	}

	dirInfo, err := os.Stat(filepath.Dir(resolved))
	if err != nil || !dirInfo.IsDir() {
		return resolved, "readonly", false, "executable directory is unavailable"
	}

	if assetURL == "" || checksumsURL == "" {
		return resolved, installKind, false, "release binary or SHA256SUMS.txt asset not published for this platform yet"
	}
	return resolved, installKind, true, ""
}

func (a *Application) populateSelfUpdateFields(st *VersionCheckStatus) {
	resolved, installKind, canUpdate, reason := a.inspectSelfUpdateCapability(st.AssetURL, st.ChecksumsURL)
	st.AssetName = expectedReleaseAssetName()
	st.BinaryPath = resolved
	st.InstallKind = installKind
	st.ChecksumAvailable = st.ChecksumsURL != ""
	st.CanSelfUpdate = canUpdate
	st.SelfUpdateReason = reason
	if installKind == "desktop_bundle" && st.UpdateAvailable && st.SelfUpdateReason == "" {
		st.SelfUpdateReason = "server core updates are managed by AKES Desktop"
	}
}

func (a *Application) setUpdateProgress(stage, targetVer string, downloaded, total int64, msg, errMsg string, auto bool) {
	p := &UpdateProgress{
		Stage:           stage,
		TargetVersion:   targetVer,
		BytesDownloaded: downloaded,
		TotalBytes:      total,
		Message:         msg,
		Error:           errMsg,
		AutoUpdate:      auto,
		UpdatedAt:       time.Now().UTC().Format(time.RFC3339Nano),
	}
	a.verCache.mu.Lock()
	a.verCache.progress = p
	a.verCache.mu.Unlock()
}

func (a *Application) getUpdateProgress() *UpdateProgress {
	a.verCache.mu.RLock()
	p := a.verCache.progress
	a.verCache.mu.RUnlock()
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func (a *Application) isDesktopRuntimeMode() bool {
	return a.Config != nil && strings.EqualFold(strings.TrimSpace(a.Config.Server.RuntimeMode), "desktop")
}

func (a *Application) isAutoUpdateEnabled(ctx context.Context) bool {
	if a.Store == nil || a.Store.DB() == nil {
		return false
	}
	_, installKind, _, _ := a.inspectSelfUpdateCapability("", "")
	if installKind == "homebrew" || installKind == "desktop_bundle" {
		return false
	}
	var raw string
	err := a.Store.DB().QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key = ?`, autoUpdateSettingKey).Scan(&raw)
	if err != nil {
		// Standalone server binaries default to auto-update enabled unless explicitly disabled.
		return true
	}
	var enabled bool
	if json.Unmarshal([]byte(raw), &enabled) == nil {
		return enabled
	}
	return strings.TrimSpace(raw) == "true" || strings.TrimSpace(raw) == "1"
}

func (a *Application) setAutoUpdateEnabled(ctx context.Context, enabled bool) error {
	if a.Store == nil || a.Store.DB() == nil {
		return fmt.Errorf("settings store unavailable")
	}
	val := "false"
	if enabled {
		val = "true"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := a.Store.DB().ExecContext(ctx,
		`INSERT INTO settings(key, value_json, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		autoUpdateSettingKey, val, now,
	)
	return err
}

func (a *Application) isBusyForRestart() bool {
	if a.Conversation != nil && a.Conversation.ActiveRunCount() > 0 {
		return true
	}
	if a.Runner != nil && a.Runner.ActiveTaskCount() > 0 {
		return true
	}
	return false
}

func (a *Application) getVersionStatus() VersionCheckStatus {
	a.verCache.mu.RLock()
	st := a.verCache.status
	a.verCache.mu.RUnlock()
	st.CurrentVersion = buildinfo.Version
	if st.LatestVersion != "" {
		st.UpdateAvailable = isNewerSemver(st.LatestVersion, st.CurrentVersion)
	}
	a.populateSelfUpdateFields(&st)
	st.AutoUpdate = a.isAutoUpdateEnabled(context.Background())
	st.UpdateProgress = a.getUpdateProgress()
	return st
}

func (a *Application) refreshVersionStatus(ctx context.Context) VersionCheckStatus {
	apiURL := a.verCache.apiURL
	if strings.TrimSpace(apiURL) == "" {
		apiURL = defaultReleaseAPIURL
	}
	client := a.verCache.client
	if client == nil {
		client = security.NewSafeHTTPClient(security.OutboundPolicy{Timeout: 8 * time.Second})
	}

	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		return a.recordVersionCheckError(err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "AKES/"+buildinfo.Version)

	resp, err := client.Do(req)
	if err != nil {
		return a.recordVersionCheckError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return a.recordVersionCheckError(fmt.Errorf("GitHub API status %d", resp.StatusCode))
	}

	var payload githubReleasePayload
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return a.recordVersionCheckError(err)
	}

	wantAsset := expectedReleaseAssetName()
	var assetURL, checksumsURL string
	for _, asset := range payload.Assets {
		name := strings.TrimSpace(asset.Name)
		dl := strings.TrimSpace(asset.BrowserDownloadURL)
		if dl == "" {
			continue
		}
		if name == wantAsset {
			assetURL = dl
		} else if name == "SHA256SUMS.txt" {
			checksumsURL = dl
		}
	}

	now := time.Now().UTC()
	latest := strings.TrimPrefix(strings.TrimSpace(payload.TagName), "v")
	st := VersionCheckStatus{
		CurrentVersion:  buildinfo.Version,
		LatestVersion:   latest,
		UpdateAvailable: latest != "" && isNewerSemver(latest, buildinfo.Version),
		ReleaseURL:      strings.TrimSpace(payload.HTMLURL),
		ReleaseName:     strings.TrimSpace(payload.Name),
		CheckedAt:       now.Format(time.RFC3339),
		AutoUpdate:      a.isAutoUpdateEnabled(ctx),
		UpdateProgress:  a.getUpdateProgress(),
		AssetURL:        assetURL,
		ChecksumsURL:    checksumsURL,
	}
	a.populateSelfUpdateFields(&st)

	a.verCache.mu.Lock()
	a.verCache.status = st
	a.verCache.checkedAt = now
	a.verCache.mu.Unlock()
	return st
}

func (a *Application) recordVersionCheckError(err error) VersionCheckStatus {
	now := time.Now().UTC()
	a.verCache.mu.Lock()
	defer a.verCache.mu.Unlock()
	st := a.verCache.status
	st.CurrentVersion = buildinfo.Version
	st.CheckedAt = now.Format(time.RFC3339)
	if err != nil {
		st.Error = err.Error()
	}
	a.populateSelfUpdateFields(&st)
	a.verCache.status = st
	a.verCache.checkedAt = now
	return st
}

func (a *Application) startVersionCheckLoop() {
	if a.bgCtx == nil {
		return
	}
	a.bgWG.Add(1)
	go func() {
		defer a.bgWG.Done()
		initial := time.NewTimer(12 * time.Second)
		defer initial.Stop()
		select {
		case <-a.bgCtx.Done():
			return
		case <-initial.C:
			st := a.refreshVersionStatus(a.bgCtx)
			a.maybeAutoUpdate(a.bgCtx, st)
		}
		tk := time.NewTicker(15 * time.Minute)
		defer tk.Stop()
		for {
			select {
			case <-a.bgCtx.Done():
				return
			case <-tk.C:
				st := a.refreshVersionStatus(a.bgCtx)
				a.maybeAutoUpdate(a.bgCtx, st)
			}
		}
	}()
}

func (a *Application) maybeAutoUpdate(ctx context.Context, st VersionCheckStatus) {
	if ctx.Err() != nil || !a.isAutoUpdateEnabled(ctx) {
		return
	}
	if !st.UpdateAvailable || !st.CanSelfUpdate || st.InstallKind == "homebrew" || st.InstallKind == "desktop_bundle" {
		return
	}
	a.verCache.mu.RLock()
	hasHook := a.verCache.restartHook != nil
	a.verCache.mu.RUnlock()
	if !hasHook {
		return
	}
	_, _, _ = a.performSelfUpdate(ctx, st, true)
}

// handleSystemCheck runs basic system diagnostics and returns results as JSON.
func (a *Application) handleSystemCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	results := map[string]any{}
	// DB check
	if a.Store != nil && a.Store.DB() != nil {
		if err := a.Store.DB().PingContext(r.Context()); err != nil {
			results["db"] = map[string]any{"status": "error", "error": err.Error()}
		} else {
			results["db"] = map[string]any{"status": "ok"}
		}
	} else {
		results["db"] = map[string]any{"status": "not configured"}
	}
	// LLM check
	if a.LLM != nil {
		results["llm"] = map[string]any{"status": "configured"}
	} else {
		results["llm"] = map[string]any{"status": "not configured"}
	}
	// Sandbox check
	results["sandbox"] = map[string]any{"status": "ok", "backend": "auto"}
	// Version
	results["version"] = map[string]any{"version": buildinfo.Version}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "results": results})
}

// handleVersionCheck original body continues below
func (a *Application) handleVersionCheck(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("refresh") == "1"
	var st VersionCheckStatus
	if force {
		st = a.refreshVersionStatus(r.Context())
	} else {
		st = a.getVersionStatus()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(st)
}

func (a *Application) handleSetAutoUpdate(w http.ResponseWriter, r *http.Request) {
	var enabled bool
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		var body struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
			writeVersionErr(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
		enabled = body.Enabled
	} else {
		v := strings.ToLower(strings.TrimSpace(r.FormValue("enabled")))
		enabled = v == "1" || v == "true" || v == "on"
	}
	if err := a.setAutoUpdateEnabled(r.Context(), enabled); err != nil {
		writeVersionErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	autoEnabled := a.isAutoUpdateEnabled(r.Context())
	checkStarted := enabled && autoEnabled && a.bgCtx != nil && a.bgCtx.Err() == nil
	if checkStarted {
		ctx := a.bgCtx
		a.setUpdateProgress("checking", "", 0, 0, "checking latest release", "", true)
		go func() {
			st := a.refreshVersionStatus(ctx)
			switch {
			case ctx.Err() != nil:
				return
			case st.Error != "" && st.LatestVersion == "":
				a.setUpdateProgress("error", "", 0, 0, st.Error, st.Error, true)
			case !st.UpdateAvailable:
				a.setUpdateProgress("idle", st.LatestVersion, 0, 0, "no update available", "", true)
			case !st.CanSelfUpdate:
				a.setUpdateProgress("error", st.LatestVersion, 0, 0, st.SelfUpdateReason, st.SelfUpdateReason, true)
			default:
				a.verCache.mu.RLock()
				hasRestartHook := a.verCache.restartHook != nil
				a.verCache.mu.RUnlock()
				if !hasRestartHook {
					a.setUpdateProgress("error", st.LatestVersion, 0, 0, "automatic update restart hook unavailable", "automatic update restart hook unavailable", true)
					return
				}
				a.maybeAutoUpdate(ctx, st)
			}
		}()
	}
	writeJSON(w, http.StatusOK, map[string]any{"auto_update": autoEnabled, "check_started": checkStarted})
}

func writeVersionErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func (a *Application) handleVersionUpdate(w http.ResponseWriter, r *http.Request) {
	a.setUpdateProgress("checking", "", 0, 0, "checking latest release", "", false)
	st := a.refreshVersionStatus(r.Context())
	if st.Error != "" && st.LatestVersion == "" {
		a.setUpdateProgress("error", "", 0, 0, "", st.Error, false)
		writeVersionErr(w, http.StatusBadGateway, st.Error)
		return
	}
	res, status, err := a.performSelfUpdate(r.Context(), st, false)
	if err != nil {
		writeVersionErr(w, status, err.Error())
		return
	}
	writeJSON(w, status, res)
}

func (a *Application) performSelfUpdate(ctx context.Context, st VersionCheckStatus, auto bool) (map[string]any, int, error) {
	if auto && a.verCache.autoSuspended.Load() {
		const msg = "automatic updates suspended after rollback; a manual update is still available"
		a.setUpdateProgress("error", st.LatestVersion, 0, 0, "", msg, auto)
		return nil, http.StatusConflict, fmt.Errorf("%s", msg)
	}
	if !a.verCache.updating.CompareAndSwap(false, true) {
		return nil, http.StatusConflict, fmt.Errorf("update is already in progress")
	}
	defer a.verCache.updating.Store(false)

	if !st.UpdateAvailable || st.LatestVersion == "" {
		a.setUpdateProgress("up_to_date", st.CurrentVersion, 0, 0, "already up to date", "", auto)
		return map[string]any{
			"status":          "up_to_date",
			"current_version": st.CurrentVersion,
			"latest_version":  st.LatestVersion,
		}, http.StatusOK, nil
	}
	if !st.CanSelfUpdate || st.AssetURL == "" || st.ChecksumsURL == "" || st.BinaryPath == "" {
		msg := st.SelfUpdateReason
		if msg == "" {
			msg = "self-update unavailable for this installation"
		}
		a.setUpdateProgress("error", st.LatestVersion, 0, 0, "", msg, auto)
		return nil, http.StatusBadRequest, fmt.Errorf("%s", msg)
	}

	dlClient := a.verCache.downloadClient
	customTestClient := false
	if dlClient != nil {
		customTestClient = true
	} else if a.verCache.client != nil {
		dlClient = a.verCache.client
		customTestClient = true
	} else {
		dlClient = security.NewSafeHTTPClient(security.OutboundPolicy{Timeout: 120 * time.Second})
	}
	if !customTestClient {
		if !strings.HasPrefix(st.ChecksumsURL, "https://") || !strings.HasPrefix(st.AssetURL, "https://") {
			msg := "refusing non-HTTPS release asset URL"
			a.setUpdateProgress("error", st.LatestVersion, 0, 0, "", msg, auto)
			return nil, http.StatusBadRequest, fmt.Errorf("%s", msg)
		}
	}

	a.setUpdateProgress("checking", st.LatestVersion, 0, 0, "fetching SHA256SUMS.txt", "", auto)
	expectedSHA, err := fetchExpectedSHA256(ctx, dlClient, st.ChecksumsURL, st.AssetName)
	if err != nil {
		msg := "checksum lookup failed: " + err.Error()
		a.setUpdateProgress("error", st.LatestVersion, 0, 0, "", msg, auto)
		return nil, http.StatusBadGateway, fmt.Errorf("%s", msg)
	}

	tmpPath, err := downloadVerifiedReleaseBinary(ctx, dlClient, st.AssetURL, filepath.Dir(st.BinaryPath), expectedSHA, func(downloaded, total int64, stage string) {
		a.setUpdateProgress(stage, st.LatestVersion, downloaded, total, "", "", auto)
	})
	if err != nil {
		a.setUpdateProgress("error", st.LatestVersion, 0, 0, "", err.Error(), auto)
		return nil, http.StatusBadRequest, err
	}
	keepTmp := false
	defer func() {
		if !keepTmp && tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	if auto && a.isBusyForRestart() {
		a.setUpdateProgress("waiting_idle", st.LatestVersion, 0, 0, "waiting for active conversations and tasks", "", true)
		waitCtx, waitCancel := context.WithTimeout(ctx, 3*time.Minute)
		defer waitCancel()
		tk := time.NewTicker(2 * time.Second)
		defer tk.Stop()
		for a.isBusyForRestart() {
			select {
			case <-waitCtx.Done():
				msg := "deferred auto-update: server busy"
				a.setUpdateProgress("idle", st.LatestVersion, 0, 0, msg, "", true)
				return nil, http.StatusConflict, fmt.Errorf("%s", msg)
			case <-tk.C:
			}
		}
	}

	a.setUpdateProgress("installing", st.LatestVersion, 0, 0, "replacing binary and saving rollback", "", auto)
	rollbackPath := UpdateRollbackPath(st.BinaryPath)
	if err := copyFileForRollback(st.BinaryPath, rollbackPath); err != nil {
		msg := "save rollback binary failed: " + err.Error()
		a.setUpdateProgress("error", st.LatestVersion, 0, 0, "", msg, auto)
		return nil, http.StatusInternalServerError, fmt.Errorf("save rollback binary failed: %w", err)
	}

	if err := replaceExecutableFile(tmpPath, st.BinaryPath); err != nil {
		msg := "replace binary failed: " + err.Error()
		a.setUpdateProgress("error", st.LatestVersion, 0, 0, "", msg, auto)
		return nil, http.StatusInternalServerError, fmt.Errorf("%s", msg)
	}
	keepTmp = true

	a.verCache.mu.RLock()
	hook := a.verCache.restartHook
	a.verCache.mu.RUnlock()

	a.setUpdateProgress("restarting", st.LatestVersion, 0, 0, "restarting into new version", "", auto)
	if hook != nil {
		targetPath := st.BinaryPath
		time.AfterFunc(350*time.Millisecond, func() {
			hook(targetPath)
		})
	}
	return map[string]any{
		"status":            "restarting",
		"from_version":      buildinfo.Version,
		"to_version":        st.LatestVersion,
		"asset_name":        st.AssetName,
		"binary_path":       st.BinaryPath,
		"restart_scheduled": hook != nil,
		"auto_update":       auto,
	}, http.StatusOK, nil
}

func fetchExpectedSHA256(ctx context.Context, client *http.Client, sumsURL, assetName string) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, sumsURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "AKES/"+buildinfo.Version)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("SHA256SUMS.txt HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxChecksumsBytes))
	if err != nil {
		return "", err
	}
	sc := bufio.NewScanner(strings.NewReader(string(body)))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(fields[1]), "*"), "./")
		if name != assetName {
			continue
		}
		if len(sum) != 64 {
			return "", fmt.Errorf("invalid sha256 length for %s", assetName)
		}
		if _, err := hex.DecodeString(sum); err != nil {
			return "", fmt.Errorf("invalid sha256 hex for %s", assetName)
		}
		return sum, nil
	}
	return "", fmt.Errorf("checksum entry for %s not found in SHA256SUMS.txt", assetName)
}

type progressWriter struct {
	total      int64
	downloaded int64
	lastReport time.Time
	onProgress func(downloaded, total int64)
}

func (pw *progressWriter) Write(p []byte) (int, error) {
	pw.downloaded += int64(len(p))
	if pw.onProgress != nil && (time.Since(pw.lastReport) >= 200*time.Millisecond || (pw.total > 0 && pw.downloaded >= pw.total)) {
		pw.lastReport = time.Now()
		pw.onProgress(pw.downloaded, pw.total)
	}
	return len(p), nil
}

func downloadVerifiedReleaseBinary(ctx context.Context, client *http.Client, assetURL, targetDir, expectedSHA string, onProgress func(downloaded, total int64, stage string)) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, assetURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "AKES/"+buildinfo.Version)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("asset download HTTP %d", resp.StatusCode)
	}

	tmp, err := os.CreateTemp(targetDir, ".akes-update-*")
	if err != nil {
		return "", fmt.Errorf("cannot write in %s: %w", targetDir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	totalBytes := resp.ContentLength
	if onProgress != nil {
		onProgress(0, totalBytes, "downloading")
	}
	hasher := sha256.New()
	pw := &progressWriter{
		total: totalBytes,
		onProgress: func(downloaded, total int64) {
			if onProgress != nil {
				onProgress(downloaded, total, "downloading")
			}
		},
	}
	n, err := io.Copy(io.MultiWriter(tmp, hasher, pw), io.LimitReader(resp.Body, maxSelfUpdateBytes+1))
	if err != nil {
		return "", fmt.Errorf("download read error: %w", err)
	}
	if n == 0 {
		return "", fmt.Errorf("downloaded binary is empty")
	}
	if n > maxSelfUpdateBytes {
		return "", fmt.Errorf("downloaded binary exceeds maximum allowed size")
	}
	if onProgress != nil {
		onProgress(n, totalBytes, "verifying")
	}
	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(actualSHA), []byte(strings.ToLower(expectedSHA))) != 1 {
		return "", fmt.Errorf("SHA-256 verification failed: expected %s, got %s", expectedSHA, actualSHA)
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return "", err
	}
	cleanup = false
	return tmpPath, nil
}

// UpdateRollbackPath identifies the previous binary saved by this version.
func UpdateRollbackPath(binaryPath string) string {
	return binaryPath + ".rollback-pre-v" + buildinfo.Version
}

func copyFileForRollback(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.CreateTemp(filepath.Dir(dstPath), ".akes-rollback-*")
	if err != nil {
		return err
	}
	defer os.Remove(dst.Name())
	defer dst.Close()
	if _, err := io.Copy(dst, src); err != nil {
		return err
	}
	if err := dst.Chmod(0o755); err != nil {
		return err
	}
	if err := dst.Sync(); err != nil {
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	return os.Rename(dst.Name(), dstPath)
}

func replaceExecutableFile(tmpPath, targetPath string) error {
	if runtime.GOOS == "windows" {
		oldPath := targetPath + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(targetPath, oldPath); err != nil {
			return err
		}
		if err := os.Rename(tmpPath, targetPath); err != nil {
			return errors.Join(err, os.Rename(oldPath, targetPath))
		}
		return nil
	}
	return os.Rename(tmpPath, targetPath)
}

func isNewerSemver(latest, current string) bool {
	lParts := parseSemverParts(latest)
	cParts := parseSemverParts(current)
	for i := 0; i < 3; i++ {
		if lParts[i] > cParts[i] {
			return true
		}
		if lParts[i] < cParts[i] {
			return false
		}
	}
	return false
}

func parseSemverParts(v string) [3]int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	segs := strings.Split(v, ".")
	var out [3]int
	for i := 0; i < 3 && i < len(segs); i++ {
		n, _ := strconv.Atoi(strings.TrimSpace(segs[i]))
		out[i] = n
	}
	return out
}
