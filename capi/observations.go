// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
)

// Observations are the computed attributes a resource reads back from the
// cluster: `status`, `conditions`, the realised `object_name`, and the
// applied `manifest`. Without a plan modifier the framework plans each of
// them unknown on every update, and Terraform renders an unknown nested
// object or list as its whole prior content removed: an import of a live
// cluster planned well over a thousand `- reason = "Available" -> null`
// lines. So an update plans them as they are in state (the framework's
// UseStateForUnknown for the plain observations; the `manifest`, and what
// else renders from the configuration, through
// useStateForUnknownUnlessChanged, which keeps the prior value only while
// the attributes it renders from are unchanged), Read refreshes them as
// before, and Update returns exactly the planned value of each one the plan
// knows (keepPlannedObservations): anything else would fail the apply with
// "Provider produced inconsistent result after apply". They are unknown on
// create, and capi_cluster plans `status` unknown in ModifyPlan whenever the
// update itself moves it (a resume, a status still carrying a bootstrap or
// an error).

// useStateForUnknownUnlessChanged plans the prior state value of a computed
// attribute when none of inputs (the attributes it renders from) changes:
// each planned value must be known and equal to its state value. A null
// prior value, a create, or a changed input leaves the framework's unknown.
func useStateForUnknownUnlessChanged(inputs ...path.Path) unlessChanged {
	return unlessChanged{inputs: func(context.Context, tfsdk.Plan) []path.Path { return inputs }}
}

// useStateForUnknownUnlessChangedFunc is useStateForUnknownUnlessChanged
// with inputs that depend on the plan (a node group's `version` renders
// into its manifest only without a class).
func useStateForUnknownUnlessChangedFunc(
	inputs func(context.Context, tfsdk.Plan) []path.Path,
) unlessChanged {
	return unlessChanged{inputs: inputs}
}

// unlessChanged implements useStateForUnknownUnlessChanged for the attribute
// types observations come in.
type unlessChanged struct {
	inputs func(context.Context, tfsdk.Plan) []path.Path
}

var (
	_ planmodifier.String  = unlessChanged{}
	_ planmodifier.Object  = unlessChanged{}
	_ planmodifier.List    = unlessChanged{}
	_ planmodifier.Dynamic = unlessChanged{}
)

func (m unlessChanged) Description(context.Context) string {
	return "Keeps the prior value while the attributes it is rendered from do not change."
}

func (m unlessChanged) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

// keep reports whether the prior value carries over: an update, a planned
// unknown, a known non-null prior value, and every input unchanged.
func (m unlessChanged) keep(
	ctx context.Context,
	plan tfsdk.Plan,
	state tfsdk.State,
	planValue, stateValue attr.Value,
) bool {
	if state.Raw.IsNull() || plan.Raw.IsNull() || !planValue.IsUnknown() ||
		stateValue.IsNull() || stateValue.IsUnknown() {
		return false
	}
	for _, p := range m.inputs(ctx, plan) {
		planned, known := knownValueAt(ctx, plan, p)
		if !known {
			return false
		}
		prior, known := knownValueAt(ctx, state, p)
		if !known || !sameAttrContent(ctx, planned, prior) {
			return false
		}
	}
	return true
}

func (m unlessChanged) PlanModifyString(
	ctx context.Context,
	req planmodifier.StringRequest,
	resp *planmodifier.StringResponse,
) {
	if m.keep(ctx, req.Plan, req.State, req.PlanValue, req.StateValue) {
		resp.PlanValue = req.StateValue
	}
}

func (m unlessChanged) PlanModifyObject(
	ctx context.Context,
	req planmodifier.ObjectRequest,
	resp *planmodifier.ObjectResponse,
) {
	if m.keep(ctx, req.Plan, req.State, req.PlanValue, req.StateValue) {
		resp.PlanValue = req.StateValue
	}
}

func (m unlessChanged) PlanModifyList(
	ctx context.Context,
	req planmodifier.ListRequest,
	resp *planmodifier.ListResponse,
) {
	if m.keep(ctx, req.Plan, req.State, req.PlanValue, req.StateValue) {
		resp.PlanValue = req.StateValue
	}
}

func (m unlessChanged) PlanModifyDynamic(
	ctx context.Context,
	req planmodifier.DynamicRequest,
	resp *planmodifier.DynamicResponse,
) {
	if m.keep(ctx, req.Plan, req.State, req.PlanValue, req.StateValue) {
		resp.PlanValue = req.StateValue
	}
}

// attributeReader is a tfsdk.Plan or tfsdk.State.
type attributeReader interface {
	GetAttribute(ctx context.Context, p path.Path, target any) diag.Diagnostics
}

// knownValueAt reads the value at p, walking from the root so an unknown
// parent is seen as unknown rather than read through as null. known is
// false for a value that is not wholly known or cannot be read.
func knownValueAt(ctx context.Context, data attributeReader, p path.Path) (attr.Value, bool) {
	var chain []path.Path
	for q := p; len(q.Steps()) > 0; q = q.ParentPath() {
		chain = append([]path.Path{q}, chain...)
	}
	var v attr.Value
	for _, q := range chain {
		if d := data.GetAttribute(ctx, q, &v); d.HasError() || v == nil {
			return nil, false
		}
		if v.IsUnknown() {
			return v, false
		}
		if v.IsNull() && !q.Equal(p) {
			// Every attribute below a null parent is null.
			return v, true
		}
	}
	return v, fullyKnown(ctx, v)
}

// fullyKnown reports whether v holds no unknown value at any depth.
func fullyKnown(ctx context.Context, v attr.Value) bool {
	tf, err := v.ToTerraformValue(ctx)
	return err == nil && tf.IsFullyKnown()
}

// keepPlannedObservations sets, in an update's new state, each named
// observation the plan knows to its planned value, so the update returns
// exactly what was planned; those the plan has unknown keep what the update
// read. Called after the update set its state.
//
// last_operation is always among them. It is planned unknown for every
// update but one: Terraform plans an update for a dynamic value whose type
// alone changed (a tuple read back where the configuration has a list),
// which the framework compares as no change, so the plan carries the prior
// last_operation as known; a new one would be an inconsistent result.
func keepPlannedObservations(
	ctx context.Context,
	plan tfsdk.Plan,
	state *tfsdk.State,
	names ...string,
) diag.Diagnostics {
	var diags diag.Diagnostics
	for _, name := range append(names, "last_operation") {
		var planned attr.Value
		diags.Append(plan.GetAttribute(ctx, path.Root(name), &planned)...)
		if diags.HasError() {
			return diags
		}
		if planned == nil || !fullyKnown(ctx, planned) {
			continue
		}
		diags.Append(state.SetAttribute(ctx, path.Root(name), planned)...)
	}
	return diags
}
