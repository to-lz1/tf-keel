package rewriter

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/example/tf-keel/internal/reason"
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

// writable reports why f must not be rewritten, or nil.
func (w *Workspace) writable(f *File) *reason.Reason {
	path := w.DisplayPath(f.Path)
	if f.symlink {
		return reason.New(reason.Symlink, "file is a symlink (%s)", path)
	}
	dir, err := realPath(filepath.Dir(f.Path))
	if err != nil {
		return reason.New(reason.PathUnresolvable, "cannot resolve %s: %s", path, err)
	}
	b := w.boundary
	if b.repo == "" {
		if !within(b.root, dir) {
			return reason.New(reason.OutsideRepository, "outside -dir and -dir is not in a git repository (%s)", path)
		}
		return nil
	}
	// The nearest work tree must be ours: this also rejects git submodules.
	repo, err := findRepo(dir)
	if err != nil {
		return reason.New(reason.PathUnresolvable, "cannot resolve %s: %s", path, err)
	}
	if repo != b.repo {
		return reason.New(reason.OutsideRepository, "outside the git repository of -dir (%s)", path)
	}
	return nil
}

// DisplayPath renders a file path for the report and diffs: relative to
// the git repository of -dir (as in the PR), or to -dir when there is no
// repository, regardless of how -dir was given. Paths outside that base
// are shown as given.
func (w *Workspace) DisplayPath(path string) string {
	dir, err := realPath(filepath.Dir(path))
	if err != nil {
		return filepath.ToSlash(path)
	}
	return w.displayReal(filepath.Join(dir, filepath.Base(path)), path)
}

// displayDir is DisplayPath for a directory.
func (w *Workspace) displayDir(dir string) string {
	real, err := realPath(dir)
	if err != nil {
		return filepath.ToSlash(dir)
	}
	return w.displayReal(real, dir)
}

func (w *Workspace) displayReal(real, given string) string {
	base := w.boundary.repo
	if base == "" {
		base = w.boundary.root
	}
	if base == "" || !within(base, real) {
		return filepath.ToSlash(given)
	}
	rel, err := filepath.Rel(base, real)
	if err != nil {
		return filepath.ToSlash(given)
	}
	return filepath.ToSlash(rel)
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
