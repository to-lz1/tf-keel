package rewriter

import (
	"fmt"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"

	"github.com/example/tf-keel/internal/ctyconv"
	"github.com/example/tf-keel/internal/reason"
)

// classifyAttr parses an attribute's expression and reports its literal
// kind. If the expression is not a safe literal, reason explains why.
//
// hclwrite keeps only tokens, so the tokens are re-parsed with hclsyntax
// to get an AST that can be inspected.
func classifyAttr(attr *hclwrite.Attribute) (ctyconv.Kind, *reason.Reason) {
	expr, ok := parseAttrExpr(attr)
	if !ok {
		return ctyconv.KindComplex, reason.New(reason.Expression, "unparseable expression")
	}
	return classifyExpr(expr)
}

func classifyExpr(expr hclsyntax.Expression) (ctyconv.Kind, *reason.Reason) {
	if lit, ok := expr.(*hclsyntax.LiteralValueExpr); ok && lit.Val.IsNull() {
		return ctyconv.KindNull, nil
	}
	if isPrimitiveLiteral(expr) {
		return ctyconv.KindPrimitive, nil
	}
	switch e := expr.(type) {
	case *hclsyntax.TupleConsExpr:
		for _, el := range e.Exprs {
			if !isPrimitiveLiteral(el) {
				return ctyconv.KindComplex, reason.New(reason.CollectionNotLit, "list contains non-literal element: %s", describe(el))
			}
		}
		return ctyconv.KindList, nil
	case *hclsyntax.ObjectConsExpr:
		for _, item := range e.Items {
			if !isLiteralKey(item.KeyExpr) {
				return ctyconv.KindComplex, reason.New(reason.CollectionNotLit, "map contains non-literal key: %s", describe(item.KeyExpr))
			}
			if !isPrimitiveLiteral(item.ValueExpr) {
				return ctyconv.KindComplex, reason.New(reason.CollectionNotLit, "map contains non-literal value: %s", describe(item.ValueExpr))
			}
		}
		return ctyconv.KindMap, nil
	}
	return ctyconv.KindComplex, reason.New(reason.Expression, "%s", describe(expr))
}

// isPrimitiveLiteral accepts strings without interpolation, numbers
// (including negated ones) and bools.
func isPrimitiveLiteral(expr hclsyntax.Expression) bool {
	switch e := expr.(type) {
	case *hclsyntax.LiteralValueExpr:
		return !e.Val.IsNull() && e.Val.Type().IsPrimitiveType()
	case *hclsyntax.TemplateExpr:
		return e.IsStringLiteral()
	case *hclsyntax.UnaryOpExpr:
		lit, ok := e.Val.(*hclsyntax.LiteralValueExpr)
		return ok && e.Op == hclsyntax.OpNegate && lit.Val.Type() == cty.Number
	}
	return false
}

// isLiteralKey accepts bare identifiers (`Name = ...`) and quoted strings
// (`"kubernetes.io/role" = ...`), but not `(var.key) = ...`.
func isLiteralKey(expr hclsyntax.Expression) bool {
	k, ok := expr.(*hclsyntax.ObjectConsKeyExpr)
	if !ok {
		return false
	}
	if k.ForceNonLiteral {
		return false
	}
	if trav, ok := k.Wrapped.(*hclsyntax.ScopeTraversalExpr); ok {
		return len(trav.Traversal) == 1
	}
	return isPrimitiveLiteral(k.Wrapped)
}

// describe produces a human-readable skip reason for a non-literal expression.
func describe(expr hclsyntax.Expression) string {
	switch e := expr.(type) {
	case *hclsyntax.ScopeTraversalExpr:
		return "expression/" + traversalKind(e.Traversal) + " (" + traversalString(e.Traversal) + ")"
	case *hclsyntax.RelativeTraversalExpr, *hclsyntax.IndexExpr, *hclsyntax.SplatExpr:
		return "expression/reference"
	case *hclsyntax.FunctionCallExpr:
		return fmt.Sprintf("expression/function call (%s)", e.Name)
	case *hclsyntax.TemplateExpr, *hclsyntax.TemplateWrapExpr:
		return "expression/string interpolation"
	case *hclsyntax.ConditionalExpr:
		return "expression/conditional"
	case *hclsyntax.ForExpr:
		return "expression/for expression"
	case *hclsyntax.BinaryOpExpr, *hclsyntax.UnaryOpExpr:
		return "expression/operator"
	case *hclsyntax.ParenthesesExpr:
		return describe(e.Expression)
	case *hclsyntax.ObjectConsKeyExpr:
		return describe(e.Wrapped)
	case *hclsyntax.TupleConsExpr, *hclsyntax.ObjectConsExpr:
		return "nested collection"
	case *hclsyntax.LiteralValueExpr:
		if e.Val.IsNull() {
			return "null literal"
		}
	}
	return "expression"
}

func traversalKind(t hcl.Traversal) string {
	switch t.RootName() {
	case "var":
		return "variable reference"
	case "local":
		return "local value reference"
	case "data":
		return "data source reference"
	case "module":
		return "module output reference"
	case "each", "count", "self", "path", "terraform":
		return "meta reference"
	default:
		return "resource reference"
	}
}

func traversalString(t hcl.Traversal) string {
	s := t.RootName()
	for _, step := range t[1:] {
		switch st := step.(type) {
		case hcl.TraverseAttr:
			s += "." + st.Name
		case hcl.TraverseIndex:
			s += "[…]"
		case hcl.TraverseSplat:
			s += "[*]"
		}
	}
	return s
}
