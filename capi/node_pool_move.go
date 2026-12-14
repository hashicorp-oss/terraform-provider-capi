// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

// MoveState moves a topology-mode capi_machine_deployment into a pool
// (`moved { from = capi_machine_deployment.x  to = capi_node_pool.x }`).
// The state keeps the group's identity, class, count and rollout; machines,
// variant and the Talos overrides are left for the next plan to show added.
// The state is marked imported, so the first update takes the entry over,
// releasing the group's own field manager.
func (r *nodePoolResource) MoveState(ctx context.Context) []resource.StateMover {
	var source resource.SchemaResponse
	(&machineDeploymentResource{}).Schema(ctx, resource.SchemaRequest{}, &source)
	return []resource.StateMover{
		{
			SourceSchema: &source.Schema,
			StateMover: func(ctx context.Context, req resource.MoveStateRequest, resp *resource.MoveStateResponse) {
				moveFromNodeGroup(ctx, source.Schema, req, resp)
			},
		},
	}
}

// movableNodeGroupVersion is the oldest capi_machine_deployment state a move
// reads: version 0 named the cluster by a string.
const movableNodeGroupVersion = 1

func moveFromNodeGroup(
	ctx context.Context,
	source schema.Schema,
	req resource.MoveStateRequest,
	resp *resource.MoveStateResponse,
) {
	if req.SourceTypeName != "capi_machine_deployment" {
		return // not ours: another mover, or none
	}
	// Version 1 differs from the current one only in the cluster reference
	// (a connection where the token now is); the framework decodes it with the
	// current schema, the connection ignored and the token fields null, which
	// is what upgradeRefConnectionJSON makes of it.
	if req.SourceSchemaVersion < movableNodeGroupVersion ||
		req.SourceSchemaVersion > source.Version || req.SourceState == nil {
		resp.Diagnostics.AddError(
			"Cannot move this capi_machine_deployment",
			fmt.Sprintf(
				"Its state is at schema version %d; this provider moves versions %d to %d. "+
					"Apply once with capi_machine_deployment so its state upgrades, then move it.",
				req.SourceSchemaVersion, movableNodeGroupVersion, source.Version,
			),
		)
		return
	}
	var group machineDeploymentResourceModel
	resp.Diagnostics.Append(req.SourceState.Get(ctx, &group)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var class nodeGroupClassModel
	if !group.Class.IsNull() {
		resp.Diagnostics.Append(group.Class.As(ctx, &class, basetypes.ObjectAsOptions{})...)
	}
	if group.Class.IsNull() || class.Name.ValueString() == "" {
		id := fmt.Sprintf("%s/%s/%s",
			clusterRefNamespace(ctx, group.Cluster),
			clusterRefName(ctx, group.Cluster),
			group.Name.ValueString())
		resp.Diagnostics.AddError(
			"Cannot move a direct-mode capi_machine_deployment",
			"A node pool is a worker class of the cluster's ClusterClass; this group is a "+
				"MachineDeployment of its own. Remove it from state (a removed block with "+
				"destroy = false), destroy it once the pool replaces it, or import the pool "+
				"from a topology entry: terraform import capi_node_pool.<name> "+id,
		)
		return
	}

	m := nullNodePoolModel()
	m.ID = group.ID
	m.Cluster = group.Cluster
	m.Name = group.Name
	m.Class = types.StringValue(class.Name.ValueString())
	m.Replicas = group.Replicas
	m.Autoscaling = group.Autoscaling
	m.Rollout = group.Rollout
	m.ObjectName = group.ObjectName
	if !group.Timeouts.IsNull() {
		m.Timeouts = group.Timeouts
	}
	resp.Diagnostics.Append(resp.TargetState.Set(ctx, &m)...)
	resp.Diagnostics.Append(setIdentity(ctx, resp.TargetIdentity, nodePoolIdentity(ctx, &m))...)
	resp.Diagnostics.Append(markImported(ctx, resp.TargetPrivate)...)
}
