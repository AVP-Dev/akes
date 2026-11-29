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
	DestPath        string
	DataDir         string
	AttachmentsDir  string
	RepositoriesDir string
	ArtifactsDir    string
	WorkspacesDir   string
	ConfigPath      string
	AppVersion      string
	IncludeSecrets  bool
	Overwrite       bool
}

// FullRestoreOptions configures restoring a full AKES backup bundle into a target environment.
type FullRestoreOptions struct {
	BundlePath      string
	DBPath          string
	DataDir         string
	AttachmentsDir  string
	RepositoriesDir string
	ArtifactsDir    string
	WorkspacesDir   string
	ConfigPath      string
	OverwriteCfg    bool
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
	if err := s.backupSnapshot(ctx, dbStage, true, opts.IncludeSecrets); err != nil {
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
	if err := addDirTree("repositories", opts.RepositoriesDir); err != nil {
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

// testRestoreCommitHook is an internal hook for unit tests to simulate a failure mid-commit.
var testRestoreCommitHook func(targetPath string) error

type restoreJournalEntry struct {
	TargetPath string `json:"target_path"`
	BackupPath string `json:"backup_path"`
	NewPath    string `json:"new_path"`
	HadOrig    bool   `json:"had_orig"`
}

type restoreJournal struct {
	Phase   string                `json:"phase"` // "committing" or "committed"
	Entries []restoreJournalEntry `json:"entries"`
}

func restoreJournalPath(dbPath string) string {
	return dbPath + ".restore-journal.json"
}

func writeRestoreJournal(path string, j restoreJournal) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// RecoverInterruptedRestore recovers from a crash (e.g. SIGKILL/power loss) that occurred
// during the commit phase of RestoreFullBackup. If the journal is in "committing" phase,
// it rolls back any partially applied replacements to their pre-restore backups.
// If the journal is in "committed" phase, it finishes cleaning up backup artifacts.
func RecoverInterruptedRestore(dbPath string) error {
	if strings.TrimSpace(dbPath) == "" {
		return nil
	}
	jPath := restoreJournalPath(dbPath)
	raw, err := os.ReadFile(jPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read restore journal: %w", err)
	}
	var j restoreJournal
	if err := json.Unmarshal(raw, &j); err != nil {
		return fmt.Errorf("parse restore journal: %w", err)
	}
	switch j.Phase {
	case "committing":
		for i := len(j.Entries) - 1; i >= 0; i-- {
			e := j.Entries[i]
			if e.HadOrig && e.BackupPath != "" {
				if _, stErr := os.Lstat(e.BackupPath); stErr == nil {
					_ = os.RemoveAll(e.TargetPath)
					if rErr := os.Rename(e.BackupPath, e.TargetPath); rErr != nil {
						return fmt.Errorf("recover backup %s -> %s: %w", e.BackupPath, e.TargetPath, rErr)
					}
				}
			} else if !e.HadOrig && e.NewPath != "" {
				if _, stErr := os.Lstat(e.NewPath); errors.Is(stErr, os.ErrNotExist) {
					_ = os.RemoveAll(e.TargetPath)
				}
			}
			if e.NewPath != "" {
				_ = os.RemoveAll(e.NewPath)
			}
		}
	case "committed":
		for _, e := range j.Entries {
			if e.BackupPath != "" {
				_ = os.RemoveAll(e.BackupPath)
			}
		}
	}
	return os.Remove(jPath)
}

// RestoreFullBackup verifies a .tar.gz backup bundle (manifest + SHA-256 + SQLite integrity)
// and restores database, attachments, artifacts, workspaces, and configuration.
func RestoreFullBackup(ctx context.Context, opts FullRestoreOptions) (BundleManifest, error) {
	if err := RecoverInterruptedRestore(opts.DBPath); err != nil {
		return BundleManifest{}, fmt.Errorf("recover interrupted restore: %w", err)
	}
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

	// Stage all target replacements on their destination filesystems before mutating any live state.
	type swapOp struct {
		newPath    string
		targetPath string
		isDir      bool
		removeSide bool // remove SQLite -wal/-shm sidecars
	}
	var ops []swapOp
	var stagedCleanups []string
	cleanupStaged := func() {
		for _, p := range stagedCleanups {
			_ = os.RemoveAll(p)
		}
	}

	stageFile := func(src, target string, removeSide bool) error {
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return err
		}
		tmpPath := fmt.Sprintf("%s.restore.new.%d", target, time.Now().UnixNano())
		if err := copyFileSync(src, tmpPath, 0o600); err != nil {
			_ = os.Remove(tmpPath)
			return err
		}
		stagedCleanups = append(stagedCleanups, tmpPath)
		ops = append(ops, swapOp{
			newPath:    tmpPath,
			targetPath: target,
			isDir:      false,
			removeSide: removeSide,
		})
		return nil
	}

	stageTree := func(stageSub, targetDir string) error {
		if targetDir == "" {
			return nil
		}
		srcRoot := filepath.Join(stageDir, stageSub)
		if _, err := os.Stat(srcRoot); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		parentDir := filepath.Dir(targetDir)
		if err := os.MkdirAll(parentDir, 0o750); err != nil {
			return err
		}
		newDir, err := os.MkdirTemp(parentDir, filepath.Base(targetDir)+".restore.new-*")
		if err != nil {
			return err
		}
		if err := os.Chmod(newDir, 0o750); err != nil {
			_ = os.RemoveAll(newDir)
			return err
		}
		stagedCleanups = append(stagedCleanups, newDir)

		if err := filepath.WalkDir(srcRoot, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return walkErr
			}
			rel, rErr := filepath.Rel(srcRoot, p)
			if rErr != nil {
				return rErr
			}
			dst := filepath.Join(newDir, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
				return err
			}
			return copyFileSync(p, dst, 0o600)
		}); err != nil {
			return err
		}

		ops = append(ops, swapOp{
			newPath:    newDir,
			targetPath: targetDir,
			isDir:      true,
		})
		return nil
	}

	if err := stageFile(stagedDB, opts.DBPath, true); err != nil {
		cleanupStaged()
		return BundleManifest{}, err
	}
	if err := stageTree("attachments", opts.AttachmentsDir); err != nil {
		cleanupStaged()
		return BundleManifest{}, err
	}
	if err := stageTree("repositories", opts.RepositoriesDir); err != nil {
		cleanupStaged()
		return BundleManifest{}, err
	}
	if err := stageTree("artifacts", opts.ArtifactsDir); err != nil {
		cleanupStaged()
		return BundleManifest{}, err
	}
	if err := stageTree("workspaces", opts.WorkspacesDir); err != nil {
		cleanupStaged()
		return BundleManifest{}, err
	}
	if opts.DataDir != "" {
		rtStage := filepath.Join(stageDir, "config", "akes.runtime.yaml")
		if _, err := os.Stat(rtStage); err == nil {
			if err := stageFile(rtStage, filepath.Join(opts.DataDir, "akes.runtime.yaml"), false); err != nil {
				cleanupStaged()
				return BundleManifest{}, err
			}
		}
	}
	if opts.ConfigPath != "" {
		cfgStage := filepath.Join(stageDir, "config", "akes.yaml")
		if _, err := os.Stat(cfgStage); err == nil {
			if _, stErr := os.Stat(opts.ConfigPath); errors.Is(stErr, os.ErrNotExist) || opts.OverwriteCfg {
				if err := stageFile(cfgStage, opts.ConfigPath, false); err != nil {
					cleanupStaged()
					return BundleManifest{}, err
				}
			}
		}
	}

	// Commit phase with crash-safe journal and transactional rollback on any failure.
	nowNano := time.Now().UnixNano()
	journal := restoreJournal{
		Phase:   "committing",
		Entries: make([]restoreJournalEntry, 0, len(ops)),
	}
	for i, op := range ops {
		_, lerr := os.Lstat(op.targetPath)
		hadOrig := lerr == nil
		bakPath := ""
		if hadOrig {
			bakPath = fmt.Sprintf("%s.restore.bak.%d.%d", op.targetPath, nowNano, i)
		}
		journal.Entries = append(journal.Entries, restoreJournalEntry{
			TargetPath: op.targetPath,
			BackupPath: bakPath,
			NewPath:    op.newPath,
			HadOrig:    hadOrig,
		})
	}
	jPath := restoreJournalPath(opts.DBPath)
	if err := writeRestoreJournal(jPath, journal); err != nil {
		cleanupStaged()
		return BundleManifest{}, fmt.Errorf("write restore journal: %w", err)
	}

	type rollbackEntry struct {
		targetPath string
		backupPath string
		hadOrig    bool
	}
	var applied []rollbackEntry
	rollbackAll := func() {
		for i := len(applied) - 1; i >= 0; i-- {
			e := applied[i]
			_ = os.RemoveAll(e.targetPath)
			if e.hadOrig {
				_ = os.Rename(e.backupPath, e.targetPath)
			}
		}
		cleanupStaged()
		_ = os.Remove(jPath)
	}

	var backupsToDelete []string
	for i, op := range ops {
		jEntry := journal.Entries[i]
		var entry rollbackEntry
		entry.targetPath = op.targetPath
		if jEntry.HadOrig {
			if err := os.Rename(op.targetPath, jEntry.BackupPath); err != nil {
				rollbackAll()
				return BundleManifest{}, fmt.Errorf("backup existing %s before restore: %w", op.targetPath, err)
			}
			entry.backupPath = jEntry.BackupPath
			entry.hadOrig = true
			backupsToDelete = append(backupsToDelete, jEntry.BackupPath)
		}
		if op.removeSide {
			_ = os.Remove(op.targetPath + "-wal")
			_ = os.Remove(op.targetPath + "-shm")
		}
		var renameErr error
		if testRestoreCommitHook != nil {
			renameErr = testRestoreCommitHook(op.targetPath)
		}
		if renameErr == nil {
			renameErr = os.Rename(op.newPath, op.targetPath)
		}
		if renameErr != nil {
			// Restore current entry if we moved its original aside, then rollback all prior entries.
			if entry.hadOrig {
				_ = os.Rename(entry.backupPath, entry.targetPath)
			}
			rollbackAll()
			return BundleManifest{}, fmt.Errorf("install restored %s: %w", op.targetPath, renameErr)
		}
		applied = append(applied, entry)
	}

	journal.Phase = "committed"
	_ = writeRestoreJournal(jPath, journal)
	for _, bak := range backupsToDelete {
		_ = os.RemoveAll(bak)
	}
	_ = os.Remove(jPath)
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
