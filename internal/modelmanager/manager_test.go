package modelmanager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/storage"
)

func TestImportActivationLeasesAndSafeRemoval(t *testing.T) {
	root := t.TempDir()
	store, err := storage.Open(filepath.Join(root, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager, err := New(store.DB(), filepath.Join(root, "models"), func(_ context.Context, m Model) error {
		for _, p := range []string{m.ModelPath, m.RuntimePath, m.TokenizerPath} {
			if _, err := os.Stat(p); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(root, "models", "runtimes", "1.23.2", runtimePlatform())
	if err := os.MkdirAll(runtimeDir, 0o750); err != nil {
		t.Fatal(err)
	}
	runtimePath := filepath.Join(runtimeDir, "libonnxruntime.so.1.23.2")
	if err := os.WriteFile(runtimePath, []byte("managed runtime"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO local_model_runtimes(version,platform,source,path,sha256,size_bytes,installed_at) VALUES('1.23.2',?,'test',?,'test',14,'now')`, runtimePlatform(), runtimePath); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "bundle")
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	names := []string{"model.onnx", "tokenizer.json"}
	artifacts := make([]Artifact, 0, len(names))
	for _, name := range names {
		content := []byte("test artifact: " + name)
		if err := os.WriteFile(filepath.Join(src, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		artifacts = append(artifacts, Artifact{Name: name, SHA256: hex.EncodeToString(sum[:])})
	}
	spec := Spec{ID: "local/test", Name: "Test Julia", Version: "1", Revision: "r1", Source: "local", Purpose: "decision", Runtime: "onnxruntime", Adapter: "julia15", Format: "onnx-int8", Artifacts: artifacts}
	model, err := manager.Import(context.Background(), spec, src)
	if err != nil {
		t.Fatal(err)
	}
	if model.CompatibilityStatus != "compatible" {
		t.Fatalf("expected compatible model, got %s", model.CompatibilityStatus)
	}
	if err := manager.Activate(context.Background(), model.ID, model.Version); err != nil {
		t.Fatal(err)
	}
	release, err := manager.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Activate(context.Background(), "other/model", "v1"); err == nil || !strings.Contains(err.Error(), "cannot switch model while inference is active") {
		t.Fatalf("expected cannot switch model while inference is active, got: %v", err)
	}
	if err := manager.Deactivate(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot deactivate model while inference is active") {
		t.Fatalf("expected cannot deactivate model while inference is active, got: %v", err)
	}
	if err := manager.Remove(context.Background(), model.ID, model.Version); err == nil {
		t.Fatal("active model removal should be rejected")
	}
	release()
	if err := manager.Deactivate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := manager.Remove(context.Background(), model.ID, model.Version); err != nil {
		t.Fatal(err)
	}
	items, err := manager.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("expected model deleted, got %d records", len(items))
	}
}

func runtimePlatform() string { return runtime.GOOS + "-" + runtime.GOARCH }

func TestValidateSpecRejectsTraversalAndRequiresArtifacts(t *testing.T) {
	if validateSpec(Spec{ID: "../outside", Version: "v1", Artifacts: []Artifact{{Name: "model.onnx"}}}) == nil {
		t.Fatal("path traversal ID should be rejected")
	}
	if validateSpec(Spec{ID: "owner/model", Version: "v1"}) == nil {
		t.Fatal("empty artifact set should be rejected")
	}
	if validateSpec(Spec{ID: "owner/model", Version: "v1", Artifacts: []Artifact{{Name: "../model.onnx"}}}) == nil {
		t.Fatal("invalid artifact filename should be rejected")
	}
}

func TestJulia2CatalogAndImport(t *testing.T) {
	root := t.TempDir()
	store, err := storage.Open(filepath.Join(root, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	manager, err := New(store.DB(), filepath.Join(root, "models"), nil)
	if err != nil {
		t.Fatal(err)
	}

	catalog := manager.Catalog()
	if len(catalog) < 2 {
		t.Fatalf("expected at least 2 catalog items, got %d", len(catalog))
	}

	// First item must be Julia 2 INT8 (recommended)
	if catalog[0].ID != "supersoniclabs/julia-2-int8" {
		t.Fatalf("expected catalog[0] to be Julia 2 INT8, got %q", catalog[0].ID)
	}
	if catalog[0].Adapter != "julia2" {
		t.Fatalf("expected adapter 'julia2', got %q", catalog[0].Adapter)
	}

	// Second item must be Julia 2 INT4
	if catalog[1].ID != "supersoniclabs/julia-2-int4" {
		t.Fatalf("expected catalog[1] to be Julia 2 INT4, got %q", catalog[1].ID)
	}

	// Validate catalog specs pass validateSpec
	for _, spec := range catalog {
		if err := validateSpec(spec); err != nil {
			t.Fatalf("catalog spec %s failed validation: %v", spec.ID, err)
		}
	}

	// Test importing Julia 2 bundle with nested paths
	src := filepath.Join(root, "julia2_bundle")
	if err := os.MkdirAll(filepath.Join(src, "trunk"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "tokenizer"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "int8"), 0755); err != nil {
		t.Fatal(err)
	}

	for _, rel := range []string{"config.json", "trunk/config.json", "tokenizer/tokenizer.json", "int8/model.safetensors"} {
		path := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.WriteFile(path, []byte("data for "+rel), 0644); err != nil {
			t.Fatal(err)
		}
	}

	importSpec := Spec{
		ID:      "supersoniclabs/julia-2-int8",
		Name:    "Julia 2 INT8",
		Version: "test-v1",
		Adapter: "julia2",
		Format:  "safetensors-int8",
		Artifacts: []Artifact{
			{Name: "config.json"},
			{Name: "trunk/config.json"},
			{Name: "tokenizer/tokenizer.json"},
			{Name: "int8/model.safetensors"},
		},
	}

	model, err := manager.Import(context.Background(), importSpec, src)
	if err != nil {
		t.Fatalf("Import failed: %v", err)
	}
	if model.RuntimePath != "python3" {
		t.Fatalf("expected runtime_path 'python3', got %q", model.RuntimePath)
	}
	if !strings.HasSuffix(model.ModelPath, "model.safetensors") {
		t.Fatalf("expected model_path to end with model.safetensors, got %q", model.ModelPath)
	}
}

func TestAsyncInstallProgressAndCancel(t *testing.T) {
	root := t.TempDir()
	store, err := storage.Open(filepath.Join(root, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	manager, err := New(store.DB(), filepath.Join(root, "models"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Shutdown(context.Background()) }()

	if active := manager.ActiveDownloads(); len(active) != 0 {
		t.Fatalf("expected no active downloads initially, got %d", len(active))
	}

	// Verify invalid spec fails synchronously on StartInstallAsync
	if err := manager.StartInstallAsync(Spec{ID: "../bad", Version: "1"}, nil); err == nil {
		t.Fatal("expected invalid spec to be rejected")
	}

	// Verify DownloadProgress fields for nonexistent key are zeroed
	p := manager.DownloadStatus("nonexistent", "v1")
	if p.Status != "" {
		t.Fatalf("expected empty status for nonexistent download, got %q", p.Status)
	}
}
