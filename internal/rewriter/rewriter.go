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
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"

	"github.com/example/tf-keel/internal/ctyconv"
	"github.com/example/tf-keel/internal/modules"
	"github.com/example/tf-keel/internal/plan"
	"github.com/example/tf-keel/internal/reason"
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

	syntax *hclsyntax.Body // Original parsed for analysis; never modified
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
	dirCache   map[string]dirResult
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
	ws := &Workspace{Root: filepath.Clean(dir), byDir: map[string][]*File{}, dirCache: map[string]dirResult{}}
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
		syn, diags := hclsyntax.ParseConfig(src, p, hcl.InitialPos)
		if diags.HasErrors() {
			return fmt.Errorf("parse %s: %s", p, diags.Error())
		}
		files = append(files, &File{
			Path: p, Mode: info.Mode().Perm(), Original: src, AST: f,
			symlink: linfo.Mode()&fs.ModeSymlink != 0,
			syntax:  syn.Body.(*hclsyntax.Body),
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
//
// All fixes are planned against the unmodified code first, then conflicts
// are resolved and the edits applied, so one fix never sees another's
// result.
func (w *Workspace) Apply(p *plan.Plan) []report.Result {
	w.instances = p.Instances()
	w.incomplete = p.Incomplete()

	var ds []decision
	moduleSkipped := false
	for _, rd := range p.Drifts() {
		if rd.ModuleKey != "" && w.manifest == nil {
			moduleSkipped = true
		}
		ds = append(ds, w.planResource(rd)...)
	}
	if moduleSkipped {
		w.warnings = append(w.warnings, fmt.Sprintf(
			"`%s` not found, so resources inside modules were skipped. Run `terraform init` before tf-keel.",
			filepath.ToSlash(modules.Path(w.Root))))
	}

	resolveConflicts(ds)
	applyEdits(ds)
	results := make([]report.Result, len(ds))
	for i, d := range ds {
		results[i] = d.result()
	}
	return results
}

func (w *Workspace) planResource(rd plan.ResourceDrift) []decision {
	skipAll := func(r *reason.Reason) []decision {
		out := make([]decision, 0, len(rd.Attrs))
		for _, ad := range rd.Attrs {
			if !ad.Unknown { // computed values are not drift
				out = append(out, decision{rd: rd, ad: ad, reason: r})
			}
		}
		return out
	}

	if rd.HasIndex {
		return skipAll(reason.New(reason.CountForEach, "count/for_each resource"))
	}
	dir := w.Root
	if rd.ModuleKey != "" {
		if w.manifest == nil {
			return skipAll(reason.New(reason.ModuleManifestMissing, "resource inside module (%s): modules.json not found", rd.ModuleAddress))
		}
		d, r := w.moduleDir(rd.ModuleKey)
		if r != nil {
			return skipAll(r)
		}
		dir = d
	}

	ref, r := w.uniqueBlock(dir, "resource", rd.Type, rd.Name)
	if r != nil {
		return skipAll(r)
	}
	body := ref.block.Body()
	if body.GetAttribute("for_each") != nil {
		return skipAll(reason.New(reason.CountForEach, "for_each resource"))
	}
	if body.GetAttribute("count") != nil {
		return skipAll(reason.New(reason.CountForEach, "count resource"))
	}

	var out []decision
	for _, top := range rd.Attrs {
		for _, it := range expand(body, top) {
			d := decision{rd: rd, ad: it.ad, file: ref.file}
			if it.reason != nil {
				out = append(out, d.skip(it.reason))
				continue
			}
			out = append(out, w.planAttr(dir, d, it.body))
		}
	}
	return out
}

// planAttr plans the fix for a plain attribute defined in body, in the
// resource block of d.file. The root module and local modules share this
// path; module code additionally may take its value from the calling
// module (var.x), and may be shared by several module instances.
func (w *Workspace) planAttr(dir string, d decision, body *hclwrite.Body) decision {
	attr, r := lookupAttr(body, d.ad)
	if r != nil {
		return d.skip(r)
	}
	inModule := d.rd.ModuleKey != ""
	if name, ok := varName(attr); ok && inModule {
		return w.planModuleArg(dir, d, name)
	}
	if r := checkLiteral(attr, d.ad.Before); r != nil {
		return d.skip(r)
	}
	if r := w.writable(d.file); r != nil {
		return d.skip(r)
	}
	if inModule {
		if r := w.checkShared(w.callsDir(dir), []site{{d.rd.Type, d.rd.Name, d.ad.Path}}, d.ad.Before); r != nil {
			return d.skip(r)
		}
	}
	return d.withEdit(newEdit(d.file, body, d.ad.Name, d.ad.Before))
}

// lookupAttr returns the attribute for a drift after the checks that do
// not depend on its expression.
func lookupAttr(body *hclwrite.Body, ad plan.AttrDrift) (*hclwrite.Attribute, *reason.Reason) {
	if ad.Sensitive {
		return nil, reason.New(reason.Sensitive, "sensitive attribute")
	}
	if blocks, dynamic := nestedBlocks(body, ad.Name); len(blocks) > 0 || dynamic {
		return nil, reason.New(reason.NestedBlock, "nested block")
	}
	attr := body.GetAttribute(ad.Name)
	if attr == nil {
		return nil, reason.New(reason.AttributeNotDefined, "attribute not explicitly defined in .tf")
	}
	if ad.Before == nil {
		// Usually not drift: e.g. attributes the provider does not read back
		// (null right after import). Removing the attribute is unsafe.
		return nil, reason.New(reason.ActualNull, "actual value is null (removed outside Terraform, or not read back by the provider)")
	}
	return attr, nil
}

// checkLiteral reports why attr cannot be overwritten with actual, or nil
// if its expression is a literal of the same shape, or the null literal
// (which any actual value may replace).
func checkLiteral(attr *hclwrite.Attribute, actual interface{}) *reason.Reason {
	tfKind, r := classifyAttr(attr)
	if r != nil {
		return r
	}
	actualKind := ctyconv.KindOf(actual)
	if actualKind == ctyconv.KindComplex {
		return reason.New(reason.ActualComplex, "actual value is a nested/complex structure")
	}
	if tfKind != actualKind && tfKind != ctyconv.KindNull {
		return reason.New(reason.ShapeMismatch, "shape mismatch (.tf is %s, actual is %s)", tfKind, actualKind)
	}
	return nil
}

// uniqueBlock finds the single block with the given type and labels in dir.
func (w *Workspace) uniqueBlock(dir, typ string, labels ...string) (blockRef, *reason.Reason) {
	refs := w.findBlocks(dir, typ, labels...)
	switch len(refs) {
	case 0:
		where := "-dir"
		if dir != w.Root {
			where = filepath.ToSlash(dir)
		}
		return blockRef{}, reason.New(reason.BlockNotFound, "%s block not found in %s", typ, where)
	case 1:
		return refs[0], nil
	default:
		return blockRef{}, reason.New(reason.BlockDuplicated, "%s block defined in %d places (override file?)", typ, len(refs))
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

func newResult(rd plan.ResourceDrift, ad plan.AttrDrift, file string, status report.Status, why *reason.Reason) report.Result {
	r := report.Result{
		Address:   rd.Address,
		Attribute: strings.Join(ad.Path, "."),
		Code:      report.FormatValue(ad.After),
		Actual:    report.FormatValue(ad.Before),
		File:      file,
		Status:    status,
		Reason:    why,
	}
	if ad.Sensitive {
		r.Code, r.Actual = "(sensitive)", "(sensitive)"
	}
	return r
}
