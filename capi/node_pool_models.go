// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// nodePoolResourceModel is the capi_node_pool model. Its state is its
// configuration plus id and object_name (design §6: intent only).
type nodePoolResourceModel struct {
	ID              types.String   `tfsdk:"id"`
	Cluster         types.Object   `tfsdk:"cluster"` // clusterRefModel
	Name            types.String   `tfsdk:"name"`
	Class           types.String   `tfsdk:"class"`
	Variant         types.String   `tfsdk:"variant"`
	AllowDiscovered types.Bool     `tfsdk:"allow_discovered"`
	Machines        types.Map      `tfsdk:"machines"` // stackMachineModel
	Talos           types.Object   `tfsdk:"talos"`    // poolTalosModel
	Replicas        types.Int64    `tfsdk:"replicas"`
	Autoscaling     types.Object   `tfsdk:"autoscaling"`  // autoscalingModel
	Rollout         types.Object   `tfsdk:"rollout"`      // rolloutModel
	HealthCheck     types.Object   `tfsdk:"health_check"` // stackHealthCheckModel
	Deletion        types.Object   `tfsdk:"deletion"`     // stackDeletionModel
	Overrides       types.Dynamic  `tfsdk:"overrides"`
	ObjectName      types.String   `tfsdk:"object_name"`
	Timeouts        timeouts.Value `tfsdk:"timeouts"`
}

// nullNodePoolModel is a model with every attribute null, for models built
// outside a configuration (import, tests).
func nullNodePoolModel() nodePoolResourceModel {
	return nodePoolResourceModel{
		ID:              types.StringNull(),
		Cluster:         types.ObjectNull(clusterRefAttrTypes()),
		Name:            types.StringNull(),
		Class:           types.StringNull(),
		Variant:         types.StringNull(),
		AllowDiscovered: types.BoolNull(),
		Machines:        types.MapNull(types.ObjectType{AttrTypes: stackMachineAttrTypes()}),
		Talos:           types.ObjectNull(poolTalosAttrTypes()),
		Replicas:        types.Int64Null(),
		Autoscaling:     types.ObjectNull(autoscalingAttrTypes()),
		Rollout:         types.ObjectNull(rolloutAttrTypes()),
		HealthCheck:     types.ObjectNull(stackHealthCheckAttrTypes()),
		Deletion:        types.ObjectNull(stackDeletionAttrTypes()),
		Overrides:       types.DynamicNull(),
		ObjectName:      types.StringNull(),
		Timeouts:        timeoutsNullValue(),
	}
}
