package reason

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

// TestAllListsEveryCode checks that every Code constant is documented in
// All (and thereby in README.md), and nothing else is.
func TestAllListsEveryCode(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "reason.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	consts := map[Code]bool{}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != "Code" {
				continue
			}
			for _, v := range vs.Values {
				s, err := strconv.Unquote(v.(*ast.BasicLit).Value)
				if err != nil {
					t.Fatal(err)
				}
				consts[Code(s)] = true
			}
		}
	}
	documented := map[Code]bool{}
	for _, info := range All {
		documented[info.Code] = true
		if !consts[info.Code] {
			t.Errorf("All lists %q, which is not a Code constant", info.Code)
		}
	}
	for c := range consts {
		if !documented[c] {
			t.Errorf("Code %q is missing from All", c)
		}
	}
	if len(consts) == 0 {
		t.Fatal("no Code constants found")
	}
}
