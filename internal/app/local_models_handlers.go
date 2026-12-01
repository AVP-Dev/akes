package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/AVP-Dev/akes/internal/modelmanager"
)

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (a *Application) handleLocalModelCatalog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.LocalModels.Catalog())
}
func (a *Application) handleLocalModelUpdates(w http.ResponseWriter, r *http.Request) {
	updates, err := a.LocalModels.Updates(r.Context())
	if err != nil {
		http.Error(w, "model update check failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updates": updates})
}
func (a *Application) handleLocalModelList(w http.ResponseWriter, r *http.Request) {
	models, err := a.LocalModels.List(r.Context())
	if err != nil {
		http.Error(w, "model list unavailable", http.StatusInternalServerError)
		return
	}
	runtimes, err := a.LocalModels.Runtimes(r.Context())
	if err != nil {
		http.Error(w, "runtime list unavailable", http.StatusInternalServerError)
		return
	}
	downloads := a.LocalModels.ActiveDownloads()
	for i := range downloads {
		if downloads[i].Error != "" && a.Redactor != nil {
			downloads[i].Error = a.Redactor.Redact(downloads[i].Error)
		}
	}
	cfg := a.currentConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"models":           models,
		"runtimes":         runtimes,
		"catalog":          a.LocalModels.Catalog(),
		"downloads":        downloads,
		"decision_enabled": a.Decision != nil && a.Decision.Enabled(),
		"cpu_threads":      cfg.Decision.CPUThreads,
		"timeout_ms":       cfg.Decision.TimeoutMillis,
	})
}
func (a *Application) handleLocalRuntimeList(w http.ResponseWriter, r *http.Request) {
	runtimes, err := a.LocalModels.Runtimes(r.Context())
	if err != nil {
		http.Error(w, "runtime list unavailable", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runtimes": runtimes})
}
func (a *Application) handleLocalRuntimeDelete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Version  string `json:"version"`
		Platform string `json:"platform"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if err := a.LocalModels.RemoveRuntime(r.Context(), in.Version, in.Platform); err != nil {
		http.Error(w, "runtime is in use or could not be removed", http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}
func (a *Application) handleLocalModelProgress(w http.ResponseWriter, r *http.Request) {
	p := a.LocalModels.DownloadStatus(r.URL.Query().Get("id"), r.URL.Query().Get("version"))
	if p.Error != "" && a.Redactor != nil {
		p.Error = a.Redactor.Redact(p.Error)
	}
	writeJSON(w, http.StatusOK, p)
}
func (a *Application) handleLocalModelInstall(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	var spec modelmanager.Spec
	if err := json.Unmarshal(body, &spec); err != nil {
		http.Error(w, "invalid model specification", http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("async") == "1" {
		if err := a.LocalModels.StartInstallAsync(spec, nil); err != nil {
			msg := err.Error()
			if a.Redactor != nil {
				msg = a.Redactor.Redact(msg)
			}
			http.Error(w, msg, http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "downloading", "id": spec.ID, "version": spec.Version})
		return
	}
	model, err := a.LocalModels.Install(r.Context(), spec, func(name string, got, total int64) {
		a.Logger.Info(r.Context(), "local model download progress", "model", spec.ID, "version", spec.Version, "artifact", name, "bytes", got, "total_bytes", total)
	})
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, context.Canceled) {
			status = http.StatusRequestTimeout
		}
		msg := err.Error()
		if a.Redactor != nil {
			msg = a.Redactor.Redact(msg)
		}
		http.Error(w, msg, status)
		return
	}
	writeJSON(w, http.StatusCreated, model)
}
func (a *Application) handleLocalModelImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<30)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		http.Error(w, "invalid or oversized model import", http.StatusBadRequest)
		return
	}
	defer r.MultipartForm.RemoveAll()
	var spec modelmanager.Spec
	if err := json.Unmarshal([]byte(r.FormValue("spec")), &spec); err != nil {
		http.Error(w, "invalid model metadata", http.StatusBadRequest)
		return
	}
	root := filepath.Join(a.currentConfig().Storage.DataDir, "models")
	stage, err := os.MkdirTemp(root, ".upload-")
	if err != nil {
		http.Error(w, "model import unavailable", http.StatusInternalServerError)
		return
	}
	defer os.RemoveAll(stage)
	allowed := map[string]bool{}
	for _, artifact := range spec.Artifacts {
		allowed[artifact.Name] = true
	}
	files := r.MultipartForm.File["files"]
	if len(files) != len(allowed) {
		http.Error(w, "uploaded artifacts do not match model metadata", http.StatusBadRequest)
		return
	}
	for _, header := range files {
		name := filepath.Base(header.Filename)
		if name != header.Filename || !allowed[name] {
			http.Error(w, "unexpected model artifact name", http.StatusBadRequest)
			return
		}
		src, err := header.Open()
		if err != nil {
			http.Error(w, "cannot read model artifact", http.StatusBadRequest)
			return
		}
		dst, err := os.OpenFile(filepath.Join(stage, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			src.Close()
			http.Error(w, "cannot stage model artifact", http.StatusInternalServerError)
			return
		}
		n, copyErr := io.Copy(dst, io.LimitReader(src, 1<<30+1))
		src.Close()
		dst.Close()
		if copyErr != nil || n > 1<<30 {
			http.Error(w, "model artifact exceeds size limit", http.StatusRequestEntityTooLarge)
			return
		}
	}
	model, err := a.LocalModels.Import(r.Context(), spec, stage)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, model)
}
func (a *Application) handleLocalModelCancel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if !a.LocalModels.Cancel(in.ID, in.Version) {
		http.Error(w, "download not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "cancelling"})
}
func (a *Application) handleLocalModelActivate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if err := a.LocalModels.Activate(r.Context(), in.ID, in.Version); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": true, "model_id": in.ID, "version": in.Version})
}
func (a *Application) handleLocalModelDeactivate(w http.ResponseWriter, r *http.Request) {
	if err := a.LocalModels.Deactivate(r.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": false})
}
func (a *Application) handleLocalModelDelete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if err := a.LocalModels.Remove(r.Context(), in.ID, in.Version); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}
func (a *Application) handleLocalDecisionSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CPUThreads    int `json:"cpu_threads"`
		TimeoutMillis int `json:"timeout_ms"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil || in.CPUThreads < 1 || in.CPUThreads > 64 || in.TimeoutMillis < 100 || in.TimeoutMillis > 30000 {
		http.Error(w, "cpu_threads must be 1..64 and timeout_ms 100..30000", http.StatusBadRequest)
		return
	}
	if a.Decision.Enabled() {
		http.Error(w, "deactivate the Decision Service before changing runtime resource settings", http.StatusConflict)
		return
	}
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	oldThreads, oldTimeout := a.Config.Decision.CPUThreads, a.Config.Decision.TimeoutMillis
	a.Config.Decision.CPUThreads = in.CPUThreads
	a.Config.Decision.TimeoutMillis = in.TimeoutMillis
	if err := a.Config.SaveRuntimeOverrides(); err != nil {
		a.Config.Decision.CPUThreads = oldThreads
		a.Config.Decision.TimeoutMillis = oldTimeout
		http.Error(w, "settings could not be saved", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cpu_threads": in.CPUThreads, "timeout_ms": in.TimeoutMillis})
}
