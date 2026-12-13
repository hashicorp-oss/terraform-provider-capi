// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// `timeouts` are operation budgets: they render nothing, so a change to them
// alone must change nothing else. Terraform still plans the update (the
// attribute is the configuration's and its new value has to be recorded),
// but that update is the smallest one possible: the plan carries every
// computed attribute over from the state, `last_operation` included (it has
// no plan modifier, so any update planned it unknown, and
// capi_machine_deployment's `version` with it), and the update records the
// planned values without opening a connection, applying, waiting or taking
// fields over. An import's marker stays for the first update that applies.
//
// `cluster` is the same kind of input on the object resources: it says how
// the management cluster is reached, not what is applied to it. A change to
// it that does not replace the resource (the connection; on capi_object the
// name and namespace too) is recorded the same way: an import that connected
// through a kubeconfig context where the configuration passes
// capi_cluster.<name>.ref, a sensitivity mark, a moved kubeconfig, a
// rotated token. A reference whose name or namespace is not known until
// apply is the exception: its cluster is being created or replaced, and the
// object has to be applied to it (sameClusterPlanned). A recorded
// connection that reaches another management cluster shows on the next
// refresh, where the object is not found and the plan creates it.

// recordOnlyPaths are what a record-only update may differ from the state
// in: the budgets, and how the management cluster is reached.
var recordOnlyPaths = []*tftypes.AttributePath{
	tftypes.NewAttributePath().WithAttributeName("timeouts"),
	recordOnlyCluster,
}

// recordOnlyCluster is the cluster reference of the object resources.
var recordOnlyCluster = tftypes.NewAttributePath().WithAttributeName("cluster")

// equalExcept compares two values of one schema with the attributes at
// paths blanked out.
func equalExcept(a, b tftypes.Value, paths []*tftypes.AttributePath) (bool, error) {
	blank := func(v tftypes.Value) (tftypes.Value, error) {
		return tftypes.Transform(
			v,
			func(p *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
				for _, t := range paths {
					if p.Equal(t) {
						return tftypes.NewValue(v.Type(), nil), nil
					}
				}
				return v, nil
			},
		)
	}
	a, err := blank(a)
	if err != nil {
		return false, err
	}
	b, err = blank(b)
	if err != nil {
		return false, err
	}
	return a.Equal(b), nil
}

// carryComputedOver returns plan with every unknown value the configuration
// does not set replaced by the state's: what a provider decides when no
// input changed. An unknown the configuration itself carries (a reference to
// a value not known yet) is an input and stays unknown.
func carryComputedOver(plan, state, config tftypes.Value) (tftypes.Value, error) {
	return tftypes.Transform(
		plan,
		func(p *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
			if v.IsKnown() {
				return v, nil
			}
			if c, _, err := tftypes.WalkAttributePath(config, p); err == nil {
				if cv, ok := c.(tftypes.Value); ok && !cv.IsNull() {
					return v, nil
				}
			}
			s, _, err := tftypes.WalkAttributePath(state, p)
			if err != nil {
				return v, nil //nolint:nilerr // No prior value at this path: it stays unknown.
			}
			if sv, ok := s.(tftypes.Value); ok {
				return sv, nil
			}
			return v, nil
		},
	)
}

// timeoutsOnlyPlan returns the plan of an update that changes `timeouts` and
// `cluster` alone, its computed attributes carried over from the state, and
// whether the plan is one. Anything else that differs (an input, an unknown
// the configuration carries, a cluster not known yet) makes it an ordinary
// update.
func timeoutsOnlyPlan(plan, state, config tftypes.Value) (tftypes.Value, bool, error) {
	if plan.IsNull() || state.IsNull() || plan.Equal(state) {
		return plan, false, nil
	}
	if !sameClusterPlanned(plan, state) {
		return plan, false, nil
	}
	kept, err := carryComputedOver(plan, state, config)
	if err != nil {
		return plan, false, err
	}
	only, err := equalExcept(kept, state, recordOnlyPaths)
	if err != nil || !only {
		return plan, false, err
	}
	return kept, true, nil
}

// sameClusterPlanned reports whether the planned cluster reference is the
// state's cluster: fully known, or with its name and namespace known and
// equal to the state's (B4: capi_cluster plans its ref with only the token
// unknown on an update). A name or namespace not known until apply, or a
// reference unknown as a whole, is a cluster being created or replaced.
func sameClusterPlanned(plan, state tftypes.Value) bool {
	c, _, err := tftypes.WalkAttributePath(plan, recordOnlyCluster)
	if err != nil {
		return true // no cluster attribute
	}
	cv, ok := c.(tftypes.Value)
	if !ok || cv.IsFullyKnown() {
		return true
	}
	for _, field := range []string{"name", "namespace"} {
		p := recordOnlyCluster.WithAttributeName(field)
		planned, _, err := tftypes.WalkAttributePath(plan, p)
		if err != nil {
			return false
		}
		prior, _, err := tftypes.WalkAttributePath(state, p)
		if err != nil {
			return false
		}
		pv, okP := planned.(tftypes.Value)
		sv, okS := prior.(tftypes.Value)
		if !okP || !okS || !pv.IsKnown() || pv.IsNull() || !pv.Equal(sv) {
			return false
		}
	}
	return true
}

// planTimeoutsOnly is the ModifyPlan of the object resources: an update that
// changes `timeouts` and `cluster` alone plans every computed attribute as
// the state has it. A plan that replaces the resource (another cluster name
// or namespace, where those are its identity) is left as it is.
func planTimeoutsOnly(
	_ context.Context,
	req resource.ModifyPlanRequest,
	resp *resource.ModifyPlanResponse,
) {
	if len(resp.RequiresReplace) > 0 {
		return
	}
	kept, only, err := timeoutsOnlyPlan(resp.Plan.Raw, req.State.Raw, req.Config.Raw)
	if err != nil {
		resp.Diagnostics.AddError("Comparing the plan with the state", err.Error())
		return
	}
	if only {
		resp.Plan.Raw = kept
	}
}

// timeoutsOnlyUpdate reports an update whose plan differs from the state in
// `timeouts` and `cluster` alone (planTimeoutsOnly planned the rest as the
// state has it): the update records the plan and applies nothing.
func timeoutsOnlyUpdate(plan tfsdk.Plan, state tfsdk.State) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	if plan.Raw.IsNull() || state.Raw.IsNull() {
		return false, diags
	}
	only, err := equalExcept(plan.Raw, state.Raw, recordOnlyPaths)
	if err != nil {
		diags.AddError("Comparing the plan with the state", err.Error())
	}
	return only, diags
}
