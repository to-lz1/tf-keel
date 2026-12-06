package rewriter

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// writeBoundary limits where tf-keel may write. Module code can live
// outside -dir, but changes outside the git work tree of -dir would never
// reach the commit/PR and could touch other checkouts on the CI runner.
type writeBoundary struct {
	repo string // real path of the work tree containing -dir; "" if none
	root string // real path of -dir, the limit when there is no repository
}

func newWriteBoundary(dir string) (writeBoundary, error) {
	root, err := realPath(dir)
	if err != nil {
		return writeBoundary{}, err
	}
	repo, err := findRepo(root)
	if err != nil {
		return writeBoundary{}, err
	}
	return writeBoundary{repo: repo, root: root}, nil
}

// writable reports why f must not be rewritten, or "".
func (w *Workspace) writable(f *File) string {
	if f.symlink {
		return "file is a symlink (" + filepath.ToSlash(f.Path) + ")"
	}
	dir, err := realPath(filepath.Dir(f.Path))
	if err != nil {
		return "cannot resolve " + filepath.ToSlash(f.Path) + ": " + err.Error()
	}
	b := w.boundary
	if b.repo == "" {
		if !within(b.root, dir) {
			return "outside -dir and -dir is not in a git repository (" + filepath.ToSlash(f.Path) + ")"
		}
		return ""
	}
	// The nearest work tree must be ours: this also rejects git submodules.
	repo, err := findRepo(dir)
	if err != nil {
		return "cannot resolve " + filepath.ToSlash(f.Path) + ": " + err.Error()
	}
	if repo != b.repo {
		return "outside the git repository of -dir (" + filepath.ToSlash(f.Path) + ")"
	}
	return ""
}

func realPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// findRepo returns the nearest ancestor of dir (inclusive) containing a
// .git entry (a directory, or a file for worktrees and submodules).
func findRepo(dir string) (string, error) {
	for d := dir; ; d = filepath.Dir(d) {
		_, err := os.Lstat(filepath.Join(d, ".git"))
		if err == nil {
			return d, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("look for .git in %s: %w", d, err)
		}
		if filepath.Dir(d) == d {
			return "", nil
		}
	}
}

func within(base, p string) bool {
	rel, err := filepath.Rel(base, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
