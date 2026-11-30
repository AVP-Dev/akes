package modelmanager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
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
