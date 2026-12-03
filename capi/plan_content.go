// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// A dynamic attribute (`spec`, `machine_spec`, `variables`, ...) carries the
// type its value was written with, and Terraform compares a planned value
// with the state by type as well as by content. The same content reaches the
// state under different types: an import and a Read build tuples and
// objects, a configuration passes whatever its expressions produce (a
// variable declared `list(string)`, a `tolist`, a `tomap`). Such a pair
// planned an update that showed no change at all, and the framework, which
// compares the two leniently, planned no computed attribute for it.
//
// Terraform accepts the prior value in place of the configuration's wherever
// the provider says they mean the same, so every ModifyPlan starts with
// keepPriorContent: a dynamic attribute whose planned content equals the
// state's is planned as the state has it.

// keepPriorContent plans the state's value of every dynamic attribute whose
// planned content is the state's, whatever types either was written with.
func keepPriorContent(
	ctx context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	if req.State.Raw.IsNull() || resp.Plan.Raw.IsNull() {
		return
	}
	var kept []string
	planned, err := priorWhereSameContent(
		resp.Plan.Schema.Type().TerraformType(ctx),
		resp.Plan.Raw,
		req.State.Raw,
		tftypes.NewAttributePath(),
		&kept,
	)
	if err != nil {
		resp.Diagnostics.AddError("Comparing the plan with the state", err.Error())
		return
	}
	if len(kept) == 0 {
		return
	}
	tflog.Debug(ctx, "Planned the state's value of inputs whose content is unchanged",
		map[string]any{"attributes": kept})
	resp.Plan.Raw = planned
}

// priorWhereSameContent returns plan with the value of each dynamic
// attribute (by schema, at any depth of single nested attributes) replaced
// by the state's where the two hold the same content under different types,
// and appends the paths it replaced to kept.
func priorWhereSameContent(
	schema tftypes.Type,
	plan, state tftypes.Value,
	at *tftypes.AttributePath,
	kept *[]string,
) (tftypes.Value, error) {
	if !plan.IsKnown() || plan.IsNull() || !state.IsKnown() || state.IsNull() {
		return plan, nil
	}
	if schema.Is(tftypes.DynamicPseudoType) {
		if !plan.Type().Equal(state.Type()) && sameContent(plan, state) {
			*kept = append(*kept, at.String())
			return state, nil
		}
		return plan, nil
	}
	object, ok := schema.(tftypes.Object)
	if !ok {
		// The framework allows no dynamic attribute inside a collection.
		return plan, nil
	}
	var planned, prior map[string]tftypes.Value
	if err := plan.As(&planned); err != nil {
		return plan, err
	}
	if err := state.As(&prior); err != nil {
		return plan, err
	}
	before := len(*kept)
	out := make(map[string]tftypes.Value, len(planned))
	for name, value := range planned {
		typ, declared := object.AttributeTypes[name]
		was, recorded := prior[name]
		if !declared || !recorded {
			out[name] = value
			continue
		}
		v, err := priorWhereSameContent(typ, value, was, at.WithAttributeName(name), kept)
		if err != nil {
			return plan, err
		}
		out[name] = v
	}
	if len(*kept) == before {
		return plan, nil
	}
	return tftypes.NewValue(plan.Type(), out), nil
}

// sameContent reports whether two fully known values hold the same content:
// a list and a tuple with the same elements in the same order are the same,
// as are a map and an object with the same members. A string is never a
// number, a set only ever equals a set, and a null member is not an absent
// one (a null in a spec deletes the field it names).
func sameContent(a, b tftypes.Value) bool {
	if !a.IsKnown() || !b.IsKnown() {
		return false
	}
	if a.IsNull() || b.IsNull() {
		return a.IsNull() && b.IsNull()
	}
	at, bt := a.Type(), b.Type()
	switch {
	case isSequenceType(at) && isSequenceType(bt):
		var av, bv []tftypes.Value
		if a.As(&av) != nil || b.As(&bv) != nil || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !sameContent(av[i], bv[i]) {
				return false
			}
		}
		return true
	case at.Is(tftypes.Set{}) && bt.Is(tftypes.Set{}):
		var av, bv []tftypes.Value
		if a.As(&av) != nil || b.As(&bv) != nil || len(av) != len(bv) {
			return false
		}
		for _, x := range av {
			found := false
			for _, y := range bv {
				if sameContent(x, y) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	case isMappingType(at) && isMappingType(bt):
		var av, bv map[string]tftypes.Value
		if a.As(&av) != nil || b.As(&bv) != nil || len(av) != len(bv) {
			return false
		}
		for name, x := range av {
			y, ok := bv[name]
			if !ok || !sameContent(x, y) {
				return false
			}
		}
		return true
	case at.Is(tftypes.String) && bt.Is(tftypes.String),
		at.Is(tftypes.Number) && bt.Is(tftypes.Number),
		at.Is(tftypes.Bool) && bt.Is(tftypes.Bool):
		return a.Equal(b)
	}
	return false
}

func isSequenceType(t tftypes.Type) bool {
	return t.Is(tftypes.List{}) || t.Is(tftypes.Tuple{})
}

func isMappingType(t tftypes.Type) bool {
	return t.Is(tftypes.Map{}) || t.Is(tftypes.Object{})
}

// sameAttrContent is sameContent for framework values.
func sameAttrContent(ctx context.Context, a, b attr.Value) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.Equal(b) {
		return true
	}
	av, err := a.ToTerraformValue(ctx)
	if err != nil {
		return false
	}
	bv, err := b.ToTerraformValue(ctx)
	if err != nil {
		return false
	}
	return sameContent(av, bv)
}
