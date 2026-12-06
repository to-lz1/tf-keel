package rewriter

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"

	"github.com/example/tf-keel/internal/plan"
	"github.com/example/tf-keel/internal/report"
)

func TestApplyAttr(t *testing.T) {
	src := `resource "x" "y" {
  str     = "a"
  neg     = -1
  heredoc = <<EOT
hello
EOT
  list    = ["a", 1, true]
  map     = { a = "b", "c.d" = 1 }
  var     = var.foo
  local   = local.foo
  ref     = aws_vpc.main.id
  fn      = lower("A")
  interp  = "${var.a}-b"
  cond    = true ? 1 : 2
  nested  = [{ a = 1 }]
  listvar = ["a", var.b]
  mapkey  = { (var.k) = 1 }
  nul     = null
  shape   = "a"

  blk {
    a = 1
  }
  dynamic "dyn" {
    for_each = []
    content {}
  }
}
`
	cases := []struct {
		attr       string
		before     string
		wantStatus report.Status
		wantReason string // substring
		wantTokens string
	}{
		{"str", `"z"`, report.Fixed, "", `"z"`},
		{"neg", `-5`, report.Fixed, "", `-5`},
		{"heredoc", `"bye"`, report.Fixed, "", `"bye"`},
		{"list", `["b"]`, report.Fixed, "", `["b"]`},
		{"map", `{"x":"y"}`, report.Fixed, "", `{`},
		{"str", `"${not_interp}"`, report.Fixed, "", `"$${not_interp}"`},
		{"var", `"z"`, report.Skipped, "variable reference (var.foo)", ""},
		{"local", `"z"`, report.Skipped, "local value reference", ""},
		{"ref", `"z"`, report.Skipped, "resource reference (aws_vpc.main.id)", ""},
		{"fn", `"z"`, report.Skipped, "function call (lower)", ""},
		{"interp", `"z"`, report.Skipped, "string interpolation", ""},
		{"cond", `3`, report.Skipped, "conditional", ""},
		{"nested", `[{"a":2}]`, report.Skipped, "non-literal element", ""},
		{"listvar", `["c"]`, report.Skipped, "non-literal element", ""},
		{"mapkey", `{"a":1}`, report.Skipped, "non-literal key", ""},
		{"nul", `"z"`, report.Fixed, "", `"z"`},
		{"nul", `["a"]`, report.Fixed, "", `["a"]`},
		{"nul", `[{"a":1}]`, report.Skipped, "nested/complex", ""},
		{"shape", `["a"]`, report.Skipped, "shape mismatch", ""},
		{"str", `[{"a":1}]`, report.Skipped, "nested/complex", ""},
		{"str", `null`, report.Skipped, "actual value is null", ""},
		{"blk", `[{"a":2}]`, report.Skipped, "nested block", ""},
		{"dyn", `[]`, report.Skipped, "nested block", ""},
		{"missing", `"z"`, report.Skipped, "not explicitly defined", ""},
	}
	dir := t.TempDir()
	boundary, err := newWriteBoundary(dir)
	if err != nil {
		t.Fatal(err)
	}
	w := &Workspace{Root: dir, boundary: boundary}
	for _, tc := range cases {
		t.Run(tc.attr+"="+tc.before, func(t *testing.T) {
			f, diags := hclwrite.ParseConfig([]byte(src), "t.tf", hcl.InitialPos)
			if diags.HasErrors() {
				t.Fatal(diags)
			}
			body := f.Body().Blocks()[0].Body()
			ad := plan.AttrDrift{Name: tc.attr, Path: []string{tc.attr}, Before: decode(t, tc.before), After: "old"}
			file := &File{Path: filepath.Join(dir, "t.tf"), AST: f}

			d := w.planAttr(dir, decision{ad: ad, file: file}, body)
			if d.edit != nil {
				d.edit.apply()
			}
			r := d.result(w)
			detail := ""
			if r.Reason != nil {
				detail = r.Reason.Detail
			}
			if r.Status != tc.wantStatus || !strings.Contains(detail, tc.wantReason) {
				t.Fatalf("got (%v, %q), want (%v, ~%q)", r.Status, detail, tc.wantStatus, tc.wantReason)
			}
			if tc.wantTokens != "" {
				got := strings.TrimSpace(string(body.GetAttribute(tc.attr).Expr().BuildTokens(nil).Bytes()))
				if !strings.HasPrefix(got, tc.wantTokens) {
					t.Fatalf("tokens = %s, want prefix %s", got, tc.wantTokens)
				}
			}
		})
	}
}

func decode(t *testing.T, s string) interface{} {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v interface{}
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}
