// Package plan parses `terraform show -json` output and extracts drifted
// top-level attributes from "update" resource changes.
package plan

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/example/tf-keel/internal/ctyconv"
)

// Plan is the subset of the Terraform plan JSON format used by tf-keel.
type Plan struct {
	FormatVersion   string           `json:"format_version"`
	Complete        *bool            `json:"complete"` // Terraform >= 1.8; false with -target
	Errored         bool             `json:"errored"`
	ResourceChanges []ResourceChange `json:"resource_changes"`
}

type ResourceChange struct {
	Address       string      `json:"address"`
	ModuleAddress string      `json:"module_address"`
	Mode          string      `json:"mode"`
	Type          string      `json:"type"`
	Name          string      `json:"name"`
	Index         interface{} `json:"index"` // set for count / for_each instances
	Change        Change      `json:"change"`

	moduleKey string // ModuleAddress without instance keys, see ModuleKey
}

type Change struct {
	Actions         []string    `json:"actions"`
	Before          interface{} `json:"before"`
	After           interface{} `json:"after"`
	AfterUnknown    interface{} `json:"after_unknown"`
	BeforeSensitive interface{} `json:"before_sensitive"`
	AfterSensitive  interface{} `json:"after_sensitive"`
}

// ResourceDrift groups the drifted attributes of one resource instance.
type ResourceDrift struct {
	Address       string
	ModuleAddress string
	ModuleKey     string // module call path ("a.b"); "" for the root module
	Type          string
	Name          string
	HasIndex      bool
	Attrs         []AttrDrift
}

// AttrDrift is a single attribute whose code value (After) differs from
// the real infrastructure value (Before). It is a top-level attribute of the
// resource, or one inside nested blocks (see Nested).
type AttrDrift struct {
	Name      string
	Path      []string    // nested block names from the resource body, then Name
	Before    interface{} // actual value in the real environment
	After     interface{} // value evaluated from current .tf code
	Sensitive bool        // the value is, or contains, a sensitive value
	Unknown   bool        // the value after apply is, or contains, an unknown value

	// Sub-structures of after_unknown / *_sensitive for this value.
	unknown, beforeSensitive, afterSensitive interface{}
}

// Load reads and decodes a plan JSON file. Numbers are kept as json.Number
// to avoid float64 precision loss.
func Load(path string) (*Plan, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open plan: %w", err)
	}
	defer f.Close()

	dec := json.NewDecoder(f)
	dec.UseNumber()
	var p Plan
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("parse plan JSON %s: %w", path, err)
	}
	if p.FormatVersion == "" {
		return nil, fmt.Errorf("%s does not look like `terraform show -json` plan output (missing format_version)", path)
	}
	for i := range p.ResourceChanges {
		rc := &p.ResourceChanges[i]
		key, err := ModuleKey(rc.ModuleAddress)
		if err != nil {
			return nil, fmt.Errorf("parse plan JSON %s: %s: %w", path, rc.Address, err)
		}
		rc.moduleKey = key
	}
	return &p, nil
}

// Drifts returns drifted attributes for every managed resource whose
// actions include "update". Attributes that are (partly) unknown after
// apply are flagged Unknown: unless the caller can narrow them down via
// Nested, they are computed values, not drift.
func (p *Plan) Drifts() []ResourceDrift {
	var out []ResourceDrift
	for _, rc := range p.ResourceChanges {
		if rc.Mode != "managed" || !rc.Change.isUpdate() {
			continue
		}
		before, ok1 := rc.Change.Before.(map[string]interface{})
		after, ok2 := rc.Change.After.(map[string]interface{})
		if !ok1 || !ok2 {
			continue
		}

		rd := ResourceDrift{
			Address:       rc.Address,
			ModuleAddress: rc.ModuleAddress,
			ModuleKey:     rc.moduleKey,
			Type:          rc.Type,
			Name:          rc.Name,
			HasIndex:      rc.Index != nil,
		}
		c := rc.Change
		rd.Attrs = diffAttrs(nil, before, after, c.AfterUnknown, c.BeforeSensitive, c.AfterSensitive)
		if len(rd.Attrs) > 0 {
			out = append(out, rd)
		}
	}
	return out
}

// Incomplete reports whether the plan may omit resource instances (e.g. it
// was created with -target), so instances sharing module code cannot all be
// checked.
func (p *Plan) Incomplete() bool {
	return p.Errored || (p.Complete != nil && !*p.Complete)
}

// Instance is a managed resource instance in the plan, whatever its
// planned action. It is used to check every instance that shares a piece of
// module code before that code is rewritten.
type Instance struct {
	Address   string
	ModuleKey string
	Type      string
	Name      string
	change    Change
}

// Instances returns every managed resource instance in the plan.
func (p *Plan) Instances() []Instance {
	var out []Instance
	for _, rc := range p.ResourceChanges {
		if rc.Mode != "managed" {
			continue
		}
		out = append(out, Instance{Address: rc.Address, ModuleKey: rc.moduleKey, Type: rc.Type, Name: rc.Name, change: rc.Change})
	}
	return out
}

// Actual returns the real-infrastructure value of an attribute, given as a
// path of single nested blocks ending with the attribute name (see
// AttrDrift.Path). affected is false for instances a code change cannot
// touch (they are being deleted or forgotten). A non-empty reason means the
// value cannot be relied on.
func (in Instance) Actual(path []string) (v interface{}, affected bool, reason string) {
	switch strings.Join(in.change.Actions, ",") {
	case "update", "no-op":
	case "delete", "forget":
		return nil, false, ""
	default:
		return nil, true, "is planned to " + strings.Join(in.change.Actions, "/")
	}
	cur := in.change.Before
	unknown, bs, as := in.change.AfterUnknown, in.change.BeforeSensitive, in.change.AfterSensitive
	for i, k := range path {
		m, ok := cur.(map[string]interface{})
		if !ok {
			if i == 0 {
				return nil, true, "has no prior value"
			}
			return nil, true, "has no single " + strings.Join(path[:i], ".") + " block"
		}
		cur, unknown, bs, as = m[k], child(unknown, k), child(bs, k), child(as, k)
		if i < len(path)-1 {
			elems, ok := blockElems(cur)
			if !ok || len(elems) != 1 {
				return nil, true, "has no single " + strings.Join(path[:i+1], ".") + " block"
			}
			cur, unknown, bs, as = elems[0], single(unknown), single(bs), single(as)
		}
	}
	attr := strings.Join(path, ".")
	if containsTrue(unknown) {
		return nil, true, "has an unknown value for " + attr
	}
	if containsTrue(bs) || containsTrue(as) {
		return nil, true, "has a sensitive value for " + attr
	}
	return cur, true, ""
}

func diffAttrs(path []string, before, after map[string]interface{}, unknown, beforeSens, afterSens interface{}) []AttrDrift {
	var out []AttrDrift
	for _, k := range unionKeys(before, after) {
		b, a := before[k], after[k]
		if ctyconv.Equal(a, b) {
			continue
		}
		ad := AttrDrift{
			Name:            k,
			Path:            append(slices.Clone(path), k),
			Before:          b,
			After:           a,
			unknown:         child(unknown, k),
			beforeSensitive: child(beforeSens, k),
			afterSensitive:  child(afterSens, k),
		}
		ad.Unknown = containsTrue(ad.unknown)
		ad.Sensitive = containsTrue(ad.beforeSensitive) || containsTrue(ad.afterSensitive)
		out = append(out, ad)
	}
	return out
}

// BlockCounts returns how many nested block values Before and After hold.
// A single object (nesting mode "single") counts as one block. ok is false
// if either value is not shaped like nested blocks.
func (ad AttrDrift) BlockCounts() (before, after int, ok bool) {
	b, ok1 := blockElems(ad.Before)
	a, ok2 := blockElems(ad.After)
	return len(b), len(a), ok1 && ok2
}

// Nested diffs the attributes inside a nested block attribute whose
// BlockCounts are both 1.
func (ad AttrDrift) Nested() []AttrDrift {
	b, _ := blockElems(ad.Before)
	a, _ := blockElems(ad.After)
	if len(b) != 1 || len(a) != 1 {
		return nil
	}
	return diffAttrs(ad.Path, b[0], a[0], single(ad.unknown), single(ad.beforeSensitive), single(ad.afterSensitive))
}

// blockElems interprets a value as nested blocks: a list of objects, a
// single object, or null (no blocks).
func blockElems(v interface{}) ([]map[string]interface{}, bool) {
	switch t := v.(type) {
	case nil:
		return nil, true
	case map[string]interface{}:
		return []map[string]interface{}{t}, true
	case []interface{}:
		out := make([]map[string]interface{}, 0, len(t))
		for _, e := range t {
			m, ok := e.(map[string]interface{})
			if !ok {
				return nil, false
			}
			out = append(out, m)
		}
		return out, true
	}
	return nil, false
}

// single returns the after_unknown / *_sensitive entry for the only block
// of a nested block value.
func single(v interface{}) interface{} {
	if l, ok := v.([]interface{}); ok {
		if len(l) == 0 {
			return nil
		}
		return l[0]
	}
	return v
}

func (c Change) isUpdate() bool {
	for _, a := range c.Actions {
		if a == "update" {
			return true
		}
	}
	return false
}

// child returns the entry for key in an after_unknown / *_sensitive
// structure. Those may be a bare `true` covering the whole object.
func child(v interface{}, key string) interface{} {
	switch t := v.(type) {
	case bool:
		return t
	case map[string]interface{}:
		return t[key]
	default:
		return nil
	}
}

// containsTrue reports whether v is true or contains true at any depth.
func containsTrue(v interface{}) bool {
	switch t := v.(type) {
	case bool:
		return t
	case []interface{}:
		for _, e := range t {
			if containsTrue(e) {
				return true
			}
		}
	case map[string]interface{}:
		for _, e := range t {
			if containsTrue(e) {
				return true
			}
		}
	}
	return false
}

func unionKeys(a, b map[string]interface{}) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	for k := range a {
		seen[k] = struct{}{}
	}
	for k := range b {
		seen[k] = struct{}{}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
