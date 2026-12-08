package hostfs

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Service performs typed host filesystem operations on already-authorized canonical
// paths. It never invokes a shell and anchors every mutation on the nearest existing
// ancestor directory via os.Root so symlinks cannot redirect a write outside it.
type Service struct{}

func NewService() *Service { return &Service{} }

// Entry is a single directory entry returned by List.
type Entry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size,omitempty"`
}

// FileInfo describes a single path returned by Stat.
type FileInfo struct {
	Path        string `json:"path"`
	IsDir       bool   `json:"is_dir"`
	IsSymlink   bool   `json:"is_symlink"`
	Size        int64  `json:"size"`
	Mode        string `json:"mode"`
	ModifiedUTC string `json:"modified_utc,omitempty"`
}

// nearestExistingDir walks up from p until it finds an existing directory.
func nearestExistingDir(p string) (string, error) {
	p = filepath.Clean(p)
	for {
		info, err := os.Stat(p)
		if err == nil {
			if info.IsDir() {
				return p, nil
			}
			parent := filepath.Dir(p)
			if parent == p {
				return "", fmt.Errorf("no directory ancestor for %s", p)
			}
			p = parent
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", fmt.Errorf("no existing ancestor for %s", p)
		}
		p = parent
	}
}

// withAnchored opens an os.Root anchored at the nearest existing ancestor of target's
// parent and invokes fn with the root and the target path relative to it.
func (s *Service) withAnchored(target string, fn func(root *os.Root, rel string) error) error {
	target = filepath.Clean(target)
	if target == "" || target == "." {
		return errors.New("target path is required")
	}
	anchor, err := nearestExistingDir(filepath.Dir(target))
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(anchor)
	if err != nil {
		return err
	}
	defer root.Close()
	rel, err := filepath.Rel(anchor, target)
	if err != nil {
		return err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("target %s is not inside anchor %s", target, anchor)
	}
	return fn(root, rel)
}

// Mkdir creates target as a directory, optionally creating missing parents.
func (s *Service) Mkdir(target string, parents bool) error {
	return s.withAnchored(target, func(root *os.Root, rel string) error {
		if parents {
			return root.MkdirAll(rel, 0o755)
		}
		return root.Mkdir(rel, 0o755)
	})
}

// WriteFile creates or replaces target with data, creating parent directories.
func (s *Service) WriteFile(target string, data []byte, appendMode bool) error {
	return s.withAnchored(target, func(root *os.Root, rel string) error {
		if dir := filepath.Dir(rel); dir != "." {
			if err := root.MkdirAll(dir, 0o750); err != nil {
				return err
			}
		}
		flags := os.O_CREATE | os.O_WRONLY
		if appendMode {
			flags |= os.O_APPEND
		} else {
			flags |= os.O_TRUNC
		}
		f, err := root.OpenFile(rel, flags, 0o640)
		if err != nil {
			return err
		}
		if _, err = f.Write(data); err != nil {
			_ = f.Close()
			return err
		}
		return f.Close()
	})
}

// Delete removes a file or, when recursive, a directory tree at target.
func (s *Service) Delete(target string, recursive bool) error {
	return s.withAnchored(target, func(root *os.Root, rel string) error {
		if rel == "." {
			return errors.New("refusing to remove the anchor directory")
		}
		if recursive {
			return root.RemoveAll(rel)
		}
		return root.Remove(rel)
	})
}

// Copy copies a regular file from src to dst, creating destination parents.
func (s *Service) Copy(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("only regular files can be copied")
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	return s.withAnchored(dst, func(root *os.Root, rel string) error {
		if dir := filepath.Dir(rel); dir != "." {
			if err := root.MkdirAll(dir, 0o750); err != nil {
				return err
			}
		}
		out, err := root.OpenFile(rel, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
		if err != nil {
			return err
		}
		if _, err = io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}

// Move copies src to dst and then removes src.
func (s *Service) Move(src, dst string) error {
	if err := s.Copy(src, dst); err != nil {
		return err
	}
	return s.Delete(src, false)
}

// List returns entries of an existing directory.
func (s *Service) List(target string) ([]Entry, error) {
	info, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("path is not a directory")
	}
	dirEntries, err := os.ReadDir(target)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(dirEntries))
	for _, e := range dirEntries {
		var size int64
		if !e.IsDir() {
			if fi, iErr := e.Info(); iErr == nil {
				size = fi.Size()
			}
		}
		out = append(out, Entry{Name: e.Name(), IsDir: e.IsDir(), Size: size})
	}
	return out, nil
}

// Stat returns metadata about an existing path.
func (s *Service) Stat(target string) (FileInfo, error) {
	linfo, err := os.Lstat(target)
	if err != nil {
		return FileInfo{}, err
	}
	info := linfo
	isSymlink := linfo.Mode()&os.ModeSymlink != 0
	if isSymlink {
		if resolved, rErr := os.Stat(target); rErr == nil {
			info = resolved
		}
	}
	fi := FileInfo{
		Path:      target,
		IsDir:     info.IsDir(),
		IsSymlink: isSymlink,
		Size:      info.Size(),
		Mode:      info.Mode().String(),
	}
	if !info.ModTime().IsZero() {
		fi.ModifiedUTC = info.ModTime().UTC().Format("2006-01-02T15:04:05Z")
	}
	return fi, nil
}
