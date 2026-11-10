// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// A refresh of capi_cluster reads back the inputs the Cluster object (and,
// in direct mode, its control-plane object) carries: `kubernetes_version`,
// `control_plane.replicas`, `network` and `variables`. Without it an edit
// out of band ("No changes") was re-applied by the next unrelated update
// with no plan line, and the control-plane rollout warning, which compares
// the plan with the state, could never fire for it. What a refresh writes
// is projected onto what the configuration set: a network block or a
// variable the configuration leaves out is a controller's or the class's
// default, never drift, and a configured value equal by content keeps its
// spelling. The specs on hash-named templates (`machine_spec`,
// `infrastructure.spec`, `control_plane.spec`, `class`) are out of scope:
// their rotation is already a plan effect.

// refreshInputs rewrites, in data, each input the live Cluster disagrees
// with. Only a cluster whose create finished (phase ready) is the truth.
func refreshInputs(
	ctx context.Context,
	data *clusterResourceModel,
	live *capi.LiveInputs,
) diag.Diagnostics {
	var diags diag.Diagnostics
	if live == nil {
		return diags
	}
	if v := data.KubernetesVersion; live.KubernetesVersion != "" && !v.IsNull() &&
		!v.IsUnknown() && v.ValueString() != live.KubernetesVersion {
		data.KubernetesVersion = types.StringValue(live.KubernetesVersion)
	}
	diags.Append(refreshControlPlaneReplicas(ctx, data, live)...)
	diags.Append(refreshNetwork(ctx, data, live.Network)...)
	diags.Append(refreshVariables(data, live)...)
	return diags
}

// refreshControlPlaneReplicas rewrites a configured replica count the
// control plane disagrees with; an unset one is the controller's default.
func refreshControlPlaneReplicas(
	ctx context.Context,
	data *clusterResourceModel,
	live *capi.LiveInputs,
) diag.Diagnostics {
	var diags diag.Diagnostics
	if live.ControlPlaneReplicas == nil || data.ControlPlane.IsNull() ||
		data.ControlPlane.IsUnknown() {
		return diags
	}
	var cp controlPlaneSpecModel
	diags.Append(data.ControlPlane.As(ctx, &cp, basetypes.ObjectAsOptions{})...)
	if diags.HasError() || cp.Replicas.IsNull() || cp.Replicas.IsUnknown() ||
		cp.Replicas.ValueInt64() == *live.ControlPlaneReplicas {
		return diags
	}
	cp.Replicas = types.Int64Value(*live.ControlPlaneReplicas)
	obj, d := types.ObjectValueFrom(ctx, controlPlaneSpecAttrTypes(), cp)
	diags.Append(d...)
	if !diags.HasError() {
		data.ControlPlane = obj
	}
	return diags
}

// refreshNetwork rewrites each configured member of `network` the Cluster
// disagrees with, member by member, so the members the configuration leaves
// null stay null.
func refreshNetwork(
	ctx context.Context,
	data *clusterResourceModel,
	live capi.NetworkConfig,
) diag.Diagnostics {
	var diags diag.Diagnostics
	if data.Network.IsNull() || data.Network.IsUnknown() {
		return diags
	}
	var configured, want clusterNetworkModel
	diags.Append(data.Network.As(ctx, &configured, basetypes.ObjectAsOptions{})...)
	liveObj, d := networkFromLive(ctx, live)
	diags.Append(d...)
	if diags.HasError() {
		return diags
	}
	if liveObj.IsNull() {
		liveObj = types.ObjectValueMust(clusterNetworkAttrTypes(), map[string]attr.Value{
			"control_plane_endpoint": types.ObjectNull(endpointAttrTypes()),
			"pods":                   types.ObjectNull(networkRangesAttrTypes()),
			"services":               types.ObjectNull(networkRangesAttrTypes()),
			"service_domain":         types.StringNull(),
		})
	}
	diags.Append(liveObj.As(ctx, &want, basetypes.ObjectAsOptions{})...)
	if diags.HasError() {
		return diags
	}
	changed := false
	member := func(configured, live attr.Value) attr.Value {
		if configured.IsNull() || configured.IsUnknown() || sameInput(configured, live) {
			return configured
		}
		changed = true
		return live
	}
	out := clusterNetworkModel{
		ControlPlaneEndpoint: objectOf(
			member(configured.ControlPlaneEndpoint, want.ControlPlaneEndpoint),
		),
		Pods:          objectOf(member(configured.Pods, want.Pods)),
		Services:      objectOf(member(configured.Services, want.Services)),
		ServiceDomain: stringOf(member(configured.ServiceDomain, want.ServiceDomain)),
	}
	if !changed {
		return diags
	}
	obj, d := types.ObjectValueFrom(ctx, clusterNetworkAttrTypes(), out)
	diags.Append(d...)
	if !diags.HasError() {
		data.Network = obj
	}
	return diags
}

func objectOf(v attr.Value) types.Object {
	o, _ := v.(types.Object)
	return o
}

func stringOf(v attr.Value) types.String {
	s, _ := v.(types.String)
	return s
}

// refreshVariables rewrites the configured topology variables the Cluster
// disagrees with, projected onto the configured names: a variable the class
// defaulted into spec.topology.variables is not drift, one the
// configuration sets and the Cluster lost or changed is.
func refreshVariables(data *clusterResourceModel, live *capi.LiveInputs) diag.Diagnostics {
	var diags diag.Diagnostics
	if !live.Topology || data.Variables.IsNull() || data.Variables.IsUnknown() {
		return diags
	}
	configured, d := dynamicToMap(data.Variables)
	diags.Append(d...)
	if diags.HasError() || len(configured) == 0 {
		return diags
	}
	projected := projectSubset(configured, live.Variables)
	if subsetEqual(configured, live.Variables) {
		return diags
	}
	v, d := dynamicFromGo(projected)
	diags.Append(d...)
	if !diags.HasError() {
		data.Variables = v
	}
	return diags
}
