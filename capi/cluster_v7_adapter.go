// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// The engine side of capi_cluster still runs on the schema-6 shape
// (clusterV6Model): the RPCs decode the schema-7 model and convert. What
// schema 7 does not carry is null in the conversion (class, variables,
// inventory, last_operation); the stack renders through the engine from
// Task 16 on, and each later task replaces a piece of this file.

// objectAttrs is an object's attributes, nil when it is null or unknown.
func objectAttrs(o types.Object) map[string]attr.Value {
	if o.IsNull() || o.IsUnknown() {
		return nil
	}
	return o.Attributes()
}

// v6FromV7 is the schema-6 model the engine runs on for m.
func v6FromV7(ctx context.Context, m *clusterResourceModel) (*clusterV6Model, diag.Diagnostics) {
	var diags diag.Diagnostics
	out := &clusterV6Model{
		Name:               m.Name,
		Namespace:          m.Namespace,
		KubernetesVersion:  m.KubernetesVersion,
		Id:                 m.ID,
		Ref:                m.Ref,
		ProviderSecrets:    m.ProviderSecrets,
		Class:              types.ObjectNull(classAttrTypes()),
		Variables:          types.DynamicNull(),
		Manifests:          m.Manifests,
		Inventory:          types.ObjectNull(inventoryAttrTypes()),
		DeletionProtection: m.DeletionProtection,
		LastOperation:      types.ObjectNull(lastOperationAttrTypes()),
		Timeouts:           m.Timeouts,
	}
	var d diag.Diagnostics
	out.Network, d = v6Network(m.Network)
	diags.Append(d...)
	infra, cp, d := v6Stack(m)
	diags.Append(d...)
	out.Infrastructure, out.ControlPlane = infra, cp
	out.Management, d = v6Management(ctx, m)
	diags.Append(d...)
	out.Wait, d = types.ObjectValue(waitAttrTypes(), map[string]attr.Value{
		"conditions": types.ListValueMust(
			types.StringType, []attr.Value{types.StringValue(stackWaitCondition(m.Stack))},
		),
	})
	diags.Append(d...)
	out.Status, d = v6Status(m)
	diags.Append(d...)
	return out, diags
}

// stackWaitCondition is the Cluster condition a create or update waits for:
// docker_kubeadm renders no CNI, so its nodes never turn Ready and the
// Cluster never reports Available (proof S5); it waits for its first control
// plane instead.
func stackWaitCondition(stack types.Object) string {
	if variant, _ := stackVariant(stack); variant == "docker_kubeadm" {
		return "ControlPlaneInitialized"
	}
	return defaultWaitCondition
}

// v6Network maps network {endpoint, pods, services} onto the schema-6
// network; nodes has no schema-6 counterpart.
func v6Network(n types.Object) (types.Object, diag.Diagnostics) {
	switch {
	case n.IsNull():
		return types.ObjectNull(clusterNetworkAttrTypes()), nil
	case n.IsUnknown():
		return types.ObjectUnknown(clusterNetworkAttrTypes()), nil
	}
	var diags diag.Diagnostics
	ranges := func(v attr.Value) types.Object {
		l, _ := v.(types.List)
		if l.IsNull() {
			return types.ObjectNull(networkRangesAttrTypes())
		}
		o, d := types.ObjectValue(networkRangesAttrTypes(), map[string]attr.Value{"cidr_blocks": l})
		diags.Append(d...)
		return o
	}
	a := n.Attributes()
	o, d := types.ObjectValue(clusterNetworkAttrTypes(), map[string]attr.Value{
		"control_plane_endpoint": a["endpoint"],
		"pods":                   ranges(a["pods"]),
		"services":               ranges(a["services"]),
		"service_domain":         types.StringNull(),
	})
	diags.Append(d...)
	return o, diags
}

// v6Stack is the infrastructure and control_plane a stack variant stands
// for in schema 6: the providers only, with an empty machine template.
func v6Stack(m *clusterResourceModel) (types.Object, types.Object, diag.Diagnostics) {
	variant, known := stackVariant(m.Stack)
	if !known {
		return types.ObjectUnknown(infrastructureSpecAttrTypes()),
			types.ObjectUnknown(controlPlaneSpecAttrTypes()), nil
	}
	if variant == "" {
		return types.ObjectNull(infrastructureSpecAttrTypes()),
			types.ObjectNull(controlPlaneSpecAttrTypes()), nil
	}
	infraProvider, cpProvider := "tinkerbell", "talos"
	if variant == "docker_kubeadm" {
		infraProvider, cpProvider = "docker", "kubeadm"
	}
	var diags diag.Diagnostics
	infra, d := types.ObjectValue(infrastructureSpecAttrTypes(), map[string]attr.Value{
		"provider": types.StringValue(infraProvider),
		"kind":     types.StringNull(),
		"spec":     types.DynamicNull(),
	})
	diags.Append(d...)
	replicas := types.Int64Null()
	if a := objectAttrs(m.ControlPlane); a != nil {
		replicas, _ = a["replicas"].(types.Int64)
	} else if m.ControlPlane.IsUnknown() {
		replicas = types.Int64Unknown()
	}
	cp, d := types.ObjectValue(controlPlaneSpecAttrTypes(), map[string]attr.Value{
		"provider":       types.StringValue(cpProvider),
		"kind":           types.StringNull(),
		"replicas":       replicas,
		"infrastructure": types.ObjectNull(templateRefAttrTypes()),
		"machine_spec": types.DynamicValue(
			types.ObjectValueMust(map[string]attr.Type{}, map[string]attr.Value{}),
		),
		"spec": types.DynamicNull(),
	})
	diags.Append(d...)
	return infra, cp, diags
}

// v6Management is management for schema 6: a management.cluster reference
// is an external cluster; no management is self-managed, through
// bootstrap when it is set.
func v6Management(
	ctx context.Context,
	m *clusterResourceModel,
) (types.Object, diag.Diagnostics) {
	if m.Management.IsUnknown() {
		return types.ObjectUnknown(managementAttrTypes()), nil
	}
	var diags diag.Diagnostics
	mgmt := nullManagement()
	mgmt.Providers = m.Providers
	if a := objectAttrs(m.Management); a != nil && !a["cluster"].IsNull() {
		mgmt.Cluster, _ = a["cluster"].(types.Object)
	} else {
		mgmt.SelfManaged = types.BoolValue(true)
		bs, d := v6Bootstrap(m)
		diags.Append(d...)
		mgmt.Bootstrap = bs
	}
	o, d := types.ObjectValueFrom(ctx, managementAttrTypes(), mgmt)
	diags.Append(d...)
	return o, diags
}

// v6Bootstrap is management.bootstrap for schema 6: coreos with its machine
// named, else a kind bootstrap.
func v6Bootstrap(m *clusterResourceModel) (types.Object, diag.Diagnostics) {
	if m.Bootstrap.IsNull() {
		return types.ObjectNull(managementBootstrapAttrTypes()), nil
	}
	if m.Bootstrap.IsUnknown() {
		return types.ObjectUnknown(managementBootstrapAttrTypes()), nil
	}
	var diags diag.Diagnostics
	b := m.Bootstrap.Attributes()
	attrs := map[string]attr.Value{
		"type":       types.StringValue("kind"),
		"machine":    types.StringNull(),
		"kind":       types.ObjectNull(kindBootstrapAttrTypes()),
		"on_failure": b["on_failure"],
		"boot":       types.ObjectNull(bootAttrTypes()),
		"kairos":     types.ObjectNull(kairosAttrTypes()),
		"coreos":     types.ObjectNull(coreosAttrTypes()),
		"addons":     types.ObjectNull(bootstrapAddonsAttrTypes()),
	}
	if coreos, _ := b["coreos"].(types.Object); coreos.IsUnknown() {
		attrs["type"] = types.StringUnknown()
	} else if c := objectAttrs(coreos); c != nil {
		attrs["type"] = types.StringValue("coreos")
		attrs["boot"] = c["boot"]
		machine := types.StringNull()
		if mc, _ := c["machine"].(types.Object); mc.IsUnknown() {
			machine = types.StringUnknown()
		} else if ma := objectAttrs(mc); ma != nil {
			machine, _ = ma["name"].(types.String)
		}
		attrs["machine"] = machine
		rest := map[string]attr.Value{}
		for k := range coreosAttrTypes() {
			rest[k] = c[k]
		}
		o, d := types.ObjectValue(coreosAttrTypes(), rest)
		diags.Append(d...)
		attrs["coreos"] = o
	}
	o, d := types.ObjectValue(managementBootstrapAttrTypes(), attrs)
	diags.Append(d...)
	return o, diags
}

// v6Status carries phase, endpoint and ca_certificate as schema 6's status:
// unknown while the phase is, null when none is recorded.
func v6Status(m *clusterResourceModel) (types.Object, diag.Diagnostics) {
	if m.Phase.IsUnknown() {
		return types.ObjectUnknown(statusAttrTypes()), nil
	}
	if m.Phase.IsNull() && m.Endpoint.IsNull() && m.CACertificate.IsNull() {
		return types.ObjectNull(statusAttrTypes()), nil
	}
	known := func(s types.String) types.String {
		if s.IsUnknown() {
			return types.StringNull()
		}
		return s
	}
	return types.ObjectValue(statusAttrTypes(), map[string]attr.Value{
		"phase":             m.Phase,
		"error":             types.StringNull(),
		"endpoint":          known(m.Endpoint),
		"ca_certificate":    known(m.CACertificate),
		"description":       types.StringNull(),
		"bootstrap_cluster": types.StringNull(),
		"conditions":        types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
	})
}

// v7FromV6 writes back onto m what the engine computed: id, ref,
// provider_secrets, the phase, endpoint and CA certificate. The inputs are
// m's own (Read refreshes them on m, cluster_drift.go).
func v7FromV6(m *clusterResourceModel, from *clusterV6Model) {
	m.ID = from.Id
	m.Ref = from.Ref
	m.ProviderSecrets = from.ProviderSecrets
	m.Phase, m.Endpoint, m.CACertificate = types.StringNull(), types.StringNull(), types.StringNull()
	if a := objectAttrs(from.Status); a != nil {
		m.Phase, _ = a["phase"].(types.String)
		m.Endpoint, _ = a["endpoint"].(types.String)
		m.CACertificate, _ = a["ca_certificate"].(types.String)
	}
}

// getV6 decodes a schema-7 state or plan and converts it.
func getV6(
	ctx context.Context,
	get func(context.Context, any) diag.Diagnostics,
) (*clusterResourceModel, *clusterV6Model, diag.Diagnostics) {
	var m clusterResourceModel
	diags := get(ctx, &m)
	if diags.HasError() {
		return nil, nil, diags
	}
	v6, d := v6FromV7(ctx, &m)
	diags.Append(d...)
	return &m, v6, diags
}

// setV7 writes m, with what from computed, into state.
func setV7(
	ctx context.Context,
	state *tfsdk.State,
	m *clusterResourceModel,
	from *clusterV6Model,
) diag.Diagnostics {
	v7FromV6(m, from)
	return state.Set(ctx, m)
}
