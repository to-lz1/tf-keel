package rewriter

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
)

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
