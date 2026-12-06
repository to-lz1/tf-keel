package rewriter

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"

	"github.com/example/tf-keel/internal/ctyconv"
	"github.com/example/tf-keel/internal/modules"
	"github.com/example/tf-keel/internal/plan"
	"github.com/example/tf-keel/internal/report"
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

// applyModuleAttr fixes a drifted attribute of a resource defined in a
// local module. The module code may be shared by several module instances,
// so it is only rewritten if every affected instance agrees on the value.
func (w *Workspace) applyModuleAttr(dir string, rd plan.ResourceDrift, body *hclwrite.Body, ad plan.AttrDrift) (report.Status, string) {
	attr, reason := lookupAttr(body, ad)
	if reason == "" {
		reason = checkLiteral(attr, ad.Before)
	}
	if reason == "" {
		reason = w.checkShared(w.callsDir(dir), []site{{rd.Type, rd.Name, ad.Name}}, ad.Before)
	}
	if reason != "" {
		return report.Skipped, reason
	}
	return setValue(body, ad.Name, ad.Before)
}

// site is a top-level resource attribute whose value comes from the code
// being rewritten.
type site struct {
	typ, name, attr string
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

// checkShared verifies that every plan instance affected by the rewrite
// already has want as its actual value, so the rewrite does not introduce
// drift elsewhere. It returns a skip reason or "".
func (w *Workspace) checkShared(calls callsFunc, sites []site, want interface{}) string {
	if w.incomplete {
		return "plan is incomplete (-target?); cannot check every instance sharing the module code"
	}
	matched := 0
	for _, in := range w.instances {
		for _, s := range sites {
			if in.Type != s.typ || in.Name != s.name {
				continue
			}
			ok, err := calls(in.ModuleKey)
			if err != nil {
				return "cannot resolve module of " + in.Address + ": " + err.Error()
			}
			if !ok {
				continue
			}
			v, affected, reason := in.Actual(s.attr)
			if !affected {
				continue
			}
			if reason != "" {
				return fmt.Sprintf("shared module code: %s %s", in.Address, reason)
			}
			if !ctyconv.Equal(v, want) {
				return fmt.Sprintf("shared module code: actual %s differs on %s", s.attr, in.Address)
			}
			matched++
		}
	}
	if matched == 0 {
		return "no instance of the module code found in plan"
	}
	return ""
}

// stringLiteral returns the value of an attribute that is a plain string.
func stringLiteral(attr *hclwrite.Attribute) (string, bool) {
	expr, ok := parseAttrExpr(attr)
	if !ok {
		return "", false
	}
	tmpl, ok := expr.(*hclsyntax.TemplateExpr)
	if !ok || !tmpl.IsStringLiteral() {
		return "", false
	}
	v, diags := tmpl.Value(nil)
	if diags.HasErrors() {
		return "", false
	}
	return v.AsString(), true
}

func parseAttrExpr(attr *hclwrite.Attribute) (hclsyntax.Expression, bool) {
	if attr == nil {
		return nil, false
	}
	// A heredoc's closing marker must be followed by a newline to parse.
	src := append(attr.Expr().BuildTokens(nil).Bytes(), '\n')
	expr, diags := hclsyntax.ParseExpression(src, "", hcl.InitialPos)
	return expr, !diags.HasErrors()
}
