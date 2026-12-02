package app

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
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
)

// VersionCheckStatus reports current build version vs latest GitHub release.
type VersionCheckStatus struct {
	CurrentVersion    string `json:"current_version"`
	LatestVersion     string `json:"latest_version,omitempty"`
	UpdateAvailable   bool   `json:"update_available"`
	ReleaseURL        string `json:"release_url,omitempty"`
	ReleaseName       string `json:"release_name,omitempty"`
	CheckedAt         string `json:"checked_at,omitempty"`
	Error             string `json:"error,omitempty"`
	CanSelfUpdate     bool   `json:"can_self_update"`
	SelfUpdateReason  string `json:"self_update_reason,omitempty"`
	InstallKind       string `json:"install_kind,omitempty"`
	AssetName         string `json:"asset_name,omitempty"`
	BinaryPath        string `json:"binary_path,omitempty"`
	ChecksumAvailable bool   `json:"checksum_available,omitempty"`
	AssetURL          string `json:"-"`
	ChecksumsURL      string `json:"-"`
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
	checkedAt      time.Time
	apiURL         string
	client         *http.Client
	downloadClient *http.Client
	execPathFn     func() (string, error)
	restartHook    func(execPath string)
	updating       atomic.Bool
}

// SetRestartHook registers the process-level in-place restart callback used by
// the web server after a verified binary replacement succeeds.
func (a *Application) SetRestartHook(fn func(execPath string)) {
	a.verCache.mu.Lock()
	a.verCache.restartHook = fn
	a.verCache.mu.Unlock()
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
	installKind = "binary"
	if strings.Contains(lower, "/cellar/") || strings.Contains(lower, "/homebrew/") {
		installKind = "homebrew"
	}

	base := filepath.Base(resolved)
	if strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe") {
		return resolved, "test", false, "self-update is disabled for test binaries"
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
			_ = a.refreshVersionStatus(a.bgCtx)
		}
		tk := time.NewTicker(6 * time.Hour)
		defer tk.Stop()
		for {
			select {
			case <-a.bgCtx.Done():
				return
			case <-tk.C:
				_ = a.refreshVersionStatus(a.bgCtx)
			}
		}
	}()
}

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

func writeVersionErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func (a *Application) handleVersionUpdate(w http.ResponseWriter, r *http.Request) {
	if !a.verCache.updating.CompareAndSwap(false, true) {
		writeVersionErr(w, http.StatusConflict, "update is already in progress")
		return
	}
	defer a.verCache.updating.Store(false)

	st := a.refreshVersionStatus(r.Context())
	if st.Error != "" && st.LatestVersion == "" {
		writeVersionErr(w, http.StatusBadGateway, st.Error)
		return
	}
	if !st.UpdateAvailable || st.LatestVersion == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":          "up_to_date",
			"current_version": st.CurrentVersion,
			"latest_version":  st.LatestVersion,
		})
		return
	}
	if !st.CanSelfUpdate || st.AssetURL == "" || st.ChecksumsURL == "" || st.BinaryPath == "" {
		msg := st.SelfUpdateReason
		if msg == "" {
			msg = "self-update unavailable for this installation"
		}
		writeVersionErr(w, http.StatusBadRequest, msg)
		return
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
			writeVersionErr(w, http.StatusBadRequest, "refusing non-HTTPS release asset URL")
			return
		}
	}

	expectedSHA, err := fetchExpectedSHA256(r.Context(), dlClient, st.ChecksumsURL, st.AssetName)
	if err != nil {
		writeVersionErr(w, http.StatusBadGateway, "checksum lookup failed: "+err.Error())
		return
	}

	tmpPath, err := downloadVerifiedReleaseBinary(r.Context(), dlClient, st.AssetURL, filepath.Dir(st.BinaryPath), expectedSHA)
	if err != nil {
		writeVersionErr(w, http.StatusBadRequest, err.Error())
		return
	}
	keepTmp := false
	defer func() {
		if !keepTmp && tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	rollbackPath := st.BinaryPath + ".rollback-pre-v" + buildinfo.Version
	_ = copyFileForRollback(st.BinaryPath, rollbackPath)

	if err := replaceExecutableFile(tmpPath, st.BinaryPath); err != nil {
		writeVersionErr(w, http.StatusInternalServerError, "replace binary failed: "+err.Error())
		return
	}
	keepTmp = true

	a.verCache.mu.RLock()
	hook := a.verCache.restartHook
	a.verCache.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":            "restarting",
		"from_version":      buildinfo.Version,
		"to_version":        st.LatestVersion,
		"asset_name":        st.AssetName,
		"binary_path":       st.BinaryPath,
		"restart_scheduled": hook != nil,
	})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	if hook != nil {
		targetPath := st.BinaryPath
		time.AfterFunc(350*time.Millisecond, func() {
			hook(targetPath)
		})
	}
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

func downloadVerifiedReleaseBinary(ctx context.Context, client *http.Client, assetURL, targetDir, expectedSHA string) (string, error) {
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

	hasher := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(resp.Body, maxSelfUpdateBytes+1))
	if err != nil {
		return "", fmt.Errorf("download read error: %w", err)
	}
	if n == 0 {
		return "", fmt.Errorf("downloaded binary is empty")
	}
	if n > maxSelfUpdateBytes {
		return "", fmt.Errorf("downloaded binary exceeds maximum allowed size")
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

func copyFileForRollback(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	tmpDst := dstPath + ".tmp"
	dst, err := os.OpenFile(tmpDst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpDst)
		return err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmpDst)
		return err
	}
	return os.Rename(tmpDst, dstPath)
}

func replaceExecutableFile(tmpPath, targetPath string) error {
	if runtime.GOOS == "windows" {
		oldPath := targetPath + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(targetPath, oldPath); err != nil {
			return err
		}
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
