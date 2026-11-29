// Package rewriter locates resource blocks in .tf files and rewrites
// drifted literal attributes in place using hclwrite.
package rewriter

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"

	"github.com/example/tf-keel/internal/ctyconv"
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
}

// Workspace is the set of *.tf files directly under one directory.
type Workspace struct {
	Files []*File
}

type blockRef struct {
	file  *File
	block *hclwrite.Block
}

// Load parses every *.tf file directly under dir (no recursion).
// A syntax error in any file aborts, since rewriting a directory we
// cannot fully understand is unsafe.
func Load(dir string) (*Workspace, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.tf"))
	if err != nil {
		return nil, fmt.Errorf("scan %s: %w", dir, err)
	}
	sort.Strings(paths)

	ws := &Workspace{}
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", p, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		f, diags := hclwrite.ParseConfig(src, p, hcl.InitialPos)
		if diags.HasErrors() {
			return nil, fmt.Errorf("parse %s: %s", p, diags.Error())
		}
		ws.Files = append(ws.Files, &File{Path: p, Mode: info.Mode().Perm(), Original: src, AST: f})
	}
	return ws, nil
}

// Apply rewrites the in-memory ASTs for every drift it can safely fix and
// returns one Result per drifted attribute.
func (w *Workspace) Apply(drifts []plan.ResourceDrift) []report.Result {
	var results []report.Result
	for _, rd := range drifts {
		results = append(results, w.applyResource(rd)...)
	}
	return results
}

func (w *Workspace) applyResource(rd plan.ResourceDrift) []report.Result {
	skipAll := func(reason string) []report.Result {
		out := make([]report.Result, 0, len(rd.Attrs))
		for _, ad := range rd.Attrs {
			out = append(out, newResult(rd, ad, "", report.Skipped, reason))
		}
		return out
	}

	if rd.ModuleAddress != "" {
		return skipAll("resource inside module (" + rd.ModuleAddress + ")")
	}
	if rd.HasIndex {
		return skipAll("count/for_each resource")
	}

	refs := w.findResource(rd.Type, rd.Name)
	switch len(refs) {
	case 0:
		return skipAll("resource block not found in -dir")
	case 1:
	default:
		return skipAll(fmt.Sprintf("resource block defined in %d places (override file?)", len(refs)))
	}
	ref := refs[0]
	body := ref.block.Body()
	if body.GetAttribute("for_each") != nil {
		return skipAll("for_each resource")
	}
	if body.GetAttribute("count") != nil {
		return skipAll("count resource")
	}

	out := make([]report.Result, 0, len(rd.Attrs))
	for _, ad := range rd.Attrs {
		status, reason := applyAttr(body, ad)
		if status == report.Fixed {
			ref.file.dirty = true
		}
		out = append(out, newResult(rd, ad, ref.file.Path, status, reason))
	}
	return out
}

// applyAttr rewrites a single attribute to its "before" (actual) value if
// every safety condition holds.
func applyAttr(body *hclwrite.Body, ad plan.AttrDrift) (report.Status, string) {
	if ad.Sensitive {
		return report.Skipped, "sensitive attribute"
	}
	if hasNestedBlock(body, ad.Name) {
		return report.Skipped, "nested block"
	}
	attr := body.GetAttribute(ad.Name)
	if attr == nil {
		return report.Skipped, "attribute not explicitly defined in .tf"
	}
	if ad.Before == nil || ad.After == nil {
		return report.Skipped, "null value in plan (before or after)"
	}

	tfKind, reason := classifyAttr(attr)
	if reason != "" {
		return report.Skipped, reason
	}
	actualKind := ctyconv.KindOf(ad.Before)
	if actualKind == ctyconv.KindComplex {
		return report.Skipped, "actual value is a nested/complex structure"
	}
	if tfKind != actualKind {
		return report.Skipped, fmt.Sprintf("shape mismatch (.tf is %s, actual is %s)", tfKind, actualKind)
	}

	val, err := ctyconv.FromJSON(ad.Before)
	if err != nil {
		return report.Skipped, "value conversion failed: " + err.Error()
	}
	body.SetAttributeValue(ad.Name, val)
	return report.Fixed, ""
}

func hasNestedBlock(body *hclwrite.Body, name string) bool {
	for _, b := range body.Blocks() {
		if b.Type() == name {
			return true
		}
		if labels := b.Labels(); b.Type() == "dynamic" && len(labels) > 0 && labels[0] == name {
			return true
		}
	}
	return false
}

func (w *Workspace) findResource(typ, name string) []blockRef {
	var refs []blockRef
	for _, f := range w.Files {
		for _, b := range f.AST.Body().Blocks() {
			labels := b.Labels()
			if b.Type() == "resource" && len(labels) == 2 && labels[0] == typ && labels[1] == name {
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
		Attribute: ad.Name,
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
