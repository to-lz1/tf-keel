package rewriter

import (
	"path/filepath"

	"github.com/example/tf-keel/internal/modules"
	"github.com/example/tf-keel/internal/reason"
)

// moduleDir resolves a module call path to its local source directory.
//
// modules.json is cross-checked against the literal `source` of the calling
// module block, so a stale (or tampered) manifest cannot redirect writes to
// a directory the reviewed .tf code does not point at. Module calls whose
// code lives under .terraform/modules (registry, git, ...) are reported as
// reason.ModuleNonLocal: rewriting that copy would be pointless.
func (w *Workspace) moduleDir(key string) (string, *reason.Reason) {
	if r, ok := w.dirCache[key]; ok {
		return r.dir, r.reason
	}
	dir, r := w.resolveModuleDir(key)
	w.dirCache[key] = dirResult{dir, r}
	return dir, r
}

type dirResult struct {
	dir    string
	reason *reason.Reason
}

func (w *Workspace) resolveModuleDir(key string) (string, *reason.Reason) {
	if key == "" {
		return w.Root, nil
	}
	addr := modules.Address(key)
	e, ok := w.manifest.Lookup(key)
	if !ok {
		return "", reason.New(reason.ModuleNotInManifest, "%s not found in modules.json (re-run terraform init)", addr)
	}
	if !w.manifest.IsLocal(key) {
		return "", reason.New(reason.ModuleNonLocal, "non-local module %s (source %s)", addr, e.Source)
	}
	parentDir, r := w.moduleDir(modules.Parent(key))
	if r != nil {
		return "", r
	}
	call, r := w.uniqueBlock(parentDir, "module", modules.Name(key))
	if r != nil {
		return "", reason.Wrap(r, "%s: ", addr)
	}
	src, ok := stringLiteral(call.block.Body().GetAttribute("source"))
	if !ok || filepath.Join(parentDir, filepath.FromSlash(src)) != e.Dir {
		return "", reason.New(reason.ModuleManifestStale, "modules.json is out of date for %s (re-run terraform init)", addr)
	}
	return e.Dir, nil
}

// callsFunc reports whether instances of a module call path execute the
// code being rewritten.
type callsFunc func(key string) (bool, *reason.Reason)

// callsDir matches module calls whose source directory is dir.
func (w *Workspace) callsDir(dir string) callsFunc {
	return func(key string) (bool, *reason.Reason) {
		d, r := w.moduleDir(key)
		if r != nil && r.Code == reason.ModuleNonLocal {
			return false, nil
		}
		return d == dir, r
	}
}

// callsBlock matches instances of the module block `module "<name>"` in
// parentDir (which may itself be called several times).
func (w *Workspace) callsBlock(parentDir, name string) callsFunc {
	return func(key string) (bool, *reason.Reason) {
		if key == "" || modules.Name(key) != name {
			return false, nil
		}
		d, r := w.moduleDir(modules.Parent(key))
		if r != nil && r.Code == reason.ModuleNonLocal {
			return false, nil
		}
		return d == parentDir, r
	}
}
