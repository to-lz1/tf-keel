package rewriter

import (
	"fmt"
	"strings"

	"github.com/example/tf-keel/internal/ctyconv"
)

// site is a resource attribute (see plan.AttrDrift.Path) whose value
// comes from the code being rewritten.
type site struct {
	typ, name string
	path      []string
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
