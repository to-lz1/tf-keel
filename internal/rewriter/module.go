package rewriter

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"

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

// fix is the outcome for one drifted attribute. file is where the fix is
// (or would be) written.
type fix struct {
	status report.Status
	reason string
	file   *File
	via    string
}

// applyModuleAttr fixes a drifted attribute of a resource defined in a
// local module. The module code may be shared by several module instances,
// so it is only rewritten if every affected instance agrees on the value.
func (w *Workspace) applyModuleAttr(dir string, rd plan.ResourceDrift, file *File, body *hclwrite.Body, ad plan.AttrDrift) fix {
	skip := func(reason string) fix {
		return fix{status: report.Skipped, reason: reason, file: file}
	}
	attr, reason := lookupAttr(body, ad)
	if reason != "" {
		return skip(reason)
	}
	if name, ok := varName(attr); ok {
		return w.applyModuleArg(dir, rd.ModuleKey, name, ad, skip)
	}
	if reason := checkLiteral(attr, ad.Before); reason != "" {
		return skip(reason)
	}
	if reason := w.writable(file); reason != "" {
		return skip(reason)
	}
	if reason := w.checkShared(w.callsDir(dir), []site{{rd.Type, rd.Name, ad.Path}}, ad.Before); reason != "" {
		return skip(reason)
	}
	status, reason := setValue(body, ad.Name, ad.Before)
	return fix{status: status, reason: reason, file: file}
}

// applyModuleArg fixes drift on an attribute set to exactly var.<name> by
// rewriting the literal argument of the calling module block. Every other
// use of the variable must also be such an attribute, so that the effect
// of the new argument value can be checked against the plan.
func (w *Workspace) applyModuleArg(dir, key, name string, ad plan.AttrDrift, skip func(string) fix) fix {
	parentDir, err := w.moduleDir(modules.Parent(key))
	if err != nil {
		return skip(err.Error())
	}
	call, reason := w.uniqueBlock(parentDir, "module", modules.Name(key))
	if reason != "" {
		return skip(reason)
	}
	callDesc := fmt.Sprintf("module %q", modules.Name(key))
	if reason := w.writable(call.file); reason != "" {
		return fix{status: report.Skipped, reason: reason, file: call.file}
	}
	body := call.block.Body()
	via := "via var." + name + " of " + callDesc
	added := addedArg{call.block, name}
	if arg := body.GetAttribute(name); arg != nil && !w.addedArgs[added] {
		if reason := checkLiteral(arg, ad.Before); reason != "" {
			return skip(fmt.Sprintf("argument %s of %s: %s", name, callDesc, reason))
		}
	} else {
		// The variable default is in effect. Pin this call to the actual
		// value; changing the default would affect every other caller.
		if reason := w.checkVarType(dir, name, ad.Before); reason != "" {
			return skip(reason)
		}
		via += ", argument added"
	}
	sites, reason := w.varSites(dir, name)
	if reason != "" {
		return skip(reason)
	}
	if reason := w.checkShared(w.callsBlock(parentDir, modules.Name(key)), sites, ad.Before); reason != "" {
		return skip(reason)
	}
	status, reason := setValue(body, name, ad.Before)
	if status == report.Fixed && strings.HasSuffix(via, ", argument added") {
		w.addedArgs[added] = true // later drifts of the same call reuse it
	}
	return fix{status: status, reason: reason, file: call.file, via: via}
}

// addedArg identifies a module argument tf-keel added in this run.
type addedArg struct {
	call *hclwrite.Block
	name string
}

// checkVarType reports why actual cannot be passed as var.<name> of the
// module in dir, or "". Used when adding a module argument, where there is
// no existing literal to compare shapes with.
func (w *Workspace) checkVarType(dir, name string, actual interface{}) string {
	if ctyconv.KindOf(actual) == ctyconv.KindComplex {
		return "actual value is a nested/complex structure"
	}
	v, reason := w.uniqueBlock(dir, "variable", name)
	if reason != "" {
		return reason
	}
	ty := cty.DynamicPseudoType
	if attr := v.block.Body().GetAttribute("type"); attr != nil {
		expr, ok := parseAttrExpr(attr)
		if !ok {
			return fmt.Sprintf("cannot parse type of var.%s", name)
		}
		t, _, diags := typeexpr.TypeConstraintWithDefaults(expr)
		if diags.HasErrors() {
			return fmt.Sprintf("cannot parse type of var.%s", name)
		}
		ty = t
	}
	val, err := ctyconv.FromJSON(actual)
	if err != nil {
		return "value conversion failed: " + err.Error()
	}
	if _, err := convert.Convert(val, ty); err != nil {
		return fmt.Sprintf("actual value does not match type of var.%s (%s)", name, typeexpr.TypeString(ty))
	}
	return ""
}

// varSites returns every use of var.<name> in the module code in dir. Only
// whole-expression uses as plain attributes of resources without
// count/for_each (directly in the resource body or inside single nested
// blocks) are allowed; any other use (locals, outputs, lifecycle,
// interpolation, ...) makes the effect unverifiable.
func (w *Workspace) varSites(dir, name string) ([]site, string) {
	var sites []site
	for _, f := range w.byDir[dir] {
		file, diags := hclsyntax.ParseConfig(f.AST.Bytes(), f.Path, hcl.InitialPos)
		if diags.HasErrors() {
			return nil, "cannot parse " + f.Path
		}
		for _, b := range file.Body.(*hclsyntax.Body).Blocks {
			if b.Type == "variable" && len(b.Labels) == 1 && b.Labels[0] == name {
				continue // its own validation rules
			}
			isResource := b.Type == "resource" && len(b.Labels) == 2 &&
				b.Body.Attributes["count"] == nil && b.Body.Attributes["for_each"] == nil
			paths, where := varUses(b.Body, name, nil, isResource)
			if where != "" {
				return nil, fmt.Sprintf("var.%s is also used in %s (%s)", name, blockDesc(b), where)
			}
			for _, p := range paths {
				sites = append(sites, site{b.Labels[0], b.Labels[1], p})
			}
		}
	}
	return sites, ""
}

// resourceMetaBlocks are nested blocks of a resource that do not appear in
// the plan's resource values.
var resourceMetaBlocks = map[string]bool{"lifecycle": true, "provisioner": true, "connection": true, "dynamic": true}

// varUses returns the attribute paths in body that are exactly var.<name>.
// mappable tells whether body's attributes appear in the plan values at
// path. If var.<name> is used anywhere else, where describes the first such
// use.
func varUses(body *hclsyntax.Body, name string, path []string, mappable bool) (paths [][]string, where string) {
	attrs := make([]string, 0, len(body.Attributes))
	for n := range body.Attributes {
		attrs = append(attrs, n)
	}
	sort.Strings(attrs)
	for _, n := range attrs {
		expr := body.Attributes[n].Expr
		if !refersTo(expr, name) {
			continue
		}
		p := append(slices.Clone(path), n)
		if !mappable || !isVarRef(expr, name) {
			return nil, strings.Join(p, ".")
		}
		paths = append(paths, p)
	}
	count := map[string]int{}
	for _, nb := range body.Blocks {
		count[nb.Type]++
	}
	for _, nb := range body.Blocks {
		if !bodyRefersTo(nb.Body, name) {
			continue
		}
		single := mappable && !resourceMetaBlocks[nb.Type] && len(nb.Labels) == 0 && count[nb.Type] == 1
		sub, where := varUses(nb.Body, name, append(slices.Clone(path), nb.Type), single)
		if where != "" {
			return nil, where
		}
		paths = append(paths, sub...)
	}
	return paths, ""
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

// site is a resource attribute (see plan.AttrDrift.Path) whose value
// comes from the code being rewritten.
type site struct {
	typ, name string
	path      []string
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
			v, affected, reason := in.Actual(s.path)
			if !affected {
				continue
			}
			if reason != "" {
				return fmt.Sprintf("shared module code: %s %s", in.Address, reason)
			}
			if !ctyconv.Equal(v, want) {
				return fmt.Sprintf("shared module code: actual %s differs on %s", strings.Join(s.path, "."), in.Address)
			}
			matched++
		}
	}
	if matched == 0 {
		return "no instance of the module code found in plan"
	}
	return ""
}

// varName returns <name> if attr is exactly `var.<name>`.
func varName(attr *hclwrite.Attribute) (string, bool) {
	expr, ok := parseAttrExpr(attr)
	if !ok {
		return "", false
	}
	trav, ok := expr.(*hclsyntax.ScopeTraversalExpr)
	if !ok || len(trav.Traversal) != 2 || trav.Traversal.RootName() != "var" {
		return "", false
	}
	step, ok := trav.Traversal[1].(hcl.TraverseAttr)
	return step.Name, ok
}

func isVarRef(expr hclsyntax.Expression, name string) bool {
	trav, ok := expr.(*hclsyntax.ScopeTraversalExpr)
	return ok && len(trav.Traversal) == 2 && refersTo(expr, name)
}

func refersTo(expr hclsyntax.Expression, name string) bool {
	for _, t := range expr.Variables() {
		if t.RootName() != "var" || len(t) < 2 {
			continue
		}
		if step, ok := t[1].(hcl.TraverseAttr); ok && step.Name == name {
			return true
		}
	}
	return false
}

func bodyRefersTo(body *hclsyntax.Body, name string) bool {
	for _, a := range body.Attributes {
		if refersTo(a.Expr, name) {
			return true
		}
	}
	for _, b := range body.Blocks {
		if bodyRefersTo(b.Body, name) {
			return true
		}
	}
	return false
}

func blockDesc(b *hclsyntax.Block) string {
	s := b.Type
	for _, l := range b.Labels {
		s += fmt.Sprintf(" %q", l)
	}
	return s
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
