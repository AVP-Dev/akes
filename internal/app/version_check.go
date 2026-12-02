package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/buildinfo"
	"github.com/AVP-Dev/akes/internal/security"
)

const defaultReleaseAPIURL = "https://api.github.com/repos/AVP-Dev/akes/releases/latest"

// VersionCheckStatus reports current build version vs latest GitHub release.
type VersionCheckStatus struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	ReleaseURL      string `json:"release_url,omitempty"`
	ReleaseName     string `json:"release_name,omitempty"`
	CheckedAt       string `json:"checked_at,omitempty"`
	Error           string `json:"error,omitempty"`
}

type versionCache struct {
	mu        sync.RWMutex
	status    VersionCheckStatus
	checkedAt time.Time
	apiURL    string
	client    *http.Client
}

func (a *Application) getVersionStatus() VersionCheckStatus {
	a.verCache.mu.RLock()
	st := a.verCache.status
	a.verCache.mu.RUnlock()
	st.CurrentVersion = buildinfo.Version
	if st.LatestVersion != "" {
		st.UpdateAvailable = isNewerSemver(st.LatestVersion, st.CurrentVersion)
	}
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

	var payload struct {
		TagName string `json:"tag_name"`
		Name    string `json:"name"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return a.recordVersionCheckError(err)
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
	}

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
