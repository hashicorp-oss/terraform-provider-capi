// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// clusterResourceModel is capi_cluster's schema-7 model (design §5.1): the
// configuration, and of what the cluster does only id, endpoint,
// ca_certificate, phase, ref and provider_secrets (design §6: intent only).
// The engine still runs on the v6 shape (clusterV6Model); cluster_v7_adapter.go
// converts between them until nothing reads the v6 shape.
type clusterResourceModel struct {
	ID                 types.String   `tfsdk:"id"`
	Name               types.String   `tfsdk:"name"`
	Namespace          types.String   `tfsdk:"namespace"`
	KubernetesVersion  types.String   `tfsdk:"kubernetes_version"`
	Stack              types.Object   `tfsdk:"stack"`         // stackModel
	Network            types.Object   `tfsdk:"network"`       // clusterNetworkV7Model
	Addresses          types.Object   `tfsdk:"addresses"`     // addressesModel
	CNI                types.Object   `tfsdk:"cni"`           // cniModel
	ControlPlane       types.Object   `tfsdk:"control_plane"` // controlPlaneV7Model
	Providers          types.Object   `tfsdk:"providers"`     // providersModel
	Management         types.Object   `tfsdk:"management"`    // managementV7Model
	Bootstrap          types.Object   `tfsdk:"bootstrap"`     // bootstrapV7Model
	Manifests          types.Object   `tfsdk:"manifests"`     // manifestsModel
	Overrides          types.Dynamic  `tfsdk:"overrides"`
	DeletionProtection types.Bool     `tfsdk:"deletion_protection"`
	Timeouts           timeouts.Value `tfsdk:"timeouts"`
	Endpoint           types.String   `tfsdk:"endpoint"`
	CACertificate      types.String   `tfsdk:"ca_certificate"`
	Phase              types.String   `tfsdk:"phase"`
	Ref                types.Object   `tfsdk:"ref"` // clusterRefModel
	ProviderSecrets    types.Dynamic  `tfsdk:"provider_secrets"`
}

// stackModel is `stack`: exactly one variant.
type stackModel struct {
	TinkerbellTalos types.Object `tfsdk:"tinkerbell_talos"` // tinkerbellTalosModel
	DockerKubeadm   types.Object `tfsdk:"docker_kubeadm"`   // empty
}

func stackAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"tinkerbell_talos": types.ObjectType{AttrTypes: tinkerbellTalosAttrTypes()},
		"docker_kubeadm":   types.ObjectType{AttrTypes: map[string]attr.Type{}},
	}
}

// tinkerbellTalosModel is stack.tinkerbell_talos.
type tinkerbellTalosModel struct {
	Talos      types.Object `tfsdk:"talos"`      // stackTalosModel
	Tinkerbell types.Object `tfsdk:"tinkerbell"` // stackTinkerbellModel
}

func tinkerbellTalosAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"talos":      types.ObjectType{AttrTypes: stackTalosAttrTypes()},
		"tinkerbell": types.ObjectType{AttrTypes: stackTinkerbellAttrTypes()},
	}
}

// stackTalosModel is the cluster's Talos: version, schematic, patches.
type stackTalosModel struct {
	Version       types.String `tfsdk:"version"`
	Image         types.Object `tfsdk:"image"` // talosImageModel
	ConfigPatches types.List   `tfsdk:"config_patches"`
}

func stackTalosAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"version":        types.StringType,
		"image":          types.ObjectType{AttrTypes: talosImageAttrTypes()},
		"config_patches": types.ListType{ElemType: types.StringType},
	}
}

// stackTinkerbellModel is the Tinkerbell side: the address smee serves on
// and the install Task's action images.
type stackTinkerbellModel struct {
	Address types.String `tfsdk:"address"`
	Actions types.Object `tfsdk:"actions"` // tinkerbellActionsModel
}

func stackTinkerbellAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"address": types.StringType,
		"actions": types.ObjectType{AttrTypes: tinkerbellActionsAttrTypes()},
	}
}

type tinkerbellActionsModel struct {
	Repository types.String `tfsdk:"repository"`
	Tag        types.String `tfsdk:"tag"`
}

func tinkerbellActionsAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"repository": types.StringType, "tag": types.StringType}
}

// clusterNetworkV7Model is `network`.
type clusterNetworkV7Model struct {
	Endpoint types.Object `tfsdk:"endpoint"` // endpointModel
	Pods     types.List   `tfsdk:"pods"`
	Services types.List   `tfsdk:"services"`
	Nodes    types.Object `tfsdk:"nodes"` // nodeNetworkModel
}

func clusterNetworkV7AttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"endpoint": types.ObjectType{AttrTypes: endpointAttrTypes()},
		"pods":     types.ListType{ElemType: types.StringType},
		"services": types.ListType{ElemType: types.StringType},
		"nodes":    types.ObjectType{AttrTypes: nodeNetworkAttrTypes()},
	}
}

// nodeNetworkModel is network.nodes: the seed a new Hardware starts with.
type nodeNetworkModel struct {
	Prefix      types.Int64  `tfsdk:"prefix"`
	Gateway     types.String `tfsdk:"gateway"`
	Nameservers types.List   `tfsdk:"nameservers"`
	Routes      types.List   `tfsdk:"routes"` // []routeModel
}

func nodeNetworkAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"prefix":      types.Int64Type,
		"gateway":     types.StringType,
		"nameservers": types.ListType{ElemType: types.StringType},
		"routes":      types.ListType{ElemType: types.ObjectType{AttrTypes: routeAttrTypes()}},
	}
}

type routeModel struct {
	Destination types.String `tfsdk:"destination"`
	Gateway     types.String `tfsdk:"gateway"`
}

func routeAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"destination": types.StringType, "gateway": types.StringType}
}

// addressesModel is `addresses`: an existing pool, or a range the stack
// renders an in-cluster pool for.
type addressesModel struct {
	Pool  types.Object `tfsdk:"pool"`  // addressPoolModel
	Range types.Object `tfsdk:"range"` // addressRangeModel
}

func addressesAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"pool":  types.ObjectType{AttrTypes: addressPoolAttrTypes()},
		"range": types.ObjectType{AttrTypes: addressRangeAttrTypes()},
	}
}

type addressPoolModel struct {
	APIGroup types.String `tfsdk:"api_group"`
	Kind     types.String `tfsdk:"kind"`
	Name     types.String `tfsdk:"name"`
}

func addressPoolAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"api_group": types.StringType,
		"kind":      types.StringType,
		"name":      types.StringType,
	}
}

type addressRangeModel struct {
	Start types.String `tfsdk:"start"`
	End   types.String `tfsdk:"end"`
}

func addressRangeAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"start": types.StringType, "end": types.StringType}
}

// cniModel is `cni`.
type cniModel struct {
	Cilium types.Object `tfsdk:"cilium"` // ciliumModel
}

func cniAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"cilium": types.ObjectType{AttrTypes: ciliumAttrTypes()}}
}

type ciliumModel struct {
	Version    types.String `tfsdk:"version"`
	Repository types.String `tfsdk:"repository"`
	Values     types.String `tfsdk:"values"`
}

func ciliumAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"version":    types.StringType,
		"repository": types.StringType,
		"values":     types.StringType,
	}
}

// controlPlaneV7Model is `control_plane`.
type controlPlaneV7Model struct {
	Machines    types.Map    `tfsdk:"machines"` // stackMachineModel
	Replicas    types.Int64  `tfsdk:"replicas"`
	Rollout     types.Object `tfsdk:"rollout"`      // controlPlaneRolloutModel
	HealthCheck types.Object `tfsdk:"health_check"` // stackHealthCheckModel
	Deletion    types.Object `tfsdk:"deletion"`     // stackDeletionModel
}

func controlPlaneV7AttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"machines": types.MapType{
			ElemType: types.ObjectType{AttrTypes: stackMachineAttrTypes()},
		},
		"replicas":     types.Int64Type,
		"rollout":      types.ObjectType{AttrTypes: controlPlaneRolloutAttrTypes()},
		"health_check": types.ObjectType{AttrTypes: stackHealthCheckAttrTypes()},
		"deletion":     types.ObjectType{AttrTypes: stackDeletionAttrTypes()},
	}
}

type controlPlaneRolloutModel struct {
	Strategy types.String `tfsdk:"strategy"`
}

func controlPlaneRolloutAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"strategy": types.StringType}
}

// managementV7Model is `management`: absent, the cluster hosts itself.
type managementV7Model struct {
	Cluster types.Object `tfsdk:"cluster"` // clusterRefModel
}

func managementV7AttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"cluster": types.ObjectType{AttrTypes: clusterRefAttrTypes()}}
}

// bootstrapV7Model is `bootstrap`: how a self-hosted cluster starts.
type bootstrapV7Model struct {
	OnFailure types.String `tfsdk:"on_failure"`
	CoreOS    types.Object `tfsdk:"coreos"` // bootstrapCoreOSModel
}

func bootstrapV7AttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"on_failure": types.StringType,
		"coreos":     types.ObjectType{AttrTypes: bootstrapCoreOSAttrTypes()},
	}
}

// bootstrapCoreOSModel is bootstrap.coreos: v6's coreos block with the
// machine it boots and how it is booted.
type bootstrapCoreOSModel struct {
	Machine    types.Object `tfsdk:"machine"` // namedStackMachineModel
	Boot       types.Object `tfsdk:"boot"`    // bootModel
	ISO        types.Object `tfsdk:"iso"`     // coreosISOModel
	Address    types.String `tfsdk:"address"`
	K3s        types.Object `tfsdk:"k3s"` // coreosK3sModel
	Ignition   types.String `tfsdk:"ignition"`
	KernelArgs types.List   `tfsdk:"kernel_args"`
	Serve      types.Object `tfsdk:"serve"` // coreosServeModel
	Upload     types.Bool   `tfsdk:"upload"`
	Workloads  types.List   `tfsdk:"workloads"` // []workloadSelectorModel
}

func bootstrapCoreOSAttrTypes() map[string]attr.Type {
	out := coreosAttrTypes()
	out["machine"] = types.ObjectType{AttrTypes: namedStackMachineAttrTypes()}
	out["boot"] = types.ObjectType{AttrTypes: bootAttrTypes()}
	return out
}

// namedStackMachineModel is a machine that is not a map entry: the
// bootstrap machine.
type namedStackMachineModel struct {
	Name       types.String `tfsdk:"name"`
	MAC        types.String `tfsdk:"mac"`
	IP         types.String `tfsdk:"ip"`
	IPXEBinary types.String `tfsdk:"ipxe_binary"`
	Disk       types.String `tfsdk:"disk"`
	Arch       types.String `tfsdk:"arch"`
	Variant    types.String `tfsdk:"variant"`
	BMC        types.Object `tfsdk:"bmc"` // stackBMCModel
}

func namedStackMachineAttrTypes() map[string]attr.Type {
	out := stackMachineAttrTypes()
	out["name"] = types.StringType
	return out
}

// nullClusterModel is a model with every attribute null, for models built
// outside a configuration (import, tests).
func nullClusterModel() clusterResourceModel {
	return clusterResourceModel{
		ID:                 types.StringNull(),
		Name:               types.StringNull(),
		Namespace:          types.StringNull(),
		KubernetesVersion:  types.StringNull(),
		Stack:              types.ObjectNull(stackAttrTypes()),
		Network:            types.ObjectNull(clusterNetworkV7AttrTypes()),
		Addresses:          types.ObjectNull(addressesAttrTypes()),
		CNI:                types.ObjectNull(cniAttrTypes()),
		ControlPlane:       types.ObjectNull(controlPlaneV7AttrTypes()),
		Providers:          types.ObjectNull(providersAttrTypes()),
		Management:         types.ObjectNull(managementV7AttrTypes()),
		Bootstrap:          types.ObjectNull(bootstrapV7AttrTypes()),
		Manifests:          types.ObjectNull(manifestsAttrTypes()),
		Overrides:          types.DynamicNull(),
		DeletionProtection: types.BoolNull(),
		Timeouts:           timeoutsNullValue(),
		Endpoint:           types.StringNull(),
		CACertificate:      types.StringNull(),
		Phase:              types.StringNull(),
		Ref:                types.ObjectNull(clusterRefAttrTypes()),
		ProviderSecrets:    types.DynamicNull(),
	}
}
