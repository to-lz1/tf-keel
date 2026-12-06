package rewriter

import (
	"fmt"

	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"

	"github.com/example/tf-keel/internal/ctyconv"
	"github.com/example/tf-keel/internal/modules"
	"github.com/example/tf-keel/internal/reason"
)

// planModuleArg plans the fix for an attribute set to exactly var.<name>
// in module code: the calling module block's literal argument is
// rewritten, or added if the variable default is in effect. Every other
// use of the variable must also be such an attribute, so that the effect
// of the new argument value can be checked against the plan.
func (w *Workspace) planModuleArg(dir string, d decision, name string) decision {
	key := d.rd.ModuleKey
	parentDir, r := w.moduleDir(modules.Parent(key))
	if r != nil {
		return d.skip(r)
	}
	call, r := w.uniqueBlock(parentDir, "module", modules.Name(key))
	if r != nil {
		return d.skip(r)
	}
	callDesc := fmt.Sprintf("module %q", modules.Name(key))
	if r := w.writable(call.file); r != nil {
		d.file = call.file
		return d.skip(r)
	}
	body := call.block.Body()
	via := "via var." + name + " of " + callDesc
	if arg := body.GetAttribute(name); arg != nil {
		if r := checkLiteral(arg, d.ad.Before); r != nil {
			return d.skip(reason.New(reason.ModuleArgNotLit, "argument %s of %s: %s", name, callDesc, r))
		}
	} else {
		// The variable default is in effect. Pin this call to the actual
		// value; changing the default would affect every other caller.
		if r := w.checkVarType(dir, name, d.ad.Before); r != nil {
			return d.skip(r)
		}
		via += ", argument added"
	}
	sites, r := w.varSites(dir, name)
	if r != nil {
		return d.skip(r)
	}
	if r := w.checkShared(w.callsBlock(parentDir, modules.Name(key)), sites, d.ad.Before); r != nil {
		return d.skip(r)
	}
	d.file, d.via = call.file, via
	return d.withEdit(newEdit(call.file, body, name, d.ad.Before))
}

// checkVarType reports why actual cannot be passed as var.<name> of the
// module in dir, or nil. Used when adding a module argument, where there
// is no existing literal to compare shapes with.
func (w *Workspace) checkVarType(dir, name string, actual interface{}) *reason.Reason {
	if ctyconv.KindOf(actual) == ctyconv.KindComplex {
		return reason.New(reason.ActualComplex, "actual value is a nested/complex structure")
	}
	v, r := w.uniqueBlock(dir, "variable", name)
	if r != nil {
		return r
	}
	ty := cty.DynamicPseudoType
	if attr := v.block.Body().GetAttribute("type"); attr != nil {
		expr, ok := parseAttrExpr(attr)
		if !ok {
			return reason.New(reason.VarTypeMismatch, "cannot parse type of var.%s", name)
		}
		t, _, diags := typeexpr.TypeConstraintWithDefaults(expr)
		if diags.HasErrors() {
			return reason.New(reason.VarTypeMismatch, "cannot parse type of var.%s", name)
		}
		ty = t
	}
	val, err := ctyconv.FromJSON(actual)
	if err != nil {
		return reason.New(reason.ValueConversion, "value conversion failed: %s", err)
	}
	if _, err := convert.Convert(val, ty); err != nil {
		return reason.New(reason.VarTypeMismatch, "actual value does not match type of var.%s (%s)", name, typeexpr.TypeString(ty))
	}
	return nil
}
