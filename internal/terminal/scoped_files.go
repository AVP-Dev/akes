package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// executeScopedFileCommand runs a small set of approved file operations using os.Root.
// It avoids a shell and keeps each filesystem operation anchored below an approved root.
func executeScopedFileCommand(ctx context.Context, cmd string, args []string, roots []string, workDir string) (string, int, error) {
	paths, err := extractResourcePaths(cmd, args)
	if err != nil {
		return err.Error(), 2, err
	}
	if !pathsWithinRoots(paths, roots, workDir) {
		err := errors.New("one or more paths are outside the approved resource roots or traverse a symlink")
		return err.Error(), 2, err
	}
	if err := ctx.Err(); err != nil {
		return err.Error(), -1, err
	}
	recursive := false
	force := false
	noCreate := false
	for _, arg := range args {
		if arg == "-p" || arg == "--parents" || arg == "-r" || arg == "-R" {
			recursive = true
		}
		if strings.Contains(arg, "f") && strings.HasPrefix(arg, "-") {
			force = true
		}
		if arg == "-c" || arg == "--no-create" {
			noCreate = true
		}
	}
	var output []string
	if cmd == "cp" || cmd == "mv" {
		return executeScopedPair(ctx, cmd, paths, roots, workDir)
	}
	for _, raw := range paths {
		if err := ctx.Err(); err != nil {
			return strings.Join(output, "\n"), -1, err
		}
		root, rel, err := openScopedTarget(raw, cmd, roots, workDir)
		if err != nil {
			return strings.Join(output, "\n"), 2, err
		}
		func() {
			defer root.Close()
			switch cmd {
			case "mkdir":
				if recursive {
					err = root.MkdirAll(rel, 0o755)
				} else {
					err = root.Mkdir(rel, 0o755)
				}
			case "touch":
				if noCreate {
					_, err = root.Stat(rel)
					if errors.Is(err, os.ErrNotExist) {
						err = nil
					}
					break
				}
				var f *os.File
				f, err = root.OpenFile(rel, os.O_CREATE|os.O_WRONLY, 0o666)
				if err == nil {
					err = f.Close()
				}
			case "rm":
				if rel == "." {
					err = errors.New("a permission root itself cannot be removed")
				} else if recursive {
					err = root.RemoveAll(rel)
				} else {
					err = root.Remove(rel)
				}
			case "rmdir":
				if rel == "." {
					err = errors.New("a permission root itself cannot be removed")
				} else {
					err = root.Remove(rel)
				}
			default:
				err = fmt.Errorf("unsupported scoped file command %q", cmd)
			}
		}()
		if err != nil {
			if cmd == "rm" && force && errors.Is(err, os.ErrNotExist) {
				err = nil
			}
			if err != nil {
				if msg, ok := humanizeScopedFSExecError(cmd, raw, err); ok {
					if len(output) > 0 {
						return strings.Join(output, "\n") + "\n" + msg, 1, errors.New(msg)
					}
					return msg, 1, errors.New(msg)
				}
				return strings.Join(output, "\n"), 1, err
			}
		}
		output = append(output, cmd+" completed: "+raw)
	}
	return strings.Join(output, "\n"), 0, nil
}

func openScopedTarget(raw, cmd string, roots []string, workDir string) (*os.Root, string, error) {
	abs := raw
	if !filepath.IsAbs(abs) {
		base := workDir
		if base == "" {
			base, _ = os.Getwd()
		}
		abs = filepath.Join(base, raw)
	}
	abs = filepath.Clean(abs)
	for _, approvedRoot := range roots {
		if !pathWithinRoots(abs, []string{approvedRoot}) {
			continue
		}
		rel, err := filepath.Rel(approvedRoot, abs)
		if err != nil {
			continue
		}
		root, openErr := openRootNoFollow(approvedRoot)
		if openErr == nil {
			if rel == "." && cmd != "mkdir" && cmd != "touch" {
				_ = root.Close()
				return nil, "", errors.New("operation on the permission root itself is not allowed")
			}
			return root, rel, nil
		}
		// A mkdir grant may authorize creation of its not-yet-existing exact root.
		if cmd == "mkdir" && rel == "." && errors.Is(openErr, os.ErrNotExist) {
			parent, parentErr := openRootNoFollow(filepath.Dir(approvedRoot))
			if parentErr == nil {
				return parent, filepath.Base(approvedRoot), nil
			}
		}
		return nil, "", openErr
	}
	return nil, "", errors.New("path is outside the approved resource roots")
}

func openRootNoFollow(abs string) (*os.Root, error) {
	if !filepath.IsAbs(abs) {
		return nil, errors.New("root path is not absolute")
	}
	volume := filepath.VolumeName(abs)
	base := volume + string(os.PathSeparator)
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	current := base
	rest := strings.TrimPrefix(filepath.Clean(abs), base)
	for _, component := range strings.Split(rest, string(os.PathSeparator)) {
		if component == "" || component == "." {
			continue
		}
		next, openErr := root.OpenRoot(component)
		_ = root.Close()
		if openErr != nil {
			return nil, openErr
		}
		current = filepath.Join(current, component)
		pathInfo, pathErr := os.Lstat(current)
		rootInfo, rootErr := next.Stat(".")
		if pathErr != nil || rootErr != nil || pathInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(pathInfo, rootInfo) {
			_ = next.Close()
			return nil, errors.New("resource root changed or contains a symlink while opening")
		}
		root = next
	}
	return root, nil
}

func executeScopedPair(ctx context.Context, cmd string, paths, roots []string, workDir string) (string, int, error) {
	if len(paths) != 2 {
		return "", 2, errors.New("scoped cp/mv support exactly one source and one destination")
	}
	srcRoot, srcRel, err := openScopedTarget(paths[0], cmd, roots, workDir)
	if err != nil {
		return "", 2, err
	}
	defer srcRoot.Close()
	dstRoot, dstRel, err := openScopedTarget(paths[1], cmd, roots, workDir)
	if err != nil {
		return "", 2, err
	}
	defer dstRoot.Close()
	srcInfo, err := srcRoot.Lstat(srcRel)
	if err != nil {
		return "", 1, err
	}
	if srcInfo.Mode()&os.ModeSymlink != 0 || !srcInfo.Mode().IsRegular() {
		return "", 2, errors.New("scoped cp/mv only support regular files")
	}
	if dstInfo, statErr := dstRoot.Stat(dstRel); statErr == nil && dstInfo.IsDir() {
		dstRel = filepath.Join(dstRel, filepath.Base(srcRel))
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return "", 1, statErr
	}
	if cmd == "mv" {
		if srcRoot.Name() != dstRoot.Name() {
			return "", 2, errors.New("scoped mv across separate resource roots is not allowed")
		}
		if err := srcRoot.Rename(srcRel, dstRel); err != nil {
			return "", 1, err
		}
		return "mv completed: " + paths[0] + " -> " + paths[1], 0, nil
	}
	if err := ctx.Err(); err != nil {
		return "", -1, err
	}
	in, err := srcRoot.Open(srcRel)
	if err != nil {
		return "", 1, err
	}
	defer in.Close()
	out, err := dstRoot.OpenFile(dstRel, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o666)
	if err != nil {
		return "", 1, err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return "", 1, copyErr
	}
	if closeErr != nil {
		return "", 1, closeErr
	}
	return "cp completed: " + paths[0] + " -> " + paths[1], 0, nil
}
