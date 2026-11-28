package storage

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const BundleFormatVersion = 1

// BundleManifest describes the contents and SHA-256 checksums of a full AKES backup archive.
type BundleManifest struct {
	FormatVersion   int               `json:"format_version"`
	AppVersion      string            `json:"app_version"`
	CreatedAt       string            `json:"created_at"`
	IncludesConfig  bool              `json:"includes_config"`
	IncludesSecrets bool              `json:"includes_secrets"`
	Files           map[string]string `json:"files"` // archive relative path -> sha256 hex
}

// FullBackupOptions configures a full portable AKES backup bundle (.tar.gz).
type FullBackupOptions struct {
	DestPath       string
	DataDir        string
	AttachmentsDir string
	ArtifactsDir   string
	WorkspacesDir  string
	ConfigPath     string
	AppVersion     string
	IncludeSecrets bool
	Overwrite      bool
}

// FullRestoreOptions configures restoring a full AKES backup bundle into a target environment.
type FullRestoreOptions struct {
	BundlePath     string
	DBPath         string
	DataDir        string
	AttachmentsDir string
	ArtifactsDir   string
	WorkspacesDir  string
	ConfigPath     string
	OverwriteCfg   bool
}

// CreateFullBackup creates an atomic, checksum-verified .tar.gz backup containing SQLite,
// attachments, artifacts, active workspaces, and sanitized configuration.
func (s *Store) CreateFullBackup(ctx context.Context, opts FullBackupOptions) (BundleManifest, error) {
	if strings.TrimSpace(opts.DestPath) == "" {
		return BundleManifest{}, errors.New("destination path is required")
	}
	if !opts.Overwrite {
		if _, err := os.Stat(opts.DestPath); err == nil {
			return BundleManifest{}, fmt.Errorf("%w: %s", ErrBackupExists, opts.DestPath)
		}
	}
	if err := os.MkdirAll(filepath.Dir(opts.DestPath), 0o750); err != nil {
		return BundleManifest{}, err
	}

	stageDir, err := os.MkdirTemp("", "akes-backup-stage-*")
	if err != nil {
		return BundleManifest{}, err
	}
	defer os.RemoveAll(stageDir)

	dbStage := filepath.Join(stageDir, "akes.db")
	if err := s.BackupSnapshotWithOptions(ctx, dbStage, true); err != nil {
		return BundleManifest{}, err
	}

	manifest := BundleManifest{
		FormatVersion:   BundleFormatVersion,
		AppVersion:      opts.AppVersion,
		CreatedAt:       time.Now().UTC().Format(time.RFC3339Nano),
		IncludesSecrets: opts.IncludeSecrets,
		Files:           make(map[string]string),
	}

	type archiveEntry struct {
		relPath string
		srcPath string
		mode    int64
	}
	var entries []archiveEntry
	addFile := func(rel, src string, mode int64) error {
		sum, err := sha256File(src)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		manifest.Files[rel] = sum
		entries = append(entries, archiveEntry{relPath: rel, srcPath: src, mode: mode})
		return nil
	}

	if err := addFile("akes.db", dbStage, 0o600); err != nil {
		return BundleManifest{}, err
	}

	addDirTree := func(prefix, rootDir string) error {
		if rootDir == "" {
			return nil
		}
		if _, err := os.Stat(rootDir); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return walkErr
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			rel, rErr := filepath.Rel(rootDir, p)
			if rErr != nil {
				return rErr
			}
			return addFile(filepath.ToSlash(filepath.Join(prefix, rel)), p, 0o600)
		})
	}

	if err := addDirTree("attachments", opts.AttachmentsDir); err != nil {
		return BundleManifest{}, err
	}
	if err := addDirTree("artifacts", opts.ArtifactsDir); err != nil {
		return BundleManifest{}, err
	}
	if err := addDirTree("workspaces", opts.WorkspacesDir); err != nil {
		return BundleManifest{}, err
	}

	if opts.DataDir != "" {
		rtPath := filepath.Join(opts.DataDir, "akes.runtime.yaml")
		if _, err := os.Stat(rtPath); err == nil {
			if err := addFile("config/akes.runtime.yaml", rtPath, 0o600); err != nil {
				return BundleManifest{}, err
			}
		}
	}

	if opts.ConfigPath != "" {
		if rawCfg, err := os.ReadFile(opts.ConfigPath); err == nil {
			cfgStage := filepath.Join(stageDir, "akes.yaml")
			outBytes := rawCfg
			if !opts.IncludeSecrets {
				outBytes = stripSecretsFromYAML(rawCfg)
			}
			if wErr := os.WriteFile(cfgStage, outBytes, 0o600); wErr == nil {
				if err := addFile("config/akes.yaml", cfgStage, 0o600); err != nil {
					return BundleManifest{}, err
				}
				manifest.IncludesConfig = true
			}
		}
	}

	tmpBundle := opts.DestPath + ".tmp"
	_ = os.Remove(tmpBundle)
	outFile, err := os.OpenFile(tmpBundle, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return BundleManifest{}, err
	}
	gw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gw)

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		_ = tw.Close()
		_ = gw.Close()
		_ = outFile.Close()
		_ = os.Remove(tmpBundle)
		return BundleManifest{}, err
	}
	if err := writeTarBytes(tw, "manifest.json", manifestBytes, 0o600); err != nil {
		_ = tw.Close()
		_ = gw.Close()
		_ = outFile.Close()
		_ = os.Remove(tmpBundle)
		return BundleManifest{}, err
	}
	for _, ent := range entries {
		if err := writeTarFile(tw, ent.relPath, ent.srcPath, ent.mode); err != nil {
			_ = tw.Close()
			_ = gw.Close()
			_ = outFile.Close()
			_ = os.Remove(tmpBundle)
			return BundleManifest{}, err
		}
	}
	if err := tw.Close(); err != nil {
		_ = gw.Close()
		_ = outFile.Close()
		_ = os.Remove(tmpBundle)
		return BundleManifest{}, err
	}
	if err := gw.Close(); err != nil {
		_ = outFile.Close()
		_ = os.Remove(tmpBundle)
		return BundleManifest{}, err
	}
	if err := outFile.Sync(); err != nil {
		_ = outFile.Close()
		_ = os.Remove(tmpBundle)
		return BundleManifest{}, err
	}
	if err := outFile.Close(); err != nil {
		_ = os.Remove(tmpBundle)
		return BundleManifest{}, err
	}
	if err := os.Rename(tmpBundle, opts.DestPath); err != nil {
		_ = os.Remove(tmpBundle)
		return BundleManifest{}, err
	}
	return manifest, nil
}

// RestoreFullBackup verifies a .tar.gz backup bundle (manifest + SHA-256 + SQLite integrity)
// and restores database, attachments, artifacts, workspaces, and configuration.
func RestoreFullBackup(ctx context.Context, opts FullRestoreOptions) (BundleManifest, error) {
	f, err := os.Open(opts.BundlePath)
	if err != nil {
		return BundleManifest{}, err
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		return BundleManifest{}, fmt.Errorf("open gzip bundle: %w", err)
	}
	defer gr.Close()
	tr := tar.NewReader(gr)

	stageDir, err := os.MkdirTemp("", "akes-restore-stage-*")
	if err != nil {
		return BundleManifest{}, err
	}
	defer os.RemoveAll(stageDir)

	var manifest BundleManifest
	hasManifest := false
	extracted := make(map[string]string)

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return BundleManifest{}, fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		cleanRel := filepath.ToSlash(filepath.Clean(hdr.Name))
		if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
			return BundleManifest{}, fmt.Errorf("unsafe archive path %q", hdr.Name)
		}
		if cleanRel == "manifest.json" {
			b, rErr := io.ReadAll(io.LimitReader(tr, 2*1024*1024))
			if rErr != nil {
				return BundleManifest{}, rErr
			}
			if jErr := json.Unmarshal(b, &manifest); jErr != nil {
				return BundleManifest{}, fmt.Errorf("invalid manifest.json: %w", jErr)
			}
			hasManifest = true
			continue
		}
		dst := filepath.Join(stageDir, filepath.FromSlash(cleanRel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return BundleManifest{}, err
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return BundleManifest{}, err
		}
		h := sha256.New()
		if _, err := io.Copy(io.MultiWriter(out, h), tr); err != nil {
			_ = out.Close()
			return BundleManifest{}, err
		}
		if err := out.Close(); err != nil {
			return BundleManifest{}, err
		}
		extracted[cleanRel] = hex.EncodeToString(h.Sum(nil))
	}

	if !hasManifest {
		return BundleManifest{}, errors.New("backup bundle missing manifest.json")
	}
	if manifest.FormatVersion != BundleFormatVersion {
		return BundleManifest{}, fmt.Errorf("unsupported backup format_version %d", manifest.FormatVersion)
	}
	for rel, wantSum := range manifest.Files {
		gotSum, ok := extracted[rel]
		if !ok {
			return BundleManifest{}, fmt.Errorf("backup bundle missing expected file %s", rel)
		}
		if gotSum != wantSum {
			return BundleManifest{}, fmt.Errorf("checksum mismatch for %s", rel)
		}
	}

	stagedDB := filepath.Join(stageDir, "akes.db")
	checkStore, err := Open(stagedDB)
	if err != nil {
		return BundleManifest{}, fmt.Errorf("verify restored sqlite db: %w", err)
	}
	checkErr := checkStore.IntegrityCheck(ctx)
	_ = checkStore.Close()
	_ = os.Remove(stagedDB + "-wal")
	_ = os.Remove(stagedDB + "-shm")
	if checkErr != nil {
		return BundleManifest{}, fmt.Errorf("restored sqlite integrity check failed: %w", checkErr)
	}

	// Atomically install SQLite DB
	if err := os.MkdirAll(filepath.Dir(opts.DBPath), 0o750); err != nil {
		return BundleManifest{}, err
	}
	tmpDB := opts.DBPath + ".restore.tmp"
	if err := copyFileSync(stagedDB, tmpDB, 0o600); err != nil {
		return BundleManifest{}, err
	}
	_ = os.Remove(opts.DBPath + "-wal")
	_ = os.Remove(opts.DBPath + "-shm")
	if err := os.Rename(tmpDB, opts.DBPath); err != nil {
		_ = os.Remove(tmpDB)
		return BundleManifest{}, err
	}

	copyTree := func(stageSub, targetDir string) error {
		if targetDir == "" {
			return nil
		}
		srcRoot := filepath.Join(stageDir, stageSub)
		if _, err := os.Stat(srcRoot); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return filepath.WalkDir(srcRoot, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return walkErr
			}
			rel, rErr := filepath.Rel(srcRoot, p)
			if rErr != nil {
				return rErr
			}
			dst := filepath.Join(targetDir, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
				return err
			}
			return copyFileSync(p, dst, 0o600)
		})
	}

	if err := copyTree("attachments", opts.AttachmentsDir); err != nil {
		return BundleManifest{}, err
	}
	if err := copyTree("artifacts", opts.ArtifactsDir); err != nil {
		return BundleManifest{}, err
	}
	if err := copyTree("workspaces", opts.WorkspacesDir); err != nil {
		return BundleManifest{}, err
	}
	if opts.DataDir != "" {
		rtStage := filepath.Join(stageDir, "config", "akes.runtime.yaml")
		if _, err := os.Stat(rtStage); err == nil {
			_ = copyFileSync(rtStage, filepath.Join(opts.DataDir, "akes.runtime.yaml"), 0o600)
		}
	}
	if opts.ConfigPath != "" {
		cfgStage := filepath.Join(stageDir, "config", "akes.yaml")
		if _, err := os.Stat(cfgStage); err == nil {
			if _, stErr := os.Stat(opts.ConfigPath); errors.Is(stErr, os.ErrNotExist) || opts.OverwriteCfg {
				_ = os.MkdirAll(filepath.Dir(opts.ConfigPath), 0o750)
				_ = copyFileSync(cfgStage, opts.ConfigPath, 0o600)
			}
		}
	}
	return manifest, nil
}

func stripSecretsFromYAML(raw []byte) []byte {
	var m map[string]any
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return raw
	}
	clearKey := func(section string, keys ...string) {
		if sub, ok := m[section].(map[string]any); ok {
			for _, k := range keys {
				delete(sub, k)
			}
		}
	}
	clearKey("auth", "session_secret")
	clearKey("asr", "api_key")
	clearKey("github", "token")
	if llmSec, ok := m["llm"].(map[string]any); ok {
		for _, prof := range []string{"chat", "vision", "memory"} {
			if pMap, ok := llmSec[prof].(map[string]any); ok {
				delete(pMap, "api_key")
			}
		}
	}
	out, err := yaml.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeTarBytes(tw *tar.Writer, name string, data []byte, mode int64) error {
	hdr := &tar.Header{
		Name:    name,
		Mode:    mode,
		Size:    int64(len(data)),
		ModTime: time.Now().UTC(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

func writeTarFile(tw *tar.Writer, name, srcPath string, mode int64) error {
	info, err := os.Stat(srcPath)
	if err != nil {
		return err
	}
	hdr := &tar.Header{
		Name:    name,
		Mode:    mode,
		Size:    info.Size(),
		ModTime: info.ModTime().UTC(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(tw, f)
	return err
}

func copyFileSync(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
