package rewriter

import (
	"fmt"
	"strings"

	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"

	"github.com/example/tf-keel/internal/ctyconv"
	"github.com/example/tf-keel/internal/modules"
	"github.com/example/tf-keel/internal/plan"
	"github.com/example/tf-keel/internal/report"
)

// fix is the outcome for one drifted attribute. file is where the fix is
// (or would be) written.
type fix struct {
	status report.Status
	reason string
	file   *File
	via    string
}

// applyModuleAttr fixes a drifted attribute of a resource defined in a
// local module. The module code may be shared by several module instances,
// so it is only rewritten if every affected instance agrees on the value.
func (w *Workspace) applyModuleAttr(dir string, rd plan.ResourceDrift, file *File, body *hclwrite.Body, ad plan.AttrDrift) fix {
	skip := func(reason string) fix {
		return fix{status: report.Skipped, reason: reason, file: file}
	}
	attr, reason := lookupAttr(body, ad)
	if reason != "" {
		return skip(reason)
	}
	if name, ok := varName(attr); ok {
		return w.applyModuleArg(dir, rd.ModuleKey, name, ad, skip)
	}
	if reason := checkLiteral(attr, ad.Before); reason != "" {
		return skip(reason)
	}
	if reason := w.writable(file); reason != "" {
		return skip(reason)
	}
	if reason := w.checkShared(w.callsDir(dir), []site{{rd.Type, rd.Name, ad.Path}}, ad.Before); reason != "" {
		return skip(reason)
	}
	status, reason := setValue(body, ad.Name, ad.Before)
	return fix{status: status, reason: reason, file: file}
}

// applyModuleArg fixes drift on an attribute set to exactly var.<name> by
// rewriting the literal argument of the calling module block. Every other
// use of the variable must also be such an attribute, so that the effect
// of the new argument value can be checked against the plan.
func (w *Workspace) applyModuleArg(dir, key, name string, ad plan.AttrDrift, skip func(string) fix) fix {
	parentDir, err := w.moduleDir(modules.Parent(key))
	if err != nil {
		return skip(err.Error())
	}
	call, reason := w.uniqueBlock(parentDir, "module", modules.Name(key))
	if reason != "" {
		return skip(reason)
	}
	callDesc := fmt.Sprintf("module %q", modules.Name(key))
	if reason := w.writable(call.file); reason != "" {
		return fix{status: report.Skipped, reason: reason, file: call.file}
	}
	body := call.block.Body()
	via := "via var." + name + " of " + callDesc
	added := addedArg{call.block, name}
	if arg := body.GetAttribute(name); arg != nil && !w.addedArgs[added] {
		if reason := checkLiteral(arg, ad.Before); reason != "" {
			return skip(fmt.Sprintf("argument %s of %s: %s", name, callDesc, reason))
		}
	} else {
		// The variable default is in effect. Pin this call to the actual
		// value; changing the default would affect every other caller.
		if reason := w.checkVarType(dir, name, ad.Before); reason != "" {
			return skip(reason)
		}
		via += ", argument added"
	}
	sites, reason := w.varSites(dir, name)
	if reason != "" {
		return skip(reason)
	}
	if reason := w.checkShared(w.callsBlock(parentDir, modules.Name(key)), sites, ad.Before); reason != "" {
		return skip(reason)
	}
	status, reason := setValue(body, name, ad.Before)
	if status == report.Fixed && strings.HasSuffix(via, ", argument added") {
		w.addedArgs[added] = true // later drifts of the same call reuse it
	}
	return fix{status: status, reason: reason, file: call.file, via: via}
}

// addedArg identifies a module argument tf-keel added in this run.
type addedArg struct {
	call *hclwrite.Block
	name string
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
