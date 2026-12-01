// Package modelmanager owns local model artifacts independently of the inference adapter.
package modelmanager

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/AVP-Dev/akes/internal/decision"
	"github.com/AVP-Dev/akes/internal/security"
)

var safeName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,100}$`)
var safeModelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,180}$`)

func isSafeArtifactPath(p string) bool {
	clean := filepath.Clean(filepath.FromSlash(p))
	if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") || clean == "." {
		return false
	}
	parts := strings.Split(clean, string(os.PathSeparator))
	for _, part := range parts {
		if !safeName.MatchString(part) {
			return false
		}
	}
	return true
}

func modelDirectoryName(id, version string) string {
	return strings.NewReplacer("/", "_", "\\", "_").Replace(id) + "-" + version
}

type Artifact struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Revision string `json:"revision,omitempty"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size,omitempty"`
}

type Spec struct {
	ID, Name, Version, Revision, Source, Purpose, Runtime, Adapter, Format, License string
	ContextWindow                                                                   int
	Capabilities                                                                    []string
	Artifacts                                                                       []Artifact
}

type Model struct {
	Spec
	Path, ModelPath, RuntimePath, TokenizerPath string
	SizeBytes                                   int64
	Checksums                                   map[string]string
	InstallStatus, CompatibilityStatus          string
	InstalledAt                                 string
	Active                                      bool
}

type Manager struct {
	db             *sql.DB
	root           string
	client         *http.Client
	validate       func(context.Context, Model) error
	onActivate     func(context.Context, Model) error
	onDeactivate   func(context.Context) error
	mu             sync.Mutex
	activeRequests int
	activeID       string
	activeVersion  string
	cancelMu       sync.Mutex
	cancels        map[string]context.CancelFunc
	progress       map[string]DownloadProgress
	bgCtx          context.Context
	bgCancel       context.CancelFunc
	bgWG           sync.WaitGroup
}

type DownloadProgress struct {
	ID            string `json:"id"`
	Version       string `json:"version"`
	Artifact      string `json:"artifact,omitempty"`
	Bytes         int64  `json:"bytes"`
	Total         int64  `json:"total,omitempty"`
	AllBytes      int64  `json:"all_bytes,omitempty"`
	AllTotal      int64  `json:"all_total,omitempty"`
	ArtifactIndex int    `json:"artifact_index,omitempty"`
	ArtifactCount int    `json:"artifact_count,omitempty"`
	Stage         string `json:"stage,omitempty"`
	Status        string `json:"status"`
	Error         string `json:"error,omitempty"`
}
type Runtime struct {
	Version     string `json:"version"`
	Platform    string `json:"platform"`
	Source      string `json:"source"`
	Path        string `json:"path"`
	SHA256      string `json:"sha256"`
	SizeBytes   int64  `json:"size_bytes"`
	InstalledAt string `json:"installed_at"`
}

type runtimePackage struct {
	url, sha, mainLib string
	size              int64
}

func pinnedRuntimePackage() (runtimePackage, error) {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "linux/amd64":
		return runtimePackage{"https://files.pythonhosted.org/packages/f2/2b/b57c8a2466a3126dbe0a792f56ad7290949b02f47b86216cd47d857e4b77/onnxruntime-1.23.2-cp313-cp313-manylinux_2_27_x86_64.manylinux_2_28_x86_64.whl", "8bace4e0d46480fbeeb7bbe1ffe1f080e6663a42d1086ff95c1551f2d39e7872", "libonnxruntime.so.1.23.2", 17382518}, nil
	case "linux/arm64":
		return runtimePackage{"https://files.pythonhosted.org/packages/1c/a1/428ee29c6eaf09a6f6be56f836213f104618fb35ac6cc586ff0f477263eb/onnxruntime-1.23.2-cp313-cp313-manylinux_2_27_aarch64.manylinux_2_28_aarch64.whl", "45d127d6e1e9b99d1ebeae9bcd8f98617a812f53f46699eafeb976275744826b", "libonnxruntime.so.1.23.2", 15226898}, nil
	default:
		return runtimePackage{}, fmt.Errorf("managed ONNX Runtime is not packaged for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
}

func New(db *sql.DB, root string, validate func(context.Context, Model) error) (*Manager, error) {
	if db == nil || strings.TrimSpace(root) == "" {
		return nil, errors.New("model database and root are required")
	}
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, err
	}
	if err := os.Chmod(root, 0o750); err != nil {
		return nil, err
	}
	var id, version string
	_ = db.QueryRow(`SELECT id, version FROM local_models WHERE active=1 LIMIT 1`).Scan(&id, &version)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Manager{db: db, root: root, client: security.NewSafeHTTPClient(security.OutboundPolicy{Timeout: 30 * time.Minute}), validate: validate, activeID: id, activeVersion: version, cancels: make(map[string]context.CancelFunc), progress: make(map[string]DownloadProgress), bgCtx: bgCtx, bgCancel: bgCancel}, nil
}

// Shutdown cancels any in-flight background model installations and waits up to ctx.Done().
func (m *Manager) Shutdown(ctx context.Context) error {
	if m.bgCancel != nil {
		m.bgCancel()
	}
	done := make(chan struct{})
	go func() {
		m.bgWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) SetActivationHooks(onActivate func(context.Context, Model) error, onDeactivate func(context.Context) error) {
	m.onActivate, m.onDeactivate = onActivate, onDeactivate
}

func (m *Manager) Catalog() []Spec {
	return []Spec{
		{
			ID:            "supersoniclabs/julia-2-int8",
			Name:          "Julia 2 INT8",
			Version:       "int8-b3e610b",
			Revision:      "b3e610b47d140cc4fcbd00d7b58b86184a13bcff",
			Source:        "huggingface",
			Purpose:       "decision",
			Runtime:       "managed-python",
			Adapter:       "julia2",
			Format:        "safetensors-int8",
			License:       "Apache-2.0",
			ContextWindow: 262144,
			Capabilities:  []string{"choice", "score", "noul"},
			Artifacts: []Artifact{
				{Name: "config.json", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/config.json", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "6a0dc23db9cb2607cfbebaa1661265907ed934f139215252f6f367090c7d38d5", Size: 3547},
				{Name: "trunk/config.json", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/trunk/config.json", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "b90b86f35c8e6925ef74ee04d0e758f0a845c83a42089ad82bbaa948de9b4204", Size: 2907},
				{Name: "tokenizer/tokenizer.json", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/tokenizer/tokenizer.json", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "fe000e3ed39ed12b8d2481d527d44f93c65d37e87645d2dcc80d1bf9d50d2927", Size: 12807196},
				{Name: "tokenizer/vocab.json", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/tokenizer/vocab.json", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "ce99b4cb2983d118806ce0a8b777a35b093e2000a503ebde25853284c9dfa003", Size: 6722759},
				{Name: "tokenizer/merges.txt", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/tokenizer/merges.txt", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "a9d356d7bdf1ef4949e3e748e95b8e10ad9d4e2e838eddc38a0a7b6b94d1db8d", Size: 3353259},
				{Name: "tokenizer/tokenizer_config.json", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/tokenizer/tokenizer_config.json", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "e611fbccc7c29ef3b1cafb1cb7ea548d189968632901d678fd62be68c47885de", Size: 16712},
				{Name: "int8/model.safetensors", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/int8/model.safetensors", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "de3ec1c7f496bf8d497432a91540e53c5d9c77c29ee0ebe10016900b7c714d55", Size: 1393171528},
				{Name: "runtime/julia2/__init__.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/__init__.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "18965c609bd7d0ce28649928813afda599f472dd53a51dcc11699af5a0161a11", Size: 24683},
				{Name: "runtime/julia2/trunk.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/trunk.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "da0de6f2ce1c74687a6d40ee00d817b0bb8b3b245d656e4ac36957425d19c78e", Size: 19452},
				{Name: "runtime/julia2/quant.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/quant.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "a2ec438c47fba8ed6fde7da3c42e1c6f14f7dfed055ef9800a9420470c001463", Size: 8398},
				{Name: "runtime/julia2/prompt.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/prompt.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "50e554889996373261cc7729db5a54e6b5967b7de90b1b1d45b2b2579a96bb9c", Size: 2501},
				{Name: "runtime/julia2/kernels.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/kernels.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "3c0aa293dec9854556caf9fc4292cf46e33959a3d77f14bfcbf7035f1eef79a7", Size: 4283},
				{Name: "runtime/julia2/vision.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/vision.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "d085e5db7ae76b3a9a2fdb7e388cafb24efbe901f996a3a6913374733160a4bc", Size: 7912},
				{Name: "runtime/julia2/audio.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/audio.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "219125d01d781cb7c052e5bb576b1210d4dde98ae6eacd9658b3781570aca4af", Size: 15391},
			},
		},
		{
			ID:            "supersoniclabs/julia-2-int4",
			Name:          "Julia 2 INT4",
			Version:       "int4-b3e610b",
			Revision:      "b3e610b47d140cc4fcbd00d7b58b86184a13bcff",
			Source:        "huggingface",
			Purpose:       "decision",
			Runtime:       "managed-python",
			Adapter:       "julia2",
			Format:        "safetensors-int4",
			License:       "Apache-2.0",
			ContextWindow: 262144,
			Capabilities:  []string{"choice", "score", "noul"},
			Artifacts: []Artifact{
				{Name: "config.json", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/config.json", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "6a0dc23db9cb2607cfbebaa1661265907ed934f139215252f6f367090c7d38d5", Size: 3547},
				{Name: "trunk/config.json", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/trunk/config.json", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "b90b86f35c8e6925ef74ee04d0e758f0a845c83a42089ad82bbaa948de9b4204", Size: 2907},
				{Name: "tokenizer/tokenizer.json", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/tokenizer/tokenizer.json", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "fe000e3ed39ed12b8d2481d527d44f93c65d37e87645d2dcc80d1bf9d50d2927", Size: 12807196},
				{Name: "tokenizer/vocab.json", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/tokenizer/vocab.json", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "ce99b4cb2983d118806ce0a8b777a35b093e2000a503ebde25853284c9dfa003", Size: 6722759},
				{Name: "tokenizer/merges.txt", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/tokenizer/merges.txt", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "a9d356d7bdf1ef4949e3e748e95b8e10ad9d4e2e838eddc38a0a7b6b94d1db8d", Size: 3353259},
				{Name: "tokenizer/tokenizer_config.json", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/tokenizer/tokenizer_config.json", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "e611fbccc7c29ef3b1cafb1cb7ea548d189968632901d678fd62be68c47885de", Size: 16712},
				{Name: "int4/model.safetensors", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/int4/model.safetensors", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "617b65c145e94d448a8fd3a86f755a806295c2d0b3e3408578ba1e7411bc3a5f", Size: 1158507770},
				{Name: "runtime/julia2/__init__.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/__init__.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "18965c609bd7d0ce28649928813afda599f472dd53a51dcc11699af5a0161a11", Size: 24683},
				{Name: "runtime/julia2/trunk.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/trunk.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "da0de6f2ce1c74687a6d40ee00d817b0bb8b3b245d656e4ac36957425d19c78e", Size: 19452},
				{Name: "runtime/julia2/quant.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/quant.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "a2ec438c47fba8ed6fde7da3c42e1c6f14f7dfed055ef9800a9420470c001463", Size: 8398},
				{Name: "runtime/julia2/prompt.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/prompt.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "50e554889996373261cc7729db5a54e6b5967b7de90b1b1d45b2b2579a96bb9c", Size: 2501},
				{Name: "runtime/julia2/kernels.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/kernels.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "3c0aa293dec9854556caf9fc4292cf46e33959a3d77f14bfcbf7035f1eef79a7", Size: 4283},
				{Name: "runtime/julia2/vision.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/vision.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "d085e5db7ae76b3a9a2fdb7e388cafb24efbe901f996a3a6913374733160a4bc", Size: 7912},
				{Name: "runtime/julia2/audio.py", URL: "https://huggingface.co/SupersonicLabs/Julia-2/resolve/b3e610b47d140cc4fcbd00d7b58b86184a13bcff/runtime/julia2/audio.py", Revision: "b3e610b47d140cc4fcbd00d7b58b86184a13bcff", SHA256: "219125d01d781cb7c052e5bb576b1210d4dde98ae6eacd9658b3781570aca4af", Size: 15391},
			},
		},
		{
			ID:            "supersoniclabs/julia-1.5",
			Name:          "Julia 1.5 (Legacy)",
			Version:       "onnx-int8-f895ef8",
			Revision:      "onnx:f895ef8bd1f4d090cf2f8fbcb83f8385c3b20808;tokenizer:2b15c0ad9829a21d3bef81e349e17baa0c4471e8",
			Source:        "huggingface",
			Purpose:       "legacy-decision",
			Runtime:       "onnxruntime",
			Adapter:       "julia15",
			Format:        "onnx-int8",
			License:       "Apache-2.0",
			ContextWindow: 1024,
			Capabilities:  []string{"choice", "score", "noul"},
			Artifacts: []Artifact{
				{Name: "model.onnx", URL: "https://huggingface.co/DungxND/Julia-1.5-ONNX/resolve/f895ef8bd1f4d090cf2f8fbcb83f8385c3b20808/model.onnx", Revision: "f895ef8bd1f4d090cf2f8fbcb83f8385c3b20808", SHA256: "fd04616db5ffe62ab60046177866693e425aa55b5dcc99b8cdfcbd768df1e24a", Size: 160827846},
				{Name: "tokenizer.json", URL: "https://huggingface.co/SupersonicLabs/Julia-1.5/resolve/2b15c0ad9829a21d3bef81e349e17baa0c4471e8/tokenizer/tokenizer.json", Revision: "2b15c0ad9829a21d3bef81e349e17baa0c4471e8", SHA256: "609d8f4c067cd3950f88594c5a802616cea245823836ef5848ee4fc40aab5b6f", Size: 34363188},
			},
		},
	}
}

func (m *Manager) List(ctx context.Context) ([]Model, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT id,name,version,revision,source,purpose,runtime,adapter,format,license,context_window,capabilities_json,path,model_path,runtime_path,tokenizer_path,size_bytes,checksums_json,install_status,compatibility_status,installed_at,active FROM local_models ORDER BY installed_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Model
	for rows.Next() {
		var x Model
		var caps, checks string
		if err := rows.Scan(&x.ID, &x.Name, &x.Version, &x.Revision, &x.Source, &x.Purpose, &x.Runtime, &x.Adapter, &x.Format, &x.License, &x.ContextWindow, &caps, &x.Path, &x.ModelPath, &x.RuntimePath, &x.TokenizerPath, &x.SizeBytes, &checks, &x.InstallStatus, &x.CompatibilityStatus, &x.InstalledAt, &x.Active); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(caps), &x.Capabilities)
		_ = json.Unmarshal([]byte(checks), &x.Checksums)
		x.Spec.Artifacts = nil
		out = append(out, x)
	}
	return out, rows.Err()
}

// StartInstallAsync validates spec and starts Install in a background goroutine tied to Manager's lifecycle.
func (m *Manager) StartInstallAsync(spec Spec, progress func(name string, got, total int64)) error {
	if err := validateSpec(spec); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(m.root, modelDirectoryName(spec.ID, spec.Version))); err == nil {
		return errors.New("model version directory already exists")
	}
	key := spec.ID + "@" + spec.Version
	m.cancelMu.Lock()
	if _, exists := m.cancels[key]; exists {
		m.cancelMu.Unlock()
		return errors.New("download already in progress")
	}
	m.cancelMu.Unlock()

	m.bgWG.Add(1)
	go func() {
		defer m.bgWG.Done()
		_, _ = m.Install(m.bgCtx, spec, progress)
	}()
	return nil
}

func (m *Manager) Install(ctx context.Context, spec Spec, progress func(name string, got, total int64)) (model Model, retErr error) {
	if err := validateSpec(spec); err != nil {
		return Model{}, err
	}
	var totalBytes int64
	for _, a := range spec.Artifacts {
		if !isSafeArtifactPath(a.Name) {
			return Model{}, errors.New("unsafe artifact filename")
		}
		if a.Size > 0 {
			totalBytes += a.Size
		}
	}
	key := spec.ID + "@" + spec.Version
	ctx, cancel := context.WithCancel(ctx)
	m.cancelMu.Lock()
	if _, exists := m.cancels[key]; exists {
		m.cancelMu.Unlock()
		cancel()
		return Model{}, errors.New("download already in progress")
	}
	m.cancels[key] = cancel
	m.progress[key] = DownloadProgress{
		ID:            spec.ID,
		Version:       spec.Version,
		Artifact:      "Checking system resources",
		AllTotal:      totalBytes,
		ArtifactCount: len(spec.Artifacts),
		Stage:         "checking_resources",
		Status:        "downloading",
	}
	m.cancelMu.Unlock()
	defer func() {
		cancel()
		m.cancelMu.Lock()
		delete(m.cancels, key)
		m.cancelMu.Unlock()
		if retErr != nil {
			if errors.Is(retErr, context.Canceled) {
				m.setProgress(key, "cancelled", retErr)
			} else {
				m.setProgress(key, "failed", retErr)
			}
		}
	}()
	if _, err := os.Stat(filepath.Join(m.root, modelDirectoryName(spec.ID, spec.Version))); err == nil {
		return Model{}, errors.New("model version directory already exists")
	}
	pyPath := "python3"
	if strings.EqualFold(spec.Adapter, "julia2") {
		precision := "int8"
		if strings.Contains(strings.ToLower(spec.Format), "int4") || strings.Contains(strings.ToLower(spec.ID), "int4") {
			precision = "int4"
		}
		if err := decision.CheckSystemResources(m.root, precision); err != nil {
			return Model{}, fmt.Errorf("system resources: %w", err)
		}
		managedVenv := filepath.Join(m.root, "runtimes", "julia2-venv")
		detected, err := decision.FindPythonExecutable(filepath.Join(managedVenv, "bin", "python3"))
		if err != nil {
			m.updateStage(key, "python_runtime", "Python runtime (torch, safetensors, tokenizers)")
			detected, err = decision.EnsurePythonRuntime(ctx, managedVenv)
			if err != nil {
				return Model{}, fmt.Errorf("bootstrap python runtime: %w", err)
			}
		}
		pyPath = detected
	}
	stage, err := os.MkdirTemp(m.root, ".install-")
	if err != nil {
		return Model{}, err
	}
	defer os.RemoveAll(stage)
	checks := make(map[string]string, len(spec.Artifacts))
	if totalBytes > 0 {
		free, err := availableBytes(m.root)
		if err != nil {
			return Model{}, err
		}
		if free < totalBytes*2 {
			return Model{}, errors.New("insufficient disk space for model installation")
		}
	}
	var installedSize int64
	for idx, a := range spec.Artifacts {
		if len(a.SHA256) != 64 {
			return Model{}, fmt.Errorf("artifact %s requires SHA-256", a.Name)
		}
		if a.Size < 0 || a.Size > 2<<30 {
			return Model{}, fmt.Errorf("artifact %s has an invalid or excessive size", a.Name)
		}
		if _, err := security.ValidateOutboundURL(a.URL, security.OutboundPolicy{}); err != nil {
			return Model{}, fmt.Errorf("artifact URL: %w", err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
		if err != nil {
			return Model{}, err
		}
		resp, err := m.client.Do(req)
		if err != nil {
			return Model{}, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return Model{}, fmt.Errorf("download %s: HTTP %d", a.Name, resp.StatusCode)
		}
		dest := filepath.Join(stage, filepath.FromSlash(a.Name))
		if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
			resp.Body.Close()
			return Model{}, err
		}
		f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			resp.Body.Close()
			return Model{}, err
		}
		h := sha256.New()
		limit := int64(2<<30) + 1
		if a.Size > 0 {
			limit = a.Size + 1
		}
		doneSoFar := installedSize
		artifactIdx := idx + 1
		artifactCnt := len(spec.Artifacts)
		reader := &progressReader{r: resp.Body, name: a.Name, total: resp.ContentLength, onProgress: func(name string, got, total int64) {
			m.cancelMu.Lock()
			p := m.progress[key]
			p.Stage = "downloading"
			p.Artifact, p.Bytes, p.Total = name, got, total
			p.AllBytes = doneSoFar + got
			p.AllTotal = totalBytes
			p.ArtifactIndex = artifactIdx
			p.ArtifactCount = artifactCnt
			m.progress[key] = p
			m.cancelMu.Unlock()
			if progress != nil {
				progress(name, got, total)
			}
		}}
		n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(reader, limit))
		closeBodyErr := resp.Body.Close()
		closeFileErr := f.Close()
		if copyErr != nil {
			return Model{}, copyErr
		}
		if closeBodyErr != nil {
			return Model{}, closeBodyErr
		}
		if closeFileErr != nil {
			return Model{}, closeFileErr
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(sum, a.SHA256) {
			return Model{}, fmt.Errorf("artifact %s checksum mismatch", a.Name)
		}
		if n > 2<<30 || a.Size > 0 && n != a.Size {
			return Model{}, fmt.Errorf("artifact %s size mismatch or exceeds limit", a.Name)
		}
		checks[a.Name] = sum
		installedSize += n
	}
	m.updateStage(key, "verifying", "Verifying runtime and compatibility")
	final := filepath.Join(m.root, modelDirectoryName(spec.ID, spec.Version))
	if err := os.Rename(stage, final); err != nil {
		return Model{}, err
	}
	model = Model{Spec: spec, Path: final, SizeBytes: installedSize, Checksums: checks, InstallStatus: "installed", CompatibilityStatus: "unchecked", InstalledAt: time.Now().UTC().Format(time.RFC3339Nano)}
	model.RuntimePath = filepath.Join(final, "libonnxruntime.so")
	model.TokenizerPath = filepath.Join(final, "tokenizer.json")
	for _, a := range spec.Artifacts {
		lower := strings.ToLower(a.Name)
		if strings.HasSuffix(lower, ".onnx") {
			model.ModelPath = filepath.Join(final, filepath.FromSlash(a.Name))
		}
		if strings.HasSuffix(lower, ".safetensors") {
			model.ModelPath = filepath.Join(final, filepath.FromSlash(a.Name))
		}
		if strings.Contains(lower, "tokenizer") && strings.HasSuffix(lower, ".json") {
			model.TokenizerPath = filepath.Join(final, filepath.FromSlash(a.Name))
		}
	}
	if strings.EqualFold(spec.Adapter, "julia2") {
		model.RuntimePath = pyPath
	} else if _, err := os.Stat(model.RuntimePath); err != nil {
		runtimePath, runtimeErr := m.ensureRuntime(ctx)
		if runtimeErr != nil {
			_ = os.RemoveAll(final)
			return Model{}, fmt.Errorf("install compatible ONNX Runtime: %w", runtimeErr)
		}
		model.RuntimePath = runtimePath
	}
	if m.validate != nil {
		if err := m.validate(ctx, model); err != nil {
			_ = os.RemoveAll(final)
			return Model{}, fmt.Errorf("model compatibility check: %w", err)
		}
		model.CompatibilityStatus = "compatible"
	}
	if err := m.save(ctx, model); err != nil {
		_ = os.RemoveAll(final)
		m.setProgress(key, "failed", err)
		return Model{}, err
	}
	m.setProgress(key, "complete", nil)
	return model, nil
}

type progressReader struct {
	r          io.Reader
	name       string
	total      int64
	got        int64
	onProgress func(string, int64, int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, e := p.r.Read(b)
	p.got += int64(n)
	if p.onProgress != nil {
		p.onProgress(p.name, p.got, p.total)
	}
	return n, e
}

func (m *Manager) Cancel(id, version string) bool {
	key := id + "@" + version
	m.cancelMu.Lock()
	defer m.cancelMu.Unlock()
	c, ok := m.cancels[key]
	if ok {
		c()
	}
	return ok
}
func (m *Manager) DownloadStatus(id, version string) DownloadProgress {
	m.cancelMu.Lock()
	defer m.cancelMu.Unlock()
	return m.progress[id+"@"+version]
}

// ActiveDownloads returns all currently active model downloads.
func (m *Manager) ActiveDownloads() []DownloadProgress {
	m.cancelMu.Lock()
	defer m.cancelMu.Unlock()
	out := make([]DownloadProgress, 0, len(m.cancels))
	for key := range m.cancels {
		if p, ok := m.progress[key]; ok {
			out = append(out, p)
		}
	}
	return out
}

func (m *Manager) updateStage(key, stage, artifact string) {
	m.cancelMu.Lock()
	defer m.cancelMu.Unlock()
	p := m.progress[key]
	p.Stage = stage
	p.Artifact = artifact
	m.progress[key] = p
}

func (m *Manager) setProgress(key, status string, err error) {
	m.cancelMu.Lock()
	defer m.cancelMu.Unlock()
	p := m.progress[key]
	p.Status = status
	p.Stage = status
	if err != nil {
		msg := strings.TrimSpace(err.Error())
		if len(msg) > 220 {
			msg = msg[:220] + "…"
		}
		p.Error = msg
	}
	m.progress[key] = p
}

func (m *Manager) Runtimes(ctx context.Context) ([]Runtime, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT version,platform,source,path,sha256,size_bytes,installed_at FROM local_model_runtimes ORDER BY installed_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Runtime
	for rows.Next() {
		var x Runtime
		if err := rows.Scan(&x.Version, &x.Platform, &x.Source, &x.Path, &x.SHA256, &x.SizeBytes, &x.InstalledAt); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (m *Manager) RemoveRuntime(ctx context.Context, version, platform string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeRequests > 0 {
		return errors.New("cannot remove runtime while inference is active")
	}
	var path string
	if err := m.db.QueryRowContext(ctx, `SELECT path FROM local_model_runtimes WHERE version=? AND platform=?`, version, platform).Scan(&path); err != nil {
		return err
	}
	var using int
	if err := m.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_models WHERE runtime_path=?`, path).Scan(&using); err != nil {
		return err
	}
	if using > 0 {
		return errors.New("runtime is still referenced by an installed model")
	}
	root, _ := filepath.Abs(filepath.Join(m.root, "runtimes"))
	abs, _ := filepath.Abs(path)
	rel, err := filepath.Rel(root, abs)
	if err != nil || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return errors.New("runtime path is outside managed directory")
	}
	if err := os.RemoveAll(filepath.Dir(abs)); err != nil {
		return err
	}
	_, err = m.db.ExecContext(ctx, `DELETE FROM local_model_runtimes WHERE version=? AND platform=?`, version, platform)
	return err
}

func (m *Manager) Updates(ctx context.Context) ([]Spec, error) {
	installed, err := m.List(ctx)
	if err != nil {
		return nil, err
	}
	latest := m.Catalog()
	var updates []Spec
	for _, candidate := range latest {
		found := false
		for _, model := range installed {
			if model.ID == candidate.ID && model.Version == candidate.Version {
				found = true
				break
			}
		}
		if !found {
			updates = append(updates, candidate)
		}
	}
	return updates, nil
}

func (m *Manager) ensureRuntime(ctx context.Context) (string, error) {
	const version = "1.23.2"
	platform := runtime.GOOS + "-" + runtime.GOARCH
	var path string
	if err := m.db.QueryRowContext(ctx, `SELECT path FROM local_model_runtimes WHERE version=? AND platform=?`, version, platform).Scan(&path); err == nil {
		if st, e := os.Stat(path); e == nil && st.Mode().IsRegular() {
			return path, nil
		}
	}
	pkg, err := pinnedRuntimePackage()
	if err != nil {
		return "", err
	}
	free, err := availableBytes(m.root)
	if err != nil {
		return "", err
	}
	if free < pkg.size*2 {
		return "", errors.New("insufficient disk space for ONNX Runtime")
	}
	tmp, err := os.CreateTemp(m.root, ".ort-*.whl")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pkg.url, nil)
	if err != nil {
		tmp.Close()
		return "", err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		tmp.Close()
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		tmp.Close()
		return "", fmt.Errorf("runtime download returned HTTP %d", resp.StatusCode)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, pkg.size+1))
	resp.Body.Close()
	closeErr := tmp.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if n != pkg.size || sum != pkg.sha {
		return "", errors.New("ONNX Runtime package size or checksum mismatch")
	}
	archive, err := zip.OpenReader(tmpPath)
	if err != nil {
		return "", err
	}
	defer archive.Close()
	stage, err := os.MkdirTemp(filepath.Join(m.root), ".ort-extract-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	mainPath := ""
	var extracted int64
	for _, f := range archive.File {
		if !strings.HasPrefix(f.Name, "onnxruntime/capi/") || !strings.HasSuffix(f.Name, ".so") && !strings.Contains(f.Name, ".so.") {
			continue
		}
		name := filepath.Base(f.Name)
		if !safeName.MatchString(name) {
			return "", errors.New("unsafe shared library path in ONNX Runtime package")
		}
		if f.FileInfo().Mode()&os.ModeSymlink != 0 || f.FileInfo().IsDir() {
			return "", errors.New("unexpected link or directory in ONNX Runtime package")
		}
		if f.UncompressedSize64 > 100<<20 || extracted+int64(f.UncompressedSize64) > 500<<20 {
			return "", errors.New("ONNX Runtime package exceeds extraction limits")
		}
		src, e := f.Open()
		if e != nil {
			return "", e
		}
		dst, e := os.OpenFile(filepath.Join(stage, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if e != nil {
			src.Close()
			return "", e
		}
		written, e := io.Copy(dst, io.LimitReader(src, 100<<20+1))
		src.Close()
		dst.Close()
		if e != nil || written != int64(f.UncompressedSize64) {
			return "", errors.New("failed to extract ONNX Runtime shared library")
		}
		extracted += written
		if name == pkg.mainLib {
			mainPath = name
		}
	}
	if mainPath == "" {
		return "", errors.New("ONNX Runtime shared library is missing from verified package")
	}
	// The pinned wheel contains the versioned ELF object. Give the loader the
	// SONAME aliases it expects without trusting or following archive symlinks.
	for _, alias := range []string{"libonnxruntime.so", "libonnxruntime.so.1"} {
		if alias == mainPath {
			continue
		}
		if err := os.Link(filepath.Join(stage, mainPath), filepath.Join(stage, alias)); err != nil {
			return "", fmt.Errorf("create ONNX Runtime loader alias: %w", err)
		}
	}
	finalDir := filepath.Join(m.root, "runtimes", version, platform)
	if err := os.MkdirAll(filepath.Dir(finalDir), 0o750); err != nil {
		return "", err
	}
	if _, err := os.Stat(finalDir); err == nil {
		return "", errors.New("runtime directory exists but is not registered")
	}
	if err := os.Rename(stage, finalDir); err != nil {
		return "", err
	}
	path = filepath.Join(finalDir, mainPath)
	_, err = m.db.ExecContext(ctx, `INSERT OR REPLACE INTO local_model_runtimes(version,platform,source,path,sha256,size_bytes,installed_at) VALUES(?,?,?,?,?,?,?)`, version, platform, "pypi:onnxruntime", path, sum, extracted, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		_ = os.RemoveAll(finalDir)
		return "", err
	}
	return path, nil
}

func (m *Manager) Import(ctx context.Context, spec Spec, dir string) (Model, error) {
	if err := validateSpec(spec); err != nil {
		return Model{}, err
	}
	stage, err := os.MkdirTemp(m.root, ".import-")
	if err != nil {
		return Model{}, err
	}
	defer os.RemoveAll(stage)
	checks := map[string]string{}
	var size int64
	for _, a := range spec.Artifacts {
		if !isSafeArtifactPath(a.Name) {
			return Model{}, errors.New("unsafe artifact filename")
		}
		src := filepath.Join(dir, filepath.FromSlash(a.Name))
		rel, err := filepath.Rel(dir, src)
		if err != nil || strings.HasPrefix(rel, "..") {
			return Model{}, errors.New("artifact path escapes import directory")
		}
		st, err := os.Lstat(src)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 2<<30 {
			return Model{}, fmt.Errorf("import artifact %s must be a regular file within size limits", a.Name)
		}
		in, err := os.Open(src)
		if err != nil {
			return Model{}, err
		}
		dest := filepath.Join(stage, filepath.FromSlash(a.Name))
		if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
			in.Close()
			return Model{}, err
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			in.Close()
			return Model{}, err
		}
		h := sha256.New()
		n, e := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, 2<<30+1))
		in.Close()
		out.Close()
		if e != nil {
			return Model{}, e
		}
		if n > 2<<30 {
			return Model{}, errors.New("import artifacts exceed the total size limit")
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if a.SHA256 != "" && !strings.EqualFold(a.SHA256, sum) {
			return Model{}, fmt.Errorf("artifact %s checksum mismatch", a.Name)
		}
		checks[a.Name] = sum
		size += n
		if size > 3<<30 {
			return Model{}, errors.New("model import exceeds total size limit")
		}
	}
	final := filepath.Join(m.root, modelDirectoryName(spec.ID, spec.Version))
	if err := os.Rename(stage, final); err != nil {
		return Model{}, err
	}
	x := Model{Spec: spec, Path: final, SizeBytes: size, Checksums: checks, InstallStatus: "installed", CompatibilityStatus: "unchecked", InstalledAt: time.Now().UTC().Format(time.RFC3339Nano)}
	for _, a := range spec.Artifacts {
		lower := strings.ToLower(a.Name)
		if strings.HasSuffix(lower, ".onnx") {
			x.ModelPath = filepath.Join(final, filepath.FromSlash(a.Name))
		}
		if strings.HasSuffix(lower, ".safetensors") {
			x.ModelPath = filepath.Join(final, filepath.FromSlash(a.Name))
		}
		if strings.Contains(lower, "tokenizer") && strings.HasSuffix(lower, ".json") {
			x.TokenizerPath = filepath.Join(final, filepath.FromSlash(a.Name))
		}
	}
	if strings.EqualFold(spec.Adapter, "julia2") {
		pyExe, _ := decision.FindPythonExecutable("")
		if pyExe == "" {
			pyExe = "python3"
		}
		x.RuntimePath = pyExe
	} else if _, err := os.Stat(x.RuntimePath); err != nil {
		runtimePath, runtimeErr := m.ensureRuntime(ctx)
		if runtimeErr != nil {
			_ = os.RemoveAll(final)
			return Model{}, fmt.Errorf("install compatible ONNX Runtime: %w", runtimeErr)
		}
		x.RuntimePath = runtimePath
	}
	if m.validate != nil {
		if err := m.validate(ctx, x); err != nil {
			_ = os.RemoveAll(final)
			return Model{}, err
		}
		x.CompatibilityStatus = "compatible"
	}
	if err := m.save(ctx, x); err != nil {
		_ = os.RemoveAll(final)
		return Model{}, err
	}
	return x, nil
}

func (m *Manager) Activate(ctx context.Context, id, version string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeRequests > 0 {
		return errors.New("cannot switch model while inference is active")
	}
	x, err := m.get(ctx, id, version)
	if err != nil {
		return err
	}
	if x.CompatibilityStatus != "compatible" {
		return errors.New("model has not passed compatibility validation")
	}
	if m.onActivate != nil {
		if err := m.onActivate(ctx, x); err != nil {
			return err
		}
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE local_models SET active=0"); err == nil {
		_, err = tx.ExecContext(ctx, "UPDATE local_models SET active=1 WHERE id=? AND version=?", id, version)
	}
	if err != nil {
		tx.Rollback()
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	m.activeID = id
	m.activeVersion = version
	return nil
}
func (m *Manager) Deactivate(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeRequests > 0 {
		return errors.New("cannot deactivate model while inference is active")
	}
	if m.onDeactivate != nil {
		if err := m.onDeactivate(ctx); err != nil {
			return err
		}
	}
	if _, err := m.db.ExecContext(ctx, "UPDATE local_models SET active=0"); err != nil {
		return err
	}
	m.activeID = ""
	m.activeVersion = ""
	return nil
}
func (m *Manager) Acquire() (func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeID == "" {
		return func() {}, errors.New("no local model is active")
	}
	m.activeRequests++
	var once sync.Once
	return func() { once.Do(func() { m.mu.Lock(); m.activeRequests--; m.mu.Unlock() }) }, nil
}
func (m *Manager) Remove(ctx context.Context, id, version string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeID == id && m.activeVersion == version {
		return errors.New("cannot remove active model")
	}
	var path string
	if err := m.db.QueryRowContext(ctx, "SELECT path FROM local_models WHERE id=? AND version=?", id, version).Scan(&path); err != nil {
		return err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(m.root)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return errors.New("model path is outside managed model directory")
	}
	if err := os.RemoveAll(abs); err != nil {
		return err
	}
	_, err = m.db.ExecContext(ctx, "DELETE FROM local_models WHERE id=? AND version=?", id, version)
	return err
}

func (m *Manager) save(ctx context.Context, x Model) error {
	caps, _ := json.Marshal(x.Capabilities)
	checks, _ := json.Marshal(x.Checksums)
	_, err := m.db.ExecContext(ctx, `INSERT INTO local_models(id,name,version,revision,source,purpose,runtime,adapter,format,capabilities_json,path,model_path,runtime_path,tokenizer_path,size_bytes,context_window,checksums_json,license,install_status,compatibility_status,installed_at,active) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0)`, x.ID, x.Name, x.Version, x.Revision, x.Source, x.Purpose, x.Runtime, x.Adapter, x.Format, string(caps), x.Path, x.ModelPath, x.RuntimePath, x.TokenizerPath, x.SizeBytes, x.ContextWindow, string(checks), x.License, x.InstallStatus, x.CompatibilityStatus, x.InstalledAt)
	return err
}
func (m *Manager) get(ctx context.Context, id, version string) (Model, error) {
	xs, err := m.List(ctx)
	if err != nil {
		return Model{}, err
	}
	for _, x := range xs {
		if x.ID == id && x.Version == version {
			return x, nil
		}
	}
	return Model{}, sql.ErrNoRows
}
func validateSpec(s Spec) error {
	if !safeModelID.MatchString(s.ID) || !safeName.MatchString(s.Version) || len(s.Artifacts) == 0 {
		return errors.New("model ID, version, and artifacts are required")
	}
	for _, part := range strings.Split(s.ID, "/") {
		if part == "." || part == ".." || part == "" {
			return errors.New("invalid model repository ID")
		}
	}
	adapter := strings.ToLower(s.Adapter)
	if adapter == "" {
		adapter = "julia15"
	}
	hasModel, hasTokenizer := false, false
	for _, a := range s.Artifacts {
		if !isSafeArtifactPath(a.Name) {
			return errors.New("invalid artifact filename or path")
		}
		name := strings.ToLower(a.Name)
		if strings.HasSuffix(name, ".so") || strings.Contains(name, ".so.") || strings.HasSuffix(name, ".dll") || strings.HasSuffix(name, ".dylib") || strings.HasSuffix(name, ".sh") {
			return errors.New("native libraries and shell scripts are not model artifacts")
		}
		if strings.HasSuffix(name, ".py") && (adapter != "julia2" || !strings.HasPrefix(filepath.ToSlash(name), "runtime/")) {
			return errors.New("executable scripts are not model artifacts")
		}
		if strings.HasSuffix(name, ".onnx") || strings.HasSuffix(name, ".safetensors") {
			hasModel = true
		}
		if strings.Contains(name, "tokenizer") {
			hasTokenizer = true
		}
	}
	if !hasModel || !hasTokenizer {
		return errors.New("decision model requires model weights and tokenizer JSON")
	}
	return nil
}
func availableBytes(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}
