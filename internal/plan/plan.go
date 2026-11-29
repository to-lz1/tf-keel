// Package plan parses `terraform show -json` output and extracts drifted
// top-level attributes from "update" resource changes.
package plan

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"github.com/example/tf-keel/internal/ctyconv"
)

// Plan is the subset of the Terraform plan JSON format used by tf-keel.
type Plan struct {
	FormatVersion   string           `json:"format_version"`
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
	Type          string
	Name          string
	HasIndex      bool
	Attrs         []AttrDrift
}

// AttrDrift is a single top-level attribute whose code value (After)
// differs from the real infrastructure value (Before).
type AttrDrift struct {
	Name      string
	Before    interface{} // actual value in the real environment
	After     interface{} // value evaluated from current .tf code
	Sensitive bool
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
	return &p, nil
}

// Drifts returns drifted attributes for every managed resource whose
// actions include "update". Attributes that are unknown after apply are
// ignored; they are computed values, not drift.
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
			Type:          rc.Type,
			Name:          rc.Name,
			HasIndex:      rc.Index != nil,
		}
		for _, k := range unionKeys(before, after) {
			if containsTrue(child(rc.Change.AfterUnknown, k)) {
				continue
			}
			b, a := before[k], after[k]
			if ctyconv.Equal(a, b) {
				continue
			}
			rd.Attrs = append(rd.Attrs, AttrDrift{
				Name:      k,
				Before:    b,
				After:     a,
				Sensitive: containsTrue(child(rc.Change.BeforeSensitive, k)) || containsTrue(child(rc.Change.AfterSensitive, k)),
			})
		}
		if len(rd.Attrs) > 0 {
			out = append(out, rd)
		}
	}
	return out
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
