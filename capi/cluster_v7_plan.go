// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// stackVariant names the stack variant an object sets: "" for none, and
// unknown false while the stack is not known.
func stackVariant(stack types.Object) (string, bool) {
	if stack.IsUnknown() {
		return "", false
	}
	if stack.IsNull() {
		return "", true
	}
	for _, name := range []string{"tinkerbell_talos", "docker_kubeadm"} {
		v, ok := stack.Attributes()[name]
		if !ok {
			continue
		}
		if v.IsUnknown() {
			return "", false
		}
		if !v.IsNull() {
			return name, true
		}
	}
	return "", true
}

// stackVariantRequiresReplace replaces the cluster when the stack variant
// changes; a change within one variant is in place.
func stackVariantRequiresReplace() planmodifier.Object {
	return stackVariantModifier{}
}

type stackVariantModifier struct{}

func (stackVariantModifier) Description(context.Context) string {
	return "Switching between stack variants replaces the cluster."
}

func (m stackVariantModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (stackVariantModifier) PlanModifyObject(
	_ context.Context,
	req planmodifier.ObjectRequest,
	resp *planmodifier.ObjectResponse,
) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	prior, priorKnown := stackVariant(req.StateValue)
	planned, plannedKnown := stackVariant(req.PlanValue)
	if priorKnown && plannedKnown && prior != "" && planned != prior {
		resp.RequiresReplace = true
	}
}

// replicasFromMachines plans control_plane.replicas as the number of
// control_plane.machines when the configuration leaves it unset, and 1 when
// there are no machines (a docker_kubeadm control plane).
func replicasFromMachines() planmodifier.Int64 {
	return replicasFromMachinesModifier{}
}

type replicasFromMachinesModifier struct{}

func (replicasFromMachinesModifier) Description(context.Context) string {
	return "Defaults to the number of control-plane machines, else 1."
}

func (m replicasFromMachinesModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (replicasFromMachinesModifier) PlanModifyInt64(
	ctx context.Context,
	req planmodifier.Int64Request,
	resp *planmodifier.Int64Response,
) {
	if !req.ConfigValue.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var machines types.Map
	if d := req.Plan.GetAttribute(
		ctx, path.Root("control_plane").AtName("machines"), &machines,
	); d.HasError() || machines.IsUnknown() {
		return
	}
	n := int64(len(machines.Elements()))
	if machines.IsNull() || n == 0 {
		n = 1
	}
	resp.PlanValue = types.Int64Value(n)
}

// bootstrapV7RequiresReplace replaces the cluster when a bootstrap still in
// use changes its type (coreos or kind) or its machine: a resume on another
// bootstrap would start a second management cluster. A change once the
// bootstrap is gone (or before one started) is recorded in place.
func bootstrapV7RequiresReplace() planmodifier.Object {
	return objectplanmodifier.RequiresReplaceIf(
		func(
			ctx context.Context,
			req planmodifier.ObjectRequest,
			resp *objectplanmodifier.RequiresReplaceIfFuncResponse,
		) {
			if sameBootstrapV7Identity(req.StateValue, req.PlanValue) {
				return
			}
			var phase types.String
			resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("phase"), &phase)...)
			cp, d := loadCheckpoint(ctx, req.Private)
			resp.Diagnostics.Append(d...)
			if resp.Diagnostics.HasError() {
				return
			}
			stopped := !phase.IsNull() && !phase.IsUnknown() && phase.ValueString() != "" &&
				phase.ValueString() != string(capi.PhaseReady)
			resp.RequiresReplace = stopped && !cp.Done(capi.StepBootstrapDeleted)
		},
		"Changing the type or machine of a bootstrap still in use requires replacing the cluster.",
		"Changing the type or machine of a bootstrap still in use requires replacing the cluster.",
	)
}

// bootstrapV7Identity is a bootstrap block's type (coreos, else kind) and
// machine name; not known while either is unknown.
func bootstrapV7Identity(obj types.Object) (typ, machine string, known bool) {
	if obj.IsNull() {
		return bootstrapTypeKind, "", true
	}
	if obj.IsUnknown() {
		return "", "", false
	}
	coreos, _ := obj.Attributes()["coreos"].(types.Object)
	switch {
	case coreos.IsUnknown():
		return "", "", false
	case coreos.IsNull():
		return bootstrapTypeKind, "", true
	}
	m, _ := coreos.Attributes()["machine"].(types.Object)
	if m.IsUnknown() {
		return "", "", false
	}
	if m.IsNull() {
		return bootstrapTypeCoreOS, "", true
	}
	name, _ := m.Attributes()["name"].(types.String)
	if name.IsUnknown() {
		return "", "", false
	}
	return bootstrapTypeCoreOS, name.ValueString(), true
}

// sameBootstrapV7Identity reports two bootstrap blocks naming the same
// bootstrap, both known.
func sameBootstrapV7Identity(a, b types.Object) bool {
	at, am, aok := bootstrapV7Identity(a)
	bt, bm, bok := bootstrapV7Identity(b)
	return aok && bok && at == bt && am == bm
}
