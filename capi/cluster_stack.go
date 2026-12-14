// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// defaultRolloutStrategy is control_plane.rollout.strategy when unset.
const defaultRolloutStrategy = "RollingUpdate"

// stackFromModel is the stack a schema-7 cluster renders through, and the
// cluster it renders for.
func stackFromModel(
	ctx context.Context,
	data *clusterResourceModel,
) (capi.Stack, capi.StackCluster, diag.Diagnostics) {
	var diags diag.Diagnostics
	c := capi.StackCluster{
		Name:              data.Name.ValueString(),
		Namespace:         data.Namespace.ValueString(),
		KubernetesVersion: data.KubernetesVersion.ValueString(),
	}
	if c.Namespace == "" {
		c.Namespace = "default"
	}
	network, d := v6Network(data.Network)
	diags.Append(d...)
	c.Network, d = extractNetwork(ctx, &clusterV6Model{Network: network})
	diags.Append(d...)

	var cp controlPlaneV7Model
	if !data.ControlPlane.IsNull() && !data.ControlPlane.IsUnknown() {
		diags.Append(data.ControlPlane.As(ctx, &cp, basetypes.ObjectAsOptions{})...)
	}
	replicas := int64(1)
	switch {
	case !cp.Replicas.IsNull() && !cp.Replicas.IsUnknown():
		replicas = cp.Replicas.ValueInt64()
	case !cp.Machines.IsNull() && !cp.Machines.IsUnknown() && len(cp.Machines.Elements()) > 0:
		replicas = int64(len(cp.Machines.Elements()))
	}
	rollout := defaultRolloutStrategy
	if !cp.Rollout.IsNull() && !cp.Rollout.IsUnknown() {
		var r controlPlaneRolloutModel
		diags.Append(cp.Rollout.As(ctx, &r, basetypes.ObjectAsOptions{})...)
		if s := r.Strategy.ValueString(); s != "" {
			rollout = s
		}
	}
	hc := capi.DefaultControlPlaneHealthCheck()
	diags.Append(readHealthCheck(ctx, cp.HealthCheck, &hc)...)
	deletion := capi.DefaultDeletion()
	diags.Append(readDeletion(ctx, cp.Deletion, &deletion)...)

	variant, _ := stackVariant(data.Stack)
	var stack stackModel
	if variant != "" {
		diags.Append(data.Stack.As(ctx, &stack, basetypes.ObjectAsOptions{})...)
	}
	switch variant {
	case "docker_kubeadm":
		return capi.DockerKubeadmStack{ControlPlane: capi.DockerKubeadmControlPlane{
			Replicas:        replicas,
			RolloutStrategy: rollout,
			HealthCheck:     hc,
			Deletion:        deletion,
		}}, c, diags
	case "tinkerbell_talos":
	default:
		diags.AddAttributeError(
			path.Root("stack"),
			"No stack",
			"Set exactly one of stack.tinkerbell_talos and stack.docker_kubeadm.",
		)
		return nil, c, diags
	}

	var tt tinkerbellTalosModel
	diags.Append(stack.TinkerbellTalos.As(ctx, &tt, basetypes.ObjectAsOptions{})...)
	s := capi.TinkerbellTalosStack{ControlPlane: capi.TinkerbellTalosControlPlane{
		Replicas:        replicas,
		RolloutStrategy: rollout,
		HealthCheck:     hc,
		Deletion:        deletion,
	}}
	if !tt.Talos.IsNull() && !tt.Talos.IsUnknown() {
		var talos stackTalosModel
		diags.Append(tt.Talos.As(ctx, &talos, basetypes.ObjectAsOptions{})...)
		s.Talos.Version = talos.Version.ValueString()
		if !talos.Image.IsNull() && !talos.Image.IsUnknown() {
			img, d := readTalosImage(ctx, talos.Image)
			diags.Append(d...)
			s.Talos.Image = img
		}
		if !talos.ConfigPatches.IsNull() && !talos.ConfigPatches.IsUnknown() {
			diags.Append(talos.ConfigPatches.ElementsAs(ctx, &s.Talos.ConfigPatches, false)...)
		}
	}
	if !tt.Tinkerbell.IsNull() && !tt.Tinkerbell.IsUnknown() {
		var tb stackTinkerbellModel
		diags.Append(tt.Tinkerbell.As(ctx, &tb, basetypes.ObjectAsOptions{})...)
		if !tb.Actions.IsNull() && !tb.Actions.IsUnknown() {
			var a tinkerbellActionsModel
			diags.Append(tb.Actions.As(ctx, &a, basetypes.ObjectAsOptions{})...)
			s.Actions = capi.TinkerbellActions{
				Repository: a.Repository.ValueString(),
				Tag:        a.Tag.ValueString(),
			}
		}
	}
	if pool := addressPoolFromModel(ctx, data, &diags); pool != nil {
		s.Addresses = *pool
	}
	if !data.CNI.IsNull() && !data.CNI.IsUnknown() {
		var cni cniModel
		diags.Append(data.CNI.As(ctx, &cni, basetypes.ObjectAsOptions{})...)
		if !cni.Cilium.IsNull() && !cni.Cilium.IsUnknown() {
			var cilium ciliumModel
			diags.Append(cni.Cilium.As(ctx, &cilium, basetypes.ObjectAsOptions{})...)
			s.CNI = &capi.CiliumCNI{
				Version:    cilium.Version.ValueString(),
				Repository: cilium.Repository.ValueString(),
				Values:     cilium.Values.ValueString(),
			}
		}
	}
	return s, c, diags
}

// addresses is the cluster's addresses block, nil when unset.
func addresses(
	ctx context.Context,
	data *clusterResourceModel,
	diags *diag.Diagnostics,
) *addressesModel {
	if data.Addresses.IsNull() || data.Addresses.IsUnknown() {
		return nil
	}
	var a addressesModel
	diags.Append(data.Addresses.As(ctx, &a, basetypes.ObjectAsOptions{})...)
	return &a
}

// addressPoolFromModel is the existing pool addresses.pool names, nil when
// the cluster names none.
func addressPoolFromModel(
	ctx context.Context,
	data *clusterResourceModel,
	diags *diag.Diagnostics,
) *capi.AddressPool {
	a := addresses(ctx, data, diags)
	if a == nil || a.Pool.IsNull() || a.Pool.IsUnknown() {
		return nil
	}
	var p addressPoolModel
	diags.Append(a.Pool.As(ctx, &p, basetypes.ObjectAsOptions{})...)
	return &capi.AddressPool{
		APIGroup: p.APIGroup.ValueString(),
		Kind:     p.Kind.ValueString(),
		Name:     p.Name.ValueString(),
	}
}

// nodeNetworkFromModel is network.nodes as the seed of a new machine's
// Hardware, nil when unset.
func nodeNetworkFromModel(
	ctx context.Context,
	data *clusterResourceModel,
) (*capi.NetworkSeed, diag.Diagnostics) {
	var diags diag.Diagnostics
	if data.Network.IsNull() || data.Network.IsUnknown() {
		return nil, diags
	}
	var n clusterNetworkV7Model
	diags.Append(data.Network.As(ctx, &n, basetypes.ObjectAsOptions{})...)
	if n.Nodes.IsNull() || n.Nodes.IsUnknown() {
		return nil, diags
	}
	var nodes nodeNetworkModel
	diags.Append(n.Nodes.As(ctx, &nodes, basetypes.ObjectAsOptions{})...)
	seed := capi.NetworkSeed{
		Prefix:  nodes.Prefix.ValueInt64(),
		Gateway: nodes.Gateway.ValueString(),
	}
	if !nodes.Nameservers.IsNull() && !nodes.Nameservers.IsUnknown() {
		diags.Append(nodes.Nameservers.ElementsAs(ctx, &seed.Nameservers, false)...)
	}
	if !nodes.Routes.IsNull() && !nodes.Routes.IsUnknown() {
		var routes []routeModel
		diags.Append(nodes.Routes.ElementsAs(ctx, &routes, false)...)
		for _, r := range routes {
			seed.Routes = append(seed.Routes, capi.Route{
				Destination: r.Destination.ValueString(),
				Gateway:     r.Gateway.ValueString(),
			})
		}
	}
	return &seed, diags
}

// stackOverridesFromModel reads overrides by template.
func stackOverridesFromModel(data *clusterResourceModel) (capi.StackOverrides, diag.Diagnostics) {
	var out capi.StackOverrides
	var diags diag.Diagnostics
	if data.Overrides.IsNull() || data.Overrides.IsUnknown() {
		return out, diags
	}
	patches, d := dynamicToPatch(data.Overrides)
	diags.Append(d...)
	for k, v := range patches {
		m, ok := v.(map[string]any)
		if !ok && v != nil {
			diags.AddAttributeError(
				path.Root("overrides").AtName(k),
				"Invalid override",
				fmt.Sprintf("overrides.%s is a merge patch of the template object.", k),
			)
			continue
		}
		switch k {
		case "cluster_template":
			out.ClusterTemplate = m
		case "control_plane_template":
			out.ControlPlaneTemplate = m
		case "machine_template":
			out.MachineTemplate = m
		case "config_template":
			out.ConfigTemplate = m
		default:
			diags.AddAttributeError(
				path.Root("overrides").AtName(k),
				"Unknown override",
				fmt.Sprintf(
					"overrides.%s: only cluster_template, control_plane_template, machine_template and config_template are overridden.",
					k,
				),
			)
		}
	}
	return out, diags
}

// stackInputsFromModel is what a schema-7 cluster renders through its stack.
func stackInputsFromModel(
	ctx context.Context,
	data *clusterResourceModel,
) (*capi.StackInputs, diag.Diagnostics) {
	stack, _, diags := stackFromModel(ctx, data)
	if diags.HasError() {
		return nil, diags
	}
	in := &capi.StackInputs{Stack: stack}
	var d diag.Diagnostics
	in.Overrides, d = stackOverridesFromModel(data)
	diags.Append(d...)
	in.NodeNetwork, d = nodeNetworkFromModel(ctx, data)
	diags.Append(d...)
	if a := addresses(ctx, data, &diags); a != nil && !a.Range.IsNull() && !a.Range.IsUnknown() {
		var r addressRangeModel
		diags.Append(a.Range.As(ctx, &r, basetypes.ObjectAsOptions{})...)
		in.Range = &capi.AddressRange{Start: r.Start.ValueString(), End: r.End.ValueString()}
		if in.NodeNetwork != nil {
			in.Range.Prefix = in.NodeNetwork.Prefix
			in.Range.Gateway = in.NodeNetwork.Gateway
		}
	}
	return in, diags
}

// controlPlaneMachines are the control plane's machines sorted by name, with
// the BMC passwords this apply sends; the first is the seed.
func controlPlaneMachines(
	ctx context.Context,
	data *clusterResourceModel,
	passwords map[string]string,
) ([]capi.StackMachine, diag.Diagnostics) {
	var diags diag.Diagnostics
	if data.ControlPlane.IsNull() || data.ControlPlane.IsUnknown() {
		return nil, diags
	}
	var cp controlPlaneV7Model
	diags.Append(data.ControlPlane.As(ctx, &cp, basetypes.ObjectAsOptions{})...)
	machines, d := readStackMachines(ctx, cp.Machines, "controlplane", "", passwords)
	diags.Append(d...)
	return machines, diags
}

// applyStackOptions renders plan through its stack into opts: the stack
// inputs, the control plane's machines and seed, and what prior (nil on
// create) rendered, for pruning. passwords are the BMC passwords this apply
// sends (bmcPasswordsToSend).
func applyStackOptions(
	ctx context.Context,
	opts *capi.CreateClusterOptions,
	plan, prior *clusterResourceModel,
	passwords map[string]string,
) diag.Diagnostics {
	in, diags := stackInputsFromModel(ctx, plan)
	if diags.HasError() {
		return diags
	}
	opts.Stack = in
	if in.NodeNetwork != nil {
		opts.NodeNetwork = *in.NodeNetwork
	}
	machines, d := controlPlaneMachines(ctx, plan, passwords)
	diags.Append(d...)
	opts.Machines = machines
	if len(machines) > 0 {
		opts.SeedMachine = machines[0].Name
	}
	// A v7 cluster's machines are its control plane's; the v6 inventory
	// stays empty.
	opts.ManageInventory = false
	opts.Inventory = nil
	opts.BootstrapMachine = ""
	if prior != nil {
		prev, d := stackInputsFromModel(ctx, prior)
		diags.Append(d...)
		opts.PreviousStack = prev
		opts.PreviousMachines, d = controlPlaneMachines(ctx, prior, nil)
		diags.Append(d...)
	}
	return diags
}

// buildCreateOptionsV7 is buildCreateOptions for a schema-7 model: what the
// adapter's v6 model gives (management, providers, manifests, wait), with
// the stack's rendering.
func buildCreateOptionsV7(
	ctx context.Context,
	plan, prior *clusterResourceModel,
	passwords map[string]string,
) (*capi.CreateClusterOptions, diag.Diagnostics) {
	data, diags := v6FromV7(ctx, plan)
	if diags.HasError() {
		return nil, diags
	}
	opts, d := buildCreateOptions(ctx, data)
	diags.Append(d...)
	if opts == nil || diags.HasError() {
		return opts, diags
	}
	diags.Append(applyStackOptions(ctx, opts, plan, prior, passwords)...)
	return opts, diags
}

// controlPlaneMachinesMap is control_plane.machines, null when unset.
func controlPlaneMachinesMap(
	ctx context.Context,
	data *clusterResourceModel,
) (types.Map, diag.Diagnostics) {
	var diags diag.Diagnostics
	if data.ControlPlane.IsNull() || data.ControlPlane.IsUnknown() {
		return types.MapNull(types.ObjectType{AttrTypes: stackMachineAttrTypes()}), diags
	}
	var cp controlPlaneV7Model
	diags.Append(data.ControlPlane.As(ctx, &cp, basetypes.ObjectAsOptions{})...)
	return cp.Machines, diags
}

// stackRun is what run renders a schema-7 cluster with: the planned and the
// prior model (nil on create) and the BMC passwords this apply sends.
type stackRun struct {
	plan, prior *clusterResourceModel
	passwords   map[string]string
}

// configPasswords are the BMC passwords of control_plane.machines in config
// that this apply sends (bmcPasswordsToSend): all on create (prior nil).
func configPasswords(
	ctx context.Context,
	config tfsdk.Config,
	prior *types.Map,
) (map[string]string, diag.Diagnostics) {
	var machines types.Map
	diags := config.GetAttribute(ctx, path.Root("control_plane").AtName("machines"), &machines)
	if diags.HasError() {
		return nil, diags
	}
	out, d := bmcPasswordsToSend(ctx, machines, prior)
	diags.Append(d...)
	return out, diags
}
