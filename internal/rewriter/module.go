package rewriter

import (
	"fmt"

	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"

	"github.com/example/tf-keel/internal/ctyconv"
	"github.com/example/tf-keel/internal/modules"
)

// planModuleArg plans the fix for an attribute set to exactly var.<name>
// in module code: the calling module block's literal argument is
// rewritten, or added if the variable default is in effect. Every other
// use of the variable must also be such an attribute, so that the effect
// of the new argument value can be checked against the plan.
func (w *Workspace) planModuleArg(dir string, d decision, name string) decision {
	key := d.rd.ModuleKey
	parentDir, err := w.moduleDir(modules.Parent(key))
	if err != nil {
		return d.skip(err.Error())
	}
	call, reason := w.uniqueBlock(parentDir, "module", modules.Name(key))
	if reason != "" {
		return d.skip(reason)
	}
	callDesc := fmt.Sprintf("module %q", modules.Name(key))
	if reason := w.writable(call.file); reason != "" {
		d.file = call.file
		return d.skip(reason)
	}
	body := call.block.Body()
	via := "via var." + name + " of " + callDesc
	if arg := body.GetAttribute(name); arg != nil {
		if reason := checkLiteral(arg, d.ad.Before); reason != "" {
			return d.skip(fmt.Sprintf("argument %s of %s: %s", name, callDesc, reason))
		}
	} else {
		// The variable default is in effect. Pin this call to the actual
		// value; changing the default would affect every other caller.
		if reason := w.checkVarType(dir, name, d.ad.Before); reason != "" {
			return d.skip(reason)
		}
		via += ", argument added"
	}
	sites, reason := w.varSites(dir, name)
	if reason != "" {
		return d.skip(reason)
	}
	if reason := w.checkShared(w.callsBlock(parentDir, modules.Name(key)), sites, d.ad.Before); reason != "" {
		return d.skip(reason)
	}
	d.file, d.via = call.file, via
	return d.withEdit(newEdit(call.file, body, name, d.ad.Before))
}

// checkVarType reports why actual cannot be passed as var.<name> of the
// module in dir, or "". Used when adding a module argument, where there is
// no existing literal to compare shapes with.
func (w *Workspace) checkVarType(dir, name string, actual interface{}) string {
	if ctyconv.KindOf(actual) == ctyconv.KindComplex {
		return "actual value is a nested/complex structure"
	}
	v, reason := w.uniqueBlock(dir, "variable", name)
	if reason != "" {
		return reason
	}
	ty := cty.DynamicPseudoType
	if attr := v.block.Body().GetAttribute("type"); attr != nil {
		expr, ok := parseAttrExpr(attr)
		if !ok {
			return fmt.Sprintf("cannot parse type of var.%s", name)
		}
		t, _, diags := typeexpr.TypeConstraintWithDefaults(expr)
		if diags.HasErrors() {
			return fmt.Sprintf("cannot parse type of var.%s", name)
		}
		ty = t
	}
	val, err := ctyconv.FromJSON(actual)
	if err != nil {
		return "value conversion failed: " + err.Error()
	}
	if _, err := convert.Convert(val, ty); err != nil {
		return fmt.Sprintf("actual value does not match type of var.%s (%s)", name, typeexpr.TypeString(ty))
	}
	return ""
}
