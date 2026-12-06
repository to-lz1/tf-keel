package rewriter

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/example/tf-keel/internal/modules"
)

// errNonLocal marks module calls whose code lives under .terraform/modules
// (registry, git, ...). Rewriting that copy would be pointless.
var errNonLocal = errors.New("non-local module")

// moduleDir resolves a module call path to its local source directory.
//
// modules.json is cross-checked against the literal `source` of the calling
// module block, so a stale (or tampered) manifest cannot redirect writes to
// a directory the reviewed .tf code does not point at.
func (w *Workspace) moduleDir(key string) (string, error) {
	if r, ok := w.dirCache[key]; ok {
		return r.dir, r.err
	}
	dir, err := w.resolveModuleDir(key)
	w.dirCache[key] = dirResult{dir, err}
	return dir, err
}

type dirResult struct {
	dir string
	err error
}

func (w *Workspace) resolveModuleDir(key string) (string, error) {
	if key == "" {
		return w.Root, nil
	}
	addr := modules.Address(key)
	e, ok := w.manifest.Lookup(key)
	if !ok {
		return "", fmt.Errorf("%s not found in modules.json (re-run terraform init)", addr)
	}
	if !w.manifest.IsLocal(key) {
		return "", fmt.Errorf("%w %s (source %s)", errNonLocal, addr, e.Source)
	}
	parentDir, err := w.moduleDir(modules.Parent(key))
	if err != nil {
		return "", err
	}
	call, reason := w.uniqueBlock(parentDir, "module", modules.Name(key))
	if reason != "" {
		return "", fmt.Errorf("%s: %s", addr, reason)
	}
	src, ok := stringLiteral(call.block.Body().GetAttribute("source"))
	if !ok || filepath.Join(parentDir, filepath.FromSlash(src)) != e.Dir {
		return "", fmt.Errorf("modules.json is out of date for %s (re-run terraform init)", addr)
	}
	return e.Dir, nil
}

// callsFunc reports whether instances of a module call path execute the
// code being rewritten.
type callsFunc func(key string) (bool, error)

// callsDir matches module calls whose source directory is dir.
func (w *Workspace) callsDir(dir string) callsFunc {
	return func(key string) (bool, error) {
		d, err := w.moduleDir(key)
		if errors.Is(err, errNonLocal) {
			return false, nil
		}
		return d == dir, err
	}
}

// callsBlock matches instances of the module block `module "<name>"` in
// parentDir (which may itself be called several times).
func (w *Workspace) callsBlock(parentDir, name string) callsFunc {
	return func(key string) (bool, error) {
		if key == "" || modules.Name(key) != name {
			return false, nil
		}
		d, err := w.moduleDir(modules.Parent(key))
		if errors.Is(err, errNonLocal) {
			return false, nil
		}
		return d == parentDir, err
	}
}
