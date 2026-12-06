package rewriter

import (
	"strings"

	"github.com/example/tf-keel/internal/ctyconv"
	"github.com/example/tf-keel/internal/reason"
)

// site is a resource attribute (see plan.AttrDrift.Path) whose value
// comes from the code being rewritten.
type site struct {
	typ, name string
	path      []string
}

// checkShared verifies that every plan instance affected by the rewrite
// already has want as its actual value, so the rewrite does not introduce
// drift elsewhere.
func (w *Workspace) checkShared(calls callsFunc, sites []site, want interface{}) *reason.Reason {
	if w.incomplete {
		return reason.New(reason.PlanIncomplete, "plan is incomplete (-target?); cannot check every instance sharing the module code")
	}
	matched := 0
	for _, in := range w.instances {
		for _, s := range sites {
			if in.Type != s.typ || in.Name != s.name {
				continue
			}
			ok, r := calls(in.ModuleKey)
			if r != nil {
				return reason.Wrap(r, "cannot resolve module of %s: ", in.Address)
			}
			if !ok {
				continue
			}
			v, affected, why := in.Actual(s.path)
			if !affected {
				continue
			}
			if why != "" {
				return reason.New(reason.SharedUnusable, "shared module code: %s %s", in.Address, why)
			}
			if !ctyconv.Equal(v, want) {
				return reason.New(reason.SharedMismatch, "shared module code: actual %s differs on %s", strings.Join(s.path, "."), in.Address)
			}
			matched++
		}
	}
	if matched == 0 {
		return reason.New(reason.SharedNoInstance, "no instance of the module code found in plan")
	}
	return nil
}
