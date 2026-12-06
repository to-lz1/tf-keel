// Package rewriter locates resource blocks in .tf files and rewrites
// drifted literal attributes in place using hclwrite.
package rewriter

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"

	"github.com/example/tf-keel/internal/ctyconv"
	"github.com/example/tf-keel/internal/modules"
	"github.com/example/tf-keel/internal/plan"
	"github.com/example/tf-keel/internal/report"
)

// File is a parsed .tf file held in memory until Save.
type File struct {
	Path     string
	Mode     fs.FileMode
	Original []byte
	AST      *hclwrite.File
	dirty    bool
	symlink  bool // read for analysis only; Save would replace the link
}

// Workspace is the set of *.tf files of the root module directory and of
// every local module directory listed in modules.json.
type Workspace struct {
	Root  string
	Files []*File

	byDir      map[string][]*File
	boundary   writeBoundary
	manifest   *modules.Manifest // nil if modules.json does not exist
	instances  []plan.Instance
	incomplete bool
	warnings   []string
	addedArgs  map[addedArg]bool
}

type blockRef struct {
	file  *File
	block *hclwrite.Block
}

// Load parses every *.tf file directly under dir (no recursion), plus those
// of local modules recorded in .terraform/modules/modules.json if present.
// A syntax error in any file aborts, since rewriting a directory we cannot
// fully understand is unsafe.
func Load(dir string) (*Workspace, error) {
	ws := &Workspace{Root: filepath.Clean(dir), byDir: map[string][]*File{}, addedArgs: map[addedArg]bool{}}
	if err := ws.loadDir(ws.Root); err != nil {
		return nil, err
	}
	b, err := newWriteBoundary(ws.Root)
	if err != nil {
		return nil, err
	}
	ws.boundary = b
	m, err := modules.Load(ws.Root)
	if err != nil {
		return nil, err
	}
	ws.manifest = m
	if m != nil {
		for _, key := range m.Keys() {
			if !m.IsLocal(key) {
				continue
			}
			e, _ := m.Lookup(key)
			if err := ws.loadDir(e.Dir); err != nil {
				return nil, err
			}
		}
	}
	return ws, nil
}

func (w *Workspace) loadDir(dir string) error {
	if _, ok := w.byDir[dir]; ok {
		return nil
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*.tf"))
	if err != nil {
		return fmt.Errorf("scan %s: %w", dir, err)
	}
	sort.Strings(paths)

	files := []*File{}
	for _, p := range paths {
		linfo, err := os.Lstat(p)
		if err != nil {
			return fmt.Errorf("stat %s: %w", p, err)
		}
		info, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("stat %s: %w", p, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
		f, diags := hclwrite.ParseConfig(src, p, hcl.InitialPos)
		if diags.HasErrors() {
			return fmt.Errorf("parse %s: %s", p, diags.Error())
		}
		files = append(files, &File{
			Path: p, Mode: info.Mode().Perm(), Original: src, AST: f,
			symlink: linfo.Mode()&fs.ModeSymlink != 0,
		})
	}
	w.byDir[dir] = files
	w.Files = append(w.Files, files...)
	return nil
}

// RootFiles returns the .tf files of the root module directory.
func (w *Workspace) RootFiles() []*File {
	return w.byDir[w.Root]
}

// Warnings returns notices collected by Apply that do not belong to a
// single drift, e.g. a missing modules.json.
func (w *Workspace) Warnings() []string {
	return w.warnings
}

// Apply rewrites the in-memory ASTs for every drift it can safely fix and
// returns one Result per drifted attribute.
func (w *Workspace) Apply(p *plan.Plan) []report.Result {
	w.instances = p.Instances()
	w.incomplete = p.Incomplete()

	var results []report.Result
	moduleSkipped := false
	for _, rd := range p.Drifts() {
		if rd.ModuleKey != "" && w.manifest == nil {
			moduleSkipped = true
		}
		results = append(results, w.applyResource(rd)...)
	}
	if moduleSkipped {
		w.warnings = append(w.warnings, fmt.Sprintf(
			"`%s` not found, so resources inside modules were skipped. Run `terraform init` before tf-keel.",
			filepath.ToSlash(modules.Path(w.Root))))
	}
	return results
}

func (w *Workspace) applyResource(rd plan.ResourceDrift) []report.Result {
	skipAll := func(reason string) []report.Result {
		out := make([]report.Result, 0, len(rd.Attrs))
		for _, ad := range rd.Attrs {
			if !ad.Unknown { // computed values are not drift
				out = append(out, newResult(rd, ad, "", report.Skipped, reason))
			}
		}
		return out
	}

	if rd.HasIndex {
		return skipAll("count/for_each resource")
	}
	dir := w.Root
	if rd.ModuleKey != "" {
		if w.manifest == nil {
			return skipAll("resource inside module (" + rd.ModuleAddress + "): modules.json not found")
		}
		d, err := w.moduleDir(rd.ModuleKey)
		if err != nil {
			return skipAll(err.Error())
		}
		dir = d
	}

	ref, reason := w.uniqueBlock(dir, "resource", rd.Type, rd.Name)
	if reason != "" {
		return skipAll(reason)
	}
	if rd.ModuleKey == "" {
		if reason := w.writable(ref.file); reason != "" {
			return skipAll(reason)
		}
	}
	body := ref.block.Body()
	if body.GetAttribute("for_each") != nil {
		return skipAll("for_each resource")
	}
	if body.GetAttribute("count") != nil {
		return skipAll("count resource")
	}

	var out []report.Result
	for _, top := range rd.Attrs {
		for _, it := range expand(body, top) {
			if it.reason != "" {
				out = append(out, newResult(rd, it.ad, ref.file.Path, report.Skipped, it.reason))
				continue
			}
			fx := fix{file: ref.file}
			if rd.ModuleKey == "" {
				fx.status, fx.reason = applyAttr(it.body, it.ad)
			} else {
				fx = w.applyModuleAttr(dir, rd, ref.file, it.body, it.ad)
			}
			if fx.status == report.Fixed {
				fx.file.dirty = true
			}
			r := newResult(rd, it.ad, fx.file.Path, fx.status, fx.reason)
			r.Via = fx.via
			out = append(out, r)
		}
	}
	return out
}

// applyAttr rewrites a single attribute to its "before" (actual) value if
// every safety condition holds.
func applyAttr(body *hclwrite.Body, ad plan.AttrDrift) (report.Status, string) {
	attr, reason := lookupAttr(body, ad)
	if reason == "" {
		reason = checkLiteral(attr, ad.Before)
	}
	if reason != "" {
		return report.Skipped, reason
	}
	return setValue(body, ad.Name, ad.Before)
}

// lookupAttr returns the attribute for a drift after the checks that do
// not depend on its expression.
func lookupAttr(body *hclwrite.Body, ad plan.AttrDrift) (*hclwrite.Attribute, string) {
	if ad.Sensitive {
		return nil, "sensitive attribute"
	}
	if blocks, dynamic := nestedBlocks(body, ad.Name); len(blocks) > 0 || dynamic {
		return nil, "nested block"
	}
	attr := body.GetAttribute(ad.Name)
	if attr == nil {
		return nil, "attribute not explicitly defined in .tf"
	}
	if ad.Before == nil {
		// Usually not drift: e.g. attributes the provider does not read back
		// (null right after import). Removing the attribute is unsafe.
		return nil, "actual value is null (removed outside Terraform, or not read back by the provider)"
	}
	return attr, ""
}

// checkLiteral reports why attr cannot be overwritten with actual, or ""
// if its expression is a literal of the same shape, or the null literal
// (which any actual value may replace).
func checkLiteral(attr *hclwrite.Attribute, actual interface{}) string {
	tfKind, reason := classifyAttr(attr)
	if reason != "" {
		return reason
	}
	actualKind := ctyconv.KindOf(actual)
	if actualKind == ctyconv.KindComplex {
		return "actual value is a nested/complex structure"
	}
	if tfKind != actualKind && tfKind != ctyconv.KindNull {
		return fmt.Sprintf("shape mismatch (.tf is %s, actual is %s)", tfKind, actualKind)
	}
	return ""
}

func setValue(body *hclwrite.Body, name string, actual interface{}) (report.Status, string) {
	val, err := ctyconv.FromJSON(actual)
	if err != nil {
		return report.Skipped, "value conversion failed: " + err.Error()
	}
	body.SetAttributeValue(name, val)
	return report.Fixed, ""
}

// uniqueBlock finds the single block with the given type and labels in dir.
func (w *Workspace) uniqueBlock(dir, typ string, labels ...string) (blockRef, string) {
	refs := w.findBlocks(dir, typ, labels...)
	switch len(refs) {
	case 0:
		where := "-dir"
		if dir != w.Root {
			where = filepath.ToSlash(dir)
		}
		return blockRef{}, fmt.Sprintf("%s block not found in %s", typ, where)
	case 1:
		return refs[0], ""
	default:
		return blockRef{}, fmt.Sprintf("%s block defined in %d places (override file?)", typ, len(refs))
	}
}

func (w *Workspace) findBlocks(dir, typ string, labels ...string) []blockRef {
	var refs []blockRef
	for _, f := range w.byDir[dir] {
		for _, b := range f.AST.Body().Blocks() {
			if b.Type() == typ && slices.Equal(b.Labels(), labels) {
				refs = append(refs, blockRef{file: f, block: b})
			}
		}
	}
	return refs
}

// Changed returns files whose content differs from what was read.
func (w *Workspace) Changed() []*File {
	var out []*File
	for _, f := range w.Files {
		if f.dirty && string(f.AST.Bytes()) != string(f.Original) {
			out = append(out, f)
		}
	}
	return out
}

// Save writes changed files back atomically (temp file + rename),
// preserving permissions.
func (w *Workspace) Save() error {
	for _, f := range w.Changed() {
		if err := writeAtomic(f.Path, f.AST.Bytes(), f.Mode); err != nil {
			return fmt.Errorf("write %s: %w", f.Path, err)
		}
	}
	return nil
}

func writeAtomic(path string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tf-keel-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func newResult(rd plan.ResourceDrift, ad plan.AttrDrift, file string, status report.Status, reason string) report.Result {
	r := report.Result{
		Address:   rd.Address,
		Attribute: strings.Join(ad.Path, "."),
		Code:      report.FormatValue(ad.After),
		Actual:    report.FormatValue(ad.Before),
		File:      file,
		Status:    status,
		Reason:    reason,
	}
	if ad.Sensitive {
		r.Code, r.Actual = "(sensitive)", "(sensitive)"
	}
	return r
}
