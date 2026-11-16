// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// tuningPaths are the attributes an update may change without applying
// anything: the bootstrap settings a finished create no longer uses and the
// operation budgets, plus what every planned update renders anew.
var tuningPaths = []*tftypes.AttributePath{
	tftypes.NewAttributePath().WithAttributeName("management").WithAttributeName("bootstrap"),
	tftypes.NewAttributePath().WithAttributeName("timeouts"),
	tftypes.NewAttributePath().WithAttributeName("last_operation"),
}

// tuningOnlyUpdate reports an update of a finished cluster (phase ready, not
// an import's first update) whose plan differs from the state only under
// tuningPaths: the new values are recorded and the workflow is skipped.
func tuningOnlyUpdate(
	ctx context.Context,
	req resource.UpdateRequest,
	state *clusterResourceModel,
	imported bool,
) (bool, diag.Diagnostics) {
	if imported {
		return false, nil
	}
	status := extractStatus(ctx, state)
	if status == nil || status.Phase.ValueString() != string(capi.PhaseReady) {
		return false, nil
	}
	return tuningOnly(req.Plan, req.State)
}

// tuningOnly compares a plan with a state with tuningPaths blanked out.
func tuningOnly(plan tfsdk.Plan, state tfsdk.State) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	only, err := equalExcept(plan.Raw, state.Raw, tuningPaths)
	if err != nil {
		diags.AddError("Comparing the plan with the state", err.Error())
	}
	return only, diags
}
