package rewriter

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"

	"github.com/example/tf-keel/internal/plan"
	"github.com/example/tf-keel/internal/reason"
	"github.com/example/tf-keel/internal/report"
)

func TestResolveConflicts(t *testing.T) {
	f, diags := hclwrite.ParseConfig([]byte("module \"m\" {\n  x = 1\n  y = 1\n}\n"), "t.tf", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatal(diags)
	}
	body := f.Body().Blocks()[0].Body()
	mk := func(addr, name string, v string) decision {
		e, r := newEdit(nil, body, name, json.Number(v))
		if r != nil {
			t.Fatal(r)
		}
		return decision{rd: plan.ResourceDrift{Address: addr}, ad: plan.AttrDrift{Path: []string{name}}, edit: e}
	}
	ds := []decision{
		mk("a.x1", "x", "2"), mk("a.x2", "x", "2"), // same edit twice: fine
		mk("a.y1", "y", "2"), mk("a.y2", "y", "3"), // same target, different values
	}
	resolveConflicts(ds)
	applyEdits(ds)

	for i, want := range []report.Status{report.Fixed, report.Fixed, report.Skipped, report.Skipped} {
		if got := ds[i].result(&Workspace{}); got.Status != want {
			t.Errorf("ds[%d] status = %v, want %v (%s)", i, got.Status, want, got.Reason)
		}
	}
	if r := ds[2].result(&Workspace{}).Reason; r.Code != reason.ConflictingChanges || !strings.Contains(r.Detail, "from a.y1, a.y2") {
		t.Errorf("reason = %+v", r)
	}
	if got := string(f.Bytes()); !strings.Contains(got, "x = 2") || !strings.Contains(got, "y = 1") {
		t.Errorf("want x applied once and y untouched:\n%s", got)
	}
}
