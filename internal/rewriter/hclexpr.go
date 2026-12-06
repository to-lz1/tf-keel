package rewriter

import (
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
)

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
