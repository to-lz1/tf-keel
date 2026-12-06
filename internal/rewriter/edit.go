package rewriter

import (
	"strings"

	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"

	"github.com/example/tf-keel/internal/ctyconv"
	"github.com/example/tf-keel/internal/plan"
	"github.com/example/tf-keel/internal/reason"
	"github.com/example/tf-keel/internal/report"
)

// edit is a planned change: set attribute name in body to value. It may
// add the attribute (a module argument left to the variable default).
type edit struct {
	file   *File
	body   *hclwrite.Body
	name   string
	actual interface{} // plan value, for comparing edits
	value  cty.Value
}

func newEdit(file *File, body *hclwrite.Body, name string, actual interface{}) (*edit, *reason.Reason) {
	val, err := ctyconv.FromJSON(actual)
	if err != nil {
		return nil, reason.New(reason.ValueConversion, "value conversion failed: %s", err)
	}
	return &edit{file: file, body: body, name: name, actual: actual, value: val}, nil
}

func (e *edit) apply() {
	e.body.SetAttributeValue(e.name, e.value)
	if e.file != nil {
		e.file.dirty = true
	}
}

type editKey struct {
	body *hclwrite.Body
	name string
}

func (e *edit) key() editKey { return editKey{e.body, e.name} }

// decision is the planned outcome for one drifted attribute: an edit, or
// the reason it is skipped. file is where the fix is (or would be) written.
type decision struct {
	rd     plan.ResourceDrift
	ad     plan.AttrDrift
	edit   *edit
	reason *reason.Reason
	file   *File
	via    string
}

func (d decision) skip(r *reason.Reason) decision {
	d.edit, d.reason = nil, r
	return d
}

func (d decision) withEdit(e *edit, r *reason.Reason) decision {
	if r != nil {
		return d.skip(r)
	}
	d.edit = e
	return d
}

// resolveConflicts skips every decision whose edit target is also targeted
// with a different value by another decision. Edits are planned against
// the unmodified code, so several drifts may legitimately plan the same
// edit (e.g. every instance of a shared module).
func resolveConflicts(ds []decision) {
	groups := map[editKey][]int{}
	for i, d := range ds {
		if d.edit != nil {
			groups[d.edit.key()] = append(groups[d.edit.key()], i)
		}
	}
	for _, idx := range groups {
		first := ds[idx[0]].edit.actual
		conflict := false
		for _, i := range idx[1:] {
			if !ctyconv.Equal(first, ds[i].edit.actual) {
				conflict = true
			}
		}
		if !conflict {
			continue
		}
		var addrs []string
		for _, i := range idx {
			addrs = append(addrs, ds[i].rd.Address)
		}
		for _, i := range idx {
			ds[i] = ds[i].skip(reason.New(reason.ConflictingChanges, "conflicting fixes for the same code from %s", strings.Join(addrs, ", ")))
		}
	}
}

// applyEdits applies each distinct edit once.
func applyEdits(ds []decision) {
	done := map[editKey]bool{}
	for _, d := range ds {
		if d.edit == nil || done[d.edit.key()] {
			continue
		}
		d.edit.apply()
		done[d.edit.key()] = true
	}
}

func (d decision) result(w *Workspace) report.Result {
	status := report.Skipped
	if d.edit != nil {
		status = report.Fixed
	}
	path := ""
	if d.file != nil {
		path = w.DisplayPath(d.file.Path)
	}
	r := newResult(d.rd, d.ad, path, status, d.reason)
	r.Via = d.via
	return r
}
