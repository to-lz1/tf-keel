// Package ctyconv converts values decoded from Terraform plan JSON
// (encoding/json with UseNumber) into cty.Value, and classifies their shape.
package ctyconv

import (
	"encoding/json"
	"fmt"
	"math/big"
	"sort"

	"github.com/zclconf/go-cty/cty"
)

// Kind is a coarse classification of a value's shape. tf-keel only rewrites
// primitives and flat collections of primitives.
type Kind int

const (
	KindNull Kind = iota
	KindPrimitive
	KindList    // list/tuple/set whose elements are all non-null primitives
	KindMap     // map/object whose values are all non-null primitives
	KindComplex // anything nested, containing nulls, or of an unknown type
)

func (k Kind) String() string {
	switch k {
	case KindNull:
		return "null"
	case KindPrimitive:
		return "primitive"
	case KindList:
		return "list"
	case KindMap:
		return "map"
	default:
		return "complex"
	}
}

// KindOf classifies a JSON-decoded value.
func KindOf(v interface{}) Kind {
	switch t := v.(type) {
	case nil:
		return KindNull
	case bool, string, json.Number, float64:
		return KindPrimitive
	case []interface{}:
		for _, e := range t {
			if KindOf(e) != KindPrimitive {
				return KindComplex
			}
		}
		return KindList
	case map[string]interface{}:
		for _, e := range t {
			if KindOf(e) != KindPrimitive {
				return KindComplex
			}
		}
		return KindMap
	default:
		return KindComplex
	}
}

// FromJSON converts a JSON-decoded value into a cty.Value.
//
// JSON cannot distinguish list/set/tuple or map/object, so homogeneous
// collections become cty lists/maps and heterogeneous ones become
// tuples/objects. Both render identically via hclwrite.TokensForValue.
func FromJSON(v interface{}) (cty.Value, error) {
	switch t := v.(type) {
	case nil:
		return cty.NullVal(cty.DynamicPseudoType), nil
	case bool:
		return cty.BoolVal(t), nil
	case string:
		return cty.StringVal(t), nil
	case json.Number:
		n, err := cty.ParseNumberVal(t.String())
		if err != nil {
			return cty.NilVal, fmt.Errorf("invalid number %q: %w", t.String(), err)
		}
		return n, nil
	case float64:
		return cty.NumberFloatVal(t), nil
	case []interface{}:
		if len(t) == 0 {
			return cty.EmptyTupleVal, nil
		}
		elems := make([]cty.Value, len(t))
		for i, e := range t {
			ev, err := FromJSON(e)
			if err != nil {
				return cty.NilVal, fmt.Errorf("[%d]: %w", i, err)
			}
			elems[i] = ev
		}
		if homogeneous(elems) {
			return cty.ListVal(elems), nil
		}
		return cty.TupleVal(elems), nil
	case map[string]interface{}:
		if len(t) == 0 {
			return cty.EmptyObjectVal, nil
		}
		attrs := make(map[string]cty.Value, len(t))
		elems := make([]cty.Value, 0, len(t))
		for _, k := range sortedKeys(t) {
			ev, err := FromJSON(t[k])
			if err != nil {
				return cty.NilVal, fmt.Errorf("[%q]: %w", k, err)
			}
			attrs[k] = ev
			elems = append(elems, ev)
		}
		if homogeneous(elems) {
			return cty.MapVal(attrs), nil
		}
		return cty.ObjectVal(attrs), nil
	default:
		return cty.NilVal, fmt.Errorf("unsupported JSON value type %T", v)
	}
}

// homogeneous reports whether all values share one known, non-null type,
// which is the precondition for cty.ListVal / cty.MapVal.
func homogeneous(vals []cty.Value) bool {
	ty := vals[0].Type()
	if ty == cty.DynamicPseudoType {
		return false
	}
	for _, v := range vals {
		if v.IsNull() || !v.Type().Equals(ty) {
			return false
		}
	}
	return true
}

// Equal compares two JSON-decoded values semantically (numbers by value).
func Equal(a, b interface{}) bool {
	switch at := a.(type) {
	case nil:
		return b == nil
	case bool:
		bt, ok := b.(bool)
		return ok && at == bt
	case string:
		bt, ok := b.(string)
		return ok && at == bt
	case json.Number, float64:
		return numberEqual(a, b)
	case []interface{}:
		bt, ok := b.([]interface{})
		if !ok || len(at) != len(bt) {
			return false
		}
		for i := range at {
			if !Equal(at[i], bt[i]) {
				return false
			}
		}
		return true
	case map[string]interface{}:
		bt, ok := b.(map[string]interface{})
		if !ok || len(at) != len(bt) {
			return false
		}
		for k, av := range at {
			bv, ok := bt[k]
			if !ok || !Equal(av, bv) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func numberEqual(a, b interface{}) bool {
	af, ok1 := toBigFloat(a)
	bf, ok2 := toBigFloat(b)
	return ok1 && ok2 && af.Cmp(bf) == 0
}

func toBigFloat(v interface{}) (*big.Float, bool) {
	switch t := v.(type) {
	case json.Number:
		f, _, err := big.ParseFloat(t.String(), 10, 512, big.ToNearestEven)
		return f, err == nil
	case float64:
		return big.NewFloat(t), true
	default:
		return nil, false
	}
}

func sortedKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
