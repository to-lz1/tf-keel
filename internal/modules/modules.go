// Package modules reads .terraform/modules/modules.json, written by
// `terraform init`, to map module call paths to their source directories.
package modules

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Entry is one installed module call. Key is the module call path without
// instance keys ("a.b"); the root module has Key "".
type Entry struct {
	Key    string `json:"Key"`
	Source string `json:"Source"`
	Dir    string `json:"Dir"` // cleaned, joined with the root module directory
}

// Manifest is the parsed modules.json of one root module.
type Manifest struct {
	entries map[string]Entry
}

// Path returns the location of modules.json for the root module in dir,
// honoring TF_DATA_DIR the way Terraform does (relative to the root module).
func Path(dir string) string {
	data := os.Getenv("TF_DATA_DIR")
	if data == "" {
		data = ".terraform"
	}
	if !filepath.IsAbs(data) {
		data = filepath.Join(dir, data)
	}
	return filepath.Join(data, "modules", "modules.json")
}

// Load reads the manifest for the root module in dir. It returns (nil, nil)
// if the manifest does not exist, i.e. `terraform init` has not been run.
func Load(dir string) (*Manifest, error) {
	path := Path(dir)
	src, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var raw struct {
		Modules []Entry `json:"Modules"`
	}
	if err := json.Unmarshal(src, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	m := &Manifest{entries: make(map[string]Entry, len(raw.Modules))}
	for _, e := range raw.Modules {
		e.Dir = filepath.FromSlash(e.Dir)
		if !filepath.IsAbs(e.Dir) {
			e.Dir = filepath.Join(dir, e.Dir)
		}
		e.Dir = filepath.Clean(e.Dir)
		m.entries[e.Key] = e
	}
	return m, nil
}

// Lookup returns the entry for a module call path.
func (m *Manifest) Lookup(key string) (Entry, bool) {
	e, ok := m.entries[key]
	return e, ok
}

// Keys returns every module call path except the root, sorted.
func (m *Manifest) Keys() []string {
	keys := make([]string, 0, len(m.entries))
	for k := range m.entries {
		if k != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// IsLocal reports whether a module call and all of its ancestors use local
// path sources. A local path inside a registry/git module refers to a copy
// under .terraform/modules, so it is not local.
func (m *Manifest) IsLocal(key string) bool {
	for k := key; k != ""; k = Parent(k) {
		e, ok := m.entries[k]
		if !ok || !isLocalSource(e.Source) {
			return false
		}
	}
	return true
}

func isLocalSource(s string) bool {
	return strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../")
}

// Parent returns the calling module's path ("a.b" -> "a", "a" -> "").
func Parent(key string) string {
	if i := strings.LastIndexByte(key, '.'); i >= 0 {
		return key[:i]
	}
	return ""
}

// Name returns the module call name ("a.b" -> "b").
func Name(key string) string {
	return key[strings.LastIndexByte(key, '.')+1:]
}

// Address renders a module call path as a module address ("a.b" -> "module.a.module.b").
func Address(key string) string {
	return "module." + strings.ReplaceAll(key, ".", ".module.")
}
