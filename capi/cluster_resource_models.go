// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"sigs.k8s.io/yaml"
)

// providerSecretsToDynamic wraps a provider-secrets map as a dynamic value
// holding a map of strings, or a known null dynamic when the map is empty.
func providerSecretsToDynamic(
	ctx context.Context,
	m map[string]string,
) (types.Dynamic, diag.Diagnostics) {
	if len(m) == 0 {
		return types.DynamicNull(), nil
	}
	mapVal, diags := types.MapValueFrom(ctx, types.StringType, m)
	if diags.HasError() {
		return types.DynamicNull(), diags
	}
	return types.DynamicValue(mapVal), diags
}

// providerSecretsFromDynamic reads a provider-secrets map from a dynamic value,
// returning nil when unset or when the underlying value is not a string map.
func providerSecretsFromDynamic(
	ctx context.Context,
	d types.Dynamic,
) (map[string]string, diag.Diagnostics) {
	var diags diag.Diagnostics
	if d.IsNull() || d.IsUnknown() {
		return nil, diags
	}
	mapVal, ok := d.UnderlyingValue().(types.Map)
	if !ok {
		return nil, diags
	}
	out := map[string]string{}
	diags = mapVal.ElementsAs(ctx, &out, false)
	return out, diags
}

// clusterResourceModel is the capi_cluster model (schema version 6).
type clusterResourceModel struct {
	Name              types.String `tfsdk:"name"`
	Namespace         types.String `tfsdk:"namespace"`
	KubernetesVersion types.String `tfsdk:"kubernetes_version"`
	Id                types.String `tfsdk:"id"`
	Ref               types.Object `tfsdk:"ref"` // clusterRefModel

	ProviderSecrets types.Dynamic `tfsdk:"provider_secrets"`

	Network        types.Object  `tfsdk:"network"`        // clusterNetworkModel
	Infrastructure types.Object  `tfsdk:"infrastructure"` // infrastructureSpecModel
	ControlPlane   types.Object  `tfsdk:"control_plane"`  // controlPlaneSpecModel
	Class          types.Object  `tfsdk:"class"`          // classModel
	Variables      types.Dynamic `tfsdk:"variables"`      // spec.topology.variables
	Management     types.Object  `tfsdk:"management"`     // managementModel
	Manifests      types.Object  `tfsdk:"manifests"`      // manifestsModel
	Inventory      types.Object  `tfsdk:"inventory"`
	Wait           types.Object  `tfsdk:"wait"`
	// Null: protect a cluster that manages itself (cluster_protection.go).
	DeletionProtection types.Bool     `tfsdk:"deletion_protection"`
	Status             types.Object   `tfsdk:"status"`
	LastOperation      types.Object   `tfsdk:"last_operation"` // lastOperationModel
	Timeouts           timeouts.Value `tfsdk:"timeouts"`
}

// infrastructureSpecModel is the infrastructure block: the <Infra>Cluster.
type infrastructureSpecModel struct {
	Provider types.String  `tfsdk:"provider"`
	Spec     types.Dynamic `tfsdk:"spec"`
}

// controlPlaneSpecModel is the control_plane block.
type controlPlaneSpecModel struct {
	Provider       types.String  `tfsdk:"provider"`
	Replicas       types.Int64   `tfsdk:"replicas"`
	Infrastructure types.Object  `tfsdk:"infrastructure"` // templateRefModel
	MachineSpec    types.Dynamic `tfsdk:"machine_spec"`
	Spec           types.Dynamic `tfsdk:"spec"`
}

// managementModel groups how the cluster is managed: on an existing
// management cluster (kubeconfig, kubernetes or another capi_cluster's ref)
// or self-managed through a bootstrap cluster.
type managementModel struct {
	Kubeconfig  types.String `tfsdk:"kubeconfig"`
	Kubernetes  types.Object `tfsdk:"kubernetes"` // kubernetesConfigModel
	Cluster     types.Object `tfsdk:"cluster"`    // clusterRefModel
	Uninstall   types.Bool   `tfsdk:"uninstall"`
	SelfManaged types.Bool   `tfsdk:"self_managed"`
	Providers   types.Object `tfsdk:"providers"` // providersModel
	Bootstrap   types.Object `tfsdk:"bootstrap"` // managementBootstrapModel
}

// nullManagement is a management block with every field null except the
// defaulted booleans (false).
func nullManagement() managementModel {
	return managementModel{
		Kubeconfig:  types.StringNull(),
		Kubernetes:  types.ObjectNull(kubernetesConfigAttrTypes()),
		Cluster:     types.ObjectNull(clusterRefAttrTypes()),
		Uninstall:   types.BoolValue(false),
		SelfManaged: types.BoolValue(false),
		Providers:   types.ObjectNull(providersAttrTypes()),
		Bootstrap:   types.ObjectNull(managementBootstrapAttrTypes()),
	}
}

// providersModel is management.providers: the six provider maps.
type providersModel struct {
	Core           types.Map `tfsdk:"core"`
	Infrastructure types.Map `tfsdk:"infrastructure"`
	Bootstrap      types.Map `tfsdk:"bootstrap"`
	ControlPlane   types.Map `tfsdk:"control_plane"`
	IPAM           types.Map `tfsdk:"ipam"`
	Addon          types.Map `tfsdk:"addon"`
}

// managementBootstrapModel configures the transient bootstrap cluster.
type managementBootstrapModel struct {
	Type      types.String `tfsdk:"type"`
	Machine   types.String `tfsdk:"machine"`
	OnFailure types.String `tfsdk:"on_failure"`
	Boot      types.Object `tfsdk:"boot"`   // bootModel
	Kairos    types.Object `tfsdk:"kairos"` // kairosModel
	CoreOS    types.Object `tfsdk:"coreos"` // coreosModel
	Addons    types.Object `tfsdk:"addons"` // bootstrapAddonsModel
}

// bootModel controls how the bootstrap node boots the live image.
type bootModel struct {
	Method   types.String `tfsdk:"method"`
	Timeout  types.String `tfsdk:"timeout"`
	Attempts types.Int64  `tfsdk:"attempts"`
	Device   types.String `tfsdk:"device"`
}

// kairosModel configures the disposable Kairos live node (type = "kairos").
type kairosModel struct {
	ISO       types.String `tfsdk:"iso"`
	Address   types.String `tfsdk:"address"`
	SSH       types.Object `tfsdk:"ssh"`       // kairosSSHModel
	Workloads types.List   `tfsdk:"workloads"` // []workloadSelectorModel
}

// coreosModel configures the disposable Fedora CoreOS live node (type =
// "coreos").
type coreosModel struct {
	ISO        types.Object `tfsdk:"iso"` // coreosISOModel
	Address    types.String `tfsdk:"address"`
	K3s        types.Object `tfsdk:"k3s"` // coreosK3sModel
	Ignition   types.String `tfsdk:"ignition"`
	KernelArgs types.List   `tfsdk:"kernel_args"`
	Serve      types.Object `tfsdk:"serve"` // coreosServeModel
	Upload     types.Bool   `tfsdk:"upload"`
	Workloads  types.List   `tfsdk:"workloads"` // []workloadSelectorModel
}

// coreosISOModel is the stock Fedora CoreOS live ISO.
type coreosISOModel struct {
	URL    types.String `tfsdk:"url"`
	SHA256 types.String `tfsdk:"sha256"`
	Output types.String `tfsdk:"output"`
}

// coreosK3sModel is the k3s server the live node runs.
type coreosK3sModel struct {
	URL    types.String `tfsdk:"url"`
	SHA256 types.String `tfsdk:"sha256"`
	Args   types.List   `tfsdk:"args"`
}

// coreosServeModel is how a BMC fetches the customized ISO.
type coreosServeModel struct {
	Listen types.String `tfsdk:"listen"`
	URL    types.String `tfsdk:"url"`
}

// workloadSelectorModel names the workloads of one release a bootstrap node
// starts itself.
type workloadSelectorModel struct {
	Namespace types.String `tfsdk:"namespace"`
	Selector  types.String `tfsdk:"selector"`
}

func workloadSelectorAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"namespace": types.StringType, "selector": types.StringType}
}

// kairosSSHModel is how the live node is reached.
type kairosSSHModel struct {
	User       types.String `tfsdk:"user"`
	Port       types.Int64  `tfsdk:"port"`
	PrivateKey types.String `tfsdk:"private_key"`
	HostKey    types.String `tfsdk:"host_key"`
}

// bootstrapAddonsModel lists Helm releases and manifests for the bootstrap cluster.
type bootstrapAddonsModel struct {
	Prerequisites types.List `tfsdk:"prerequisites"`
	Helm          types.List `tfsdk:"helm"` // []helmReleaseModel
	Manifests     types.List `tfsdk:"manifests"`
}

// helmReleaseModel describes one Helm release.
type helmReleaseModel struct {
	Name       types.String `tfsdk:"name"`
	Namespace  types.String `tfsdk:"namespace"`
	Chart      types.String `tfsdk:"chart"`
	Repository types.String `tfsdk:"repository"`
	Version    types.String `tfsdk:"version"`
	Values     types.String `tfsdk:"values"`
	Timeout    types.String `tfsdk:"timeout"`
}

// providerModel is the shared nested object of every provider map (core,
// infrastructure, bootstrap, control_plane, ipam, addon), modeled after the
// cluster-api-operator provider CRDs. Customizations are applied natively by
// wrapping the clusterctl client's repository factory.
type providerModel struct {
	Version               types.String `tfsdk:"version"`
	FetchConfig           types.Object `tfsdk:"fetch_config"`
	ConfigVariables       types.Map    `tfsdk:"config_variables"`
	SecretConfigVariables types.Map    `tfsdk:"secret_config_variables"`
	Deployment            types.Object `tfsdk:"deployment"`
	Manager               types.Object `tfsdk:"manager"`
	AdditionalManifests   types.String `tfsdk:"additional_manifests"`
	Namespace             types.String `tfsdk:"namespace"`
	ManifestPatches       types.List   `tfsdk:"manifest_patches"`
	Patches               types.List   `tfsdk:"patches"`
	ResourceConfig        types.String `tfsdk:"resource_config"` // YAML/JSON object merged into the provider's cluster object spec
}

// fetchConfigModel controls where provider components are fetched from.
type fetchConfigModel struct {
	Owner      types.String `tfsdk:"owner"`
	Repository types.String `tfsdk:"repository"`
	URL        types.String `tfsdk:"url"`
	OCI        types.String `tfsdk:"oci"`
}

// deploymentModel maps to the cluster-api-operator DeploymentSpec.
type deploymentModel struct {
	Replicas           types.Int64  `tfsdk:"replicas"`
	NodeSelector       types.Map    `tfsdk:"node_selector"`
	ServiceAccountName types.String `tfsdk:"service_account_name"`
	Containers         types.List   `tfsdk:"containers"`
}

// containerModel maps to the cluster-api-operator ContainerSpec.
type containerModel struct {
	Name     types.String `tfsdk:"name"`
	ImageURL types.String `tfsdk:"image_url"`
	Args     types.Map    `tfsdk:"args"`
	Command  types.List   `tfsdk:"command"`
}

// managerModel maps to the cluster-api-operator ManagerSpec.
type managerModel struct {
	ProfilerAddress         types.String `tfsdk:"profiler_address"`
	MaxConcurrentReconciles types.Int64  `tfsdk:"max_concurrent_reconciles"`
	Verbosity               types.Int64  `tfsdk:"verbosity"`
	FeatureGates            types.Map    `tfsdk:"feature_gates"`
	AdditionalArgs          types.Map    `tfsdk:"additional_args"`
}

// patchModel maps to the cluster-api-operator Patch.
type patchModel struct {
	Patch  types.String `tfsdk:"patch"`
	Target types.Object `tfsdk:"target"`
}

// patchSelectorModel maps to the cluster-api-operator PatchSelector.
type patchSelectorModel struct {
	Group         types.String `tfsdk:"group"`
	Version       types.String `tfsdk:"version"`
	Kind          types.String `tfsdk:"kind"`
	Name          types.String `tfsdk:"name"`
	Namespace     types.String `tfsdk:"namespace"`
	LabelSelector types.String `tfsdk:"label_selector"`
}

// clusterNetworkModel mirrors Cluster.spec.clusterNetwork and controlPlaneEndpoint.
type clusterNetworkModel struct {
	ControlPlaneEndpoint types.Object `tfsdk:"control_plane_endpoint"` // endpointModel
	Pods                 types.Object `tfsdk:"pods"`                   // networkRangesModel
	Services             types.Object `tfsdk:"services"`               // networkRangesModel
	ServiceDomain        types.String `tfsdk:"service_domain"`
}

// endpointModel is Cluster.spec.controlPlaneEndpoint.
type endpointModel struct {
	Host types.String `tfsdk:"host"`
	Port types.Int64  `tfsdk:"port"`
}

// networkRangesModel is Cluster.spec.clusterNetwork.pods / services.
type networkRangesModel struct {
	CIDRBlocks types.List `tfsdk:"cidr_blocks"`
}

// inventoryModel groups attributes for hardware inventory.
type inventoryModel struct {
	Manage  types.Bool   `tfsdk:"manage"`
	Source  types.String `tfsdk:"source"`
	Machine types.List   `tfsdk:"machine"`
}

// manifestsModel carries raw manifests the provider applies for the user.
type manifestsModel struct {
	Management types.List `tfsdk:"management"`
	Secrets    types.List `tfsdk:"secrets"`
}

// machineModel describes a single machine in the inventory.
type machineModel struct {
	Hostname types.String `tfsdk:"hostname"`
	Network  types.Object `tfsdk:"network"`
	Disk     types.Object `tfsdk:"disk"`
	BMC      types.Object `tfsdk:"bmc"`
	Labels   types.Map    `tfsdk:"labels"`
}

// networkModel describes machine network configuration.
type networkModel struct {
	IPAddress   types.String `tfsdk:"ip_address"`
	Netmask     types.String `tfsdk:"netmask"`
	Gateway     types.String `tfsdk:"gateway"`
	MACAddress  types.String `tfsdk:"mac_address"`
	Nameservers types.List   `tfsdk:"nameservers"`
	VLANID      types.String `tfsdk:"vlan_id"`
}

// diskModel describes machine disk configuration.
type diskModel struct {
	Device types.String `tfsdk:"device"`
}

// bmcModel describes BMC (Baseboard Management Controller) configuration.
type bmcModel struct {
	Address  types.String `tfsdk:"address"`
	Username types.String `tfsdk:"username"`
	Password types.String `tfsdk:"password"`
}

// waitModel groups attributes for readiness wait configuration.
type waitModel struct {
	Conditions types.List `tfsdk:"conditions"`
}

// statusModel groups all computed cluster status outputs.
type statusModel struct {
	Phase            types.String `tfsdk:"phase"`
	Error            types.String `tfsdk:"error"`
	Endpoint         types.String `tfsdk:"endpoint"`
	CACertificate    types.String `tfsdk:"ca_certificate"`
	Description      types.String `tfsdk:"description"`
	BootstrapCluster types.String `tfsdk:"bootstrap_cluster"`
	Conditions       types.List   `tfsdk:"conditions"` // []conditionModel
}

// --- Attribute Type Maps ---
// Each nested model requires an attrTypes() function for types.ObjectValueFrom() and types.ObjectNull().

func managementAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"kubeconfig":   types.StringType,
		"kubernetes":   types.ObjectType{AttrTypes: kubernetesConfigAttrTypes()},
		"cluster":      types.ObjectType{AttrTypes: clusterRefAttrTypes()},
		"uninstall":    types.BoolType,
		"self_managed": types.BoolType,
		"providers":    types.ObjectType{AttrTypes: providersAttrTypes()},
		"bootstrap":    types.ObjectType{AttrTypes: managementBootstrapAttrTypes()},
	}
}

func providersAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"core":           providerMapType(),
		"infrastructure": providerMapType(),
		"bootstrap":      providerMapType(),
		"control_plane":  providerMapType(),
		"ipam":           providerMapType(),
		"addon":          providerMapType(),
	}
}

func infrastructureSpecAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"provider": types.StringType, "spec": types.DynamicType}
}

func controlPlaneSpecAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"provider": types.StringType,
		"replicas": types.Int64Type,
		"infrastructure": types.ObjectType{
			AttrTypes: templateRefAttrTypes(),
		},
		"machine_spec": types.DynamicType,
		"spec":         types.DynamicType,
	}
}

func managementBootstrapAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"type":       types.StringType,
		"machine":    types.StringType,
		"on_failure": types.StringType,
		"boot":       types.ObjectType{AttrTypes: bootAttrTypes()},
		"kairos":     types.ObjectType{AttrTypes: kairosAttrTypes()},
		"coreos":     types.ObjectType{AttrTypes: coreosAttrTypes()},
		"addons":     types.ObjectType{AttrTypes: bootstrapAddonsAttrTypes()},
	}
}

func bootAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"method":   types.StringType,
		"timeout":  types.StringType,
		"attempts": types.Int64Type,
		"device":   types.StringType,
	}
}

func kairosAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"iso":     types.StringType,
		"address": types.StringType,
		"ssh":     types.ObjectType{AttrTypes: kairosSSHAttrTypes()},
		"workloads": types.ListType{
			ElemType: types.ObjectType{AttrTypes: workloadSelectorAttrTypes()},
		},
	}
}

func coreosAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"iso":         types.ObjectType{AttrTypes: coreosISOAttrTypes()},
		"address":     types.StringType,
		"k3s":         types.ObjectType{AttrTypes: coreosK3sAttrTypes()},
		"ignition":    types.StringType,
		"kernel_args": types.ListType{ElemType: types.StringType},
		"serve":       types.ObjectType{AttrTypes: coreosServeAttrTypes()},
		"upload":      types.BoolType,
		"workloads": types.ListType{
			ElemType: types.ObjectType{AttrTypes: workloadSelectorAttrTypes()},
		},
	}
}

func coreosISOAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"url":    types.StringType,
		"sha256": types.StringType,
		"output": types.StringType,
	}
}

func coreosK3sAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"url":    types.StringType,
		"sha256": types.StringType,
		"args":   types.ListType{ElemType: types.StringType},
	}
}

func coreosServeAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"listen": types.StringType,
		"url":    types.StringType,
	}
}

func kairosSSHAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"user":        types.StringType,
		"port":        types.Int64Type,
		"private_key": types.StringType,
		"host_key":    types.StringType,
	}
}

func bootstrapAddonsAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"prerequisites": types.ListType{ElemType: types.StringType},
		"helm": types.ListType{
			ElemType: types.ObjectType{AttrTypes: helmReleaseAttrTypes()},
		},
		"manifests": types.ListType{ElemType: types.StringType},
	}
}

func helmReleaseAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"name":       types.StringType,
		"namespace":  types.StringType,
		"chart":      types.StringType,
		"repository": types.StringType,
		"version":    types.StringType,
		"values":     types.StringType,
		"timeout":    types.StringType,
	}
}

func providerAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"version":                 types.StringType,
		"fetch_config":            types.ObjectType{AttrTypes: fetchConfigAttrTypes()},
		"config_variables":        types.MapType{ElemType: types.StringType},
		"secret_config_variables": types.MapType{ElemType: types.StringType},
		"deployment":              types.ObjectType{AttrTypes: deploymentAttrTypes()},
		"manager":                 types.ObjectType{AttrTypes: managerAttrTypes()},
		"additional_manifests":    types.StringType,
		"namespace":               types.StringType,
		"manifest_patches":        types.ListType{ElemType: types.StringType},
		"patches": types.ListType{
			ElemType: types.ObjectType{AttrTypes: patchAttrTypes()},
		},
		"resource_config": types.StringType,
	}
}

// providerMapType is the Terraform type of every provider map attribute.
func providerMapType() types.MapType {
	return types.MapType{ElemType: types.ObjectType{AttrTypes: providerAttrTypes()}}
}

func fetchConfigAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"owner":      types.StringType,
		"repository": types.StringType,
		"url":        types.StringType,
		"oci":        types.StringType,
	}
}

func clusterNetworkAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"control_plane_endpoint": types.ObjectType{AttrTypes: endpointAttrTypes()},
		"pods":                   types.ObjectType{AttrTypes: networkRangesAttrTypes()},
		"services":               types.ObjectType{AttrTypes: networkRangesAttrTypes()},
		"service_domain":         types.StringType,
	}
}

func endpointAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"host": types.StringType, "port": types.Int64Type}
}

func networkRangesAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"cidr_blocks": types.ListType{ElemType: types.StringType}}
}

func deploymentAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"replicas":             types.Int64Type,
		"node_selector":        types.MapType{ElemType: types.StringType},
		"service_account_name": types.StringType,
		"containers": types.ListType{
			ElemType: types.ObjectType{AttrTypes: containerAttrTypes()},
		},
	}
}

func containerAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"name":      types.StringType,
		"image_url": types.StringType,
		"args":      types.MapType{ElemType: types.StringType},
		"command":   types.ListType{ElemType: types.StringType},
	}
}

func managerAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"profiler_address":          types.StringType,
		"max_concurrent_reconciles": types.Int64Type,
		"verbosity":                 types.Int64Type,
		"feature_gates":             types.MapType{ElemType: types.BoolType},
		"additional_args":           types.MapType{ElemType: types.StringType},
	}
}

func patchAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"patch":  types.StringType,
		"target": types.ObjectType{AttrTypes: patchSelectorAttrTypes()},
	}
}

func patchSelectorAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"group":          types.StringType,
		"version":        types.StringType,
		"kind":           types.StringType,
		"name":           types.StringType,
		"namespace":      types.StringType,
		"label_selector": types.StringType,
	}
}

func inventoryAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"manage":  types.BoolType,
		"source":  types.StringType,
		"machine": types.ListType{ElemType: types.ObjectType{AttrTypes: machineAttrTypes()}},
	}
}

func manifestsAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"management": types.ListType{ElemType: types.StringType},
		"secrets":    types.ListType{ElemType: types.StringType},
	}
}

func machineAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"hostname": types.StringType,
		"network":  types.ObjectType{AttrTypes: networkAttrTypes()},
		"disk":     types.ObjectType{AttrTypes: diskAttrTypes()},
		"bmc":      types.ObjectType{AttrTypes: bmcAttrTypes()},
		"labels":   types.MapType{ElemType: types.StringType},
	}
}

func networkAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"ip_address":  types.StringType,
		"netmask":     types.StringType,
		"gateway":     types.StringType,
		"mac_address": types.StringType,
		"nameservers": types.ListType{ElemType: types.StringType},
		"vlan_id":     types.StringType,
	}
}

func diskAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"device": types.StringType,
	}
}

func bmcAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"address":  types.StringType,
		"username": types.StringType,
		"password": types.StringType,
	}
}

func waitAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"conditions": types.ListType{ElemType: types.StringType},
	}
}

func statusAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"phase":             types.StringType,
		"error":             types.StringType,
		"endpoint":          types.StringType,
		"ca_certificate":    types.StringType,
		"description":       types.StringType,
		"bootstrap_cluster": types.StringType,
		"conditions": types.ListType{
			ElemType: types.ObjectType{AttrTypes: conditionAttrTypes()},
		},
	}
}

// --- Extraction Helpers ---
// Each extraction helper safely reads a nested object from the model.

func extractManagement(
	ctx context.Context,
	data *clusterResourceModel,
) (*managementModel, diag.Diagnostics) {
	if data.Management.IsNull() || data.Management.IsUnknown() {
		return nil, nil
	}
	var mgmt managementModel
	diags := data.Management.As(ctx, &mgmt, basetypes.ObjectAsOptions{})
	return &mgmt, diags
}

func extractManagementBootstrap(
	ctx context.Context,
	mgmt *managementModel,
) (*managementBootstrapModel, diag.Diagnostics) {
	if mgmt == nil || mgmt.Bootstrap.IsNull() || mgmt.Bootstrap.IsUnknown() {
		return nil, nil
	}
	var bs managementBootstrapModel
	diags := mgmt.Bootstrap.As(ctx, &bs, basetypes.ObjectAsOptions{})
	return &bs, diags
}

func extractBoot(ctx context.Context, bs *managementBootstrapModel) (*bootModel, diag.Diagnostics) {
	if bs == nil || bs.Boot.IsNull() || bs.Boot.IsUnknown() {
		return nil, nil
	}
	var b bootModel
	diags := bs.Boot.As(ctx, &b, basetypes.ObjectAsOptions{})
	return &b, diags
}

func extractKairos(
	ctx context.Context,
	bs *managementBootstrapModel,
) (*kairosModel, diag.Diagnostics) {
	if bs == nil || bs.Kairos.IsNull() || bs.Kairos.IsUnknown() {
		return nil, nil
	}
	var k kairosModel
	diags := bs.Kairos.As(ctx, &k, basetypes.ObjectAsOptions{})
	return &k, diags
}

func extractKairosSSH(ctx context.Context, k *kairosModel) (*kairosSSHModel, diag.Diagnostics) {
	if k == nil || k.SSH.IsNull() || k.SSH.IsUnknown() {
		return nil, nil
	}
	var s kairosSSHModel
	diags := k.SSH.As(ctx, &s, basetypes.ObjectAsOptions{})
	return &s, diags
}

func extractCoreOS(
	ctx context.Context,
	bs *managementBootstrapModel,
) (*coreosModel, diag.Diagnostics) {
	if bs == nil || bs.CoreOS.IsNull() || bs.CoreOS.IsUnknown() {
		return nil, nil
	}
	var c coreosModel
	diags := bs.CoreOS.As(ctx, &c, basetypes.ObjectAsOptions{})
	return &c, diags
}

// extractCoreOSParts reads the nested iso, k3s and serve objects; each is
// nil when unset.
func extractCoreOSParts(
	ctx context.Context,
	c *coreosModel,
) (*coreosISOModel, *coreosK3sModel, *coreosServeModel, diag.Diagnostics) {
	var diags diag.Diagnostics
	if c == nil {
		return nil, nil, nil, diags
	}
	var iso *coreosISOModel
	if !c.ISO.IsNull() && !c.ISO.IsUnknown() {
		iso = &coreosISOModel{}
		diags.Append(c.ISO.As(ctx, iso, basetypes.ObjectAsOptions{})...)
	}
	var k3s *coreosK3sModel
	if !c.K3s.IsNull() && !c.K3s.IsUnknown() {
		k3s = &coreosK3sModel{}
		diags.Append(c.K3s.As(ctx, k3s, basetypes.ObjectAsOptions{})...)
	}
	var serve *coreosServeModel
	if !c.Serve.IsNull() && !c.Serve.IsUnknown() {
		serve = &coreosServeModel{}
		diags.Append(c.Serve.As(ctx, serve, basetypes.ObjectAsOptions{})...)
	}
	return iso, k3s, serve, diags
}

func extractBootstrapAddons(
	ctx context.Context,
	bs *managementBootstrapModel,
) (*bootstrapAddonsModel, diag.Diagnostics) {
	if bs == nil || bs.Addons.IsNull() || bs.Addons.IsUnknown() {
		return nil, nil
	}
	var ad bootstrapAddonsModel
	diags := bs.Addons.As(ctx, &ad, basetypes.ObjectAsOptions{})
	return &ad, diags
}

// defaultHelmTimeout bounds a Helm install when the release sets no timeout.
const defaultHelmTimeout = 10 * time.Minute

// addonSetFromModel converts an addons block to the backend set.
func addonSetFromModel(
	ctx context.Context,
	ad *bootstrapAddonsModel,
) (capi.AddonSet, diag.Diagnostics) {
	var set capi.AddonSet
	var diags diag.Diagnostics
	if ad == nil {
		return set, diags
	}
	var d diag.Diagnostics
	set.Prerequisites, d = stringList(ctx, ad.Prerequisites)
	diags.Append(d...)
	var rels []helmReleaseModel
	if !ad.Helm.IsNull() && !ad.Helm.IsUnknown() {
		diags.Append(ad.Helm.ElementsAs(ctx, &rels, false)...)
	}
	for _, rel := range rels {
		timeout := defaultHelmTimeout
		if s := rel.Timeout.ValueString(); s != "" {
			if dur, err := time.ParseDuration(s); err == nil {
				timeout = dur
			}
		}
		set.Helm = append(set.Helm, capi.HelmRelease{
			Name:       rel.Name.ValueString(),
			Namespace:  rel.Namespace.ValueString(),
			Chart:      rel.Chart.ValueString(),
			Repository: rel.Repository.ValueString(),
			Version:    rel.Version.ValueString(),
			Values:     rel.Values.ValueString(),
			Timeout:    timeout,
		})
	}
	set.Manifests, d = stringList(ctx, ad.Manifests)
	diags.Append(d...)
	return set, diags
}

// findInventoryMachine returns the inventory machine with the given hostname, or nil.
func findInventoryMachine(
	ctx context.Context,
	data *clusterResourceModel,
	hostname string,
) (*machineModel, diag.Diagnostics) {
	inv, diags := extractInventory(ctx, data)
	if inv == nil || inv.Machine.IsNull() || inv.Machine.IsUnknown() {
		return nil, diags
	}
	var machines []machineModel
	diags.Append(inv.Machine.ElementsAs(ctx, &machines, false)...)
	if diags.HasError() {
		return nil, diags
	}
	for i := range machines {
		if machines[i].Hostname.ValueString() == hostname {
			return &machines[i], diags
		}
	}
	return nil, diags
}

// stringList converts a list of strings; null or unknown yields nil.
func stringList(ctx context.Context, l types.List) ([]string, diag.Diagnostics) {
	if l.IsNull() || l.IsUnknown() {
		return nil, nil
	}
	var out []string
	diags := l.ElementsAs(ctx, &out, false)
	return out, diags
}

// extractProviders decodes a provider map. It returns nil for a null or
// unknown map so callers can treat "not configured" uniformly.
func extractProviders(
	ctx context.Context,
	m types.Map,
) (map[string]providerModel, diag.Diagnostics) {
	if m.IsNull() || m.IsUnknown() {
		return nil, nil
	}
	out := map[string]providerModel{}
	diags := m.ElementsAs(ctx, &out, false)
	return out, diags
}

// sortedProviderNames returns map keys in a stable order.
func sortedProviderNames(m map[string]providerModel) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// typedProviderMap pairs a provider map attribute with its type.
type typedProviderMap struct {
	Type capi.ProviderType
	Map  types.Map
}

// providerMaps lists the six provider map attributes in clusterctl install order.
func (data *clusterResourceModel) providerMaps(ctx context.Context) []typedProviderMap {
	null := types.MapNull(providerMapType().ElemType)
	pv := providersModel{
		Core:           null,
		Infrastructure: null,
		Bootstrap:      null,
		ControlPlane:   null,
		IPAM:           null,
		Addon:          null,
	}
	if mgmt, _ := extractManagement(
		ctx,
		data,
	); mgmt != nil && !mgmt.Providers.IsNull() &&
		!mgmt.Providers.IsUnknown() {
		_ = mgmt.Providers.As(ctx, &pv, basetypes.ObjectAsOptions{})
	}
	return []typedProviderMap{
		{capi.ProviderTypeCore, pv.Core},
		{capi.ProviderTypeBootstrap, pv.Bootstrap},
		{capi.ProviderTypeControlPlane, pv.ControlPlane},
		{capi.ProviderTypeInfrastructure, pv.Infrastructure},
		{capi.ProviderTypeIPAM, pv.IPAM},
		{capi.ProviderTypeAddon, pv.Addon},
	}
}

// extractProviderSet flattens all six maps into a capi.ProviderSet.
func extractProviderSet(
	ctx context.Context,
	data *clusterResourceModel,
) (capi.ProviderSet, diag.Diagnostics) {
	var diags diag.Diagnostics
	set := capi.ProviderSet{}
	for _, pm := range data.providerMaps(ctx) {
		entries, d := extractProviders(ctx, pm.Map)
		diags.Append(d...)
		for _, name := range sortedProviderNames(entries) {
			cfg, d := buildProviderConfig(ctx, name, pm.Type, entries[name])
			diags.Append(d...)
			set.Add(cfg)
		}
	}
	return set, diags
}

// extractInfrastructure reads the infrastructure block, nil when unset.
func extractInfrastructure(
	ctx context.Context,
	data *clusterResourceModel,
) (*infrastructureSpecModel, diag.Diagnostics) {
	if data.Infrastructure.IsNull() || data.Infrastructure.IsUnknown() {
		return nil, nil
	}
	var spec infrastructureSpecModel
	diags := data.Infrastructure.As(ctx, &spec, basetypes.ObjectAsOptions{})
	return &spec, diags
}

// extractControlPlane reads the control_plane block, nil when unset.
func extractControlPlane(
	ctx context.Context,
	data *clusterResourceModel,
) (*controlPlaneSpecModel, diag.Diagnostics) {
	if data.ControlPlane.IsNull() || data.ControlPlane.IsUnknown() {
		return nil, nil
	}
	var spec controlPlaneSpecModel
	diags := data.ControlPlane.As(ctx, &spec, basetypes.ObjectAsOptions{})
	return &spec, diags
}

// classModel is the class block: the ClusterClass the cluster generates.
type classModel struct {
	Name      types.String  `tfsdk:"name"`
	Variables types.Dynamic `tfsdk:"variables"`
	Patches   types.Dynamic `tfsdk:"patches"`
	Workers   types.Dynamic `tfsdk:"workers"`
	Bootstrap types.Object  `tfsdk:"bootstrap"` // classBootstrapModel
	// ControlPlane carries the class's spec.controlPlane.deletion and
	// .healthCheck.
	ControlPlane types.Object `tfsdk:"control_plane"` // classControlPlaneModel
}

// classControlPlaneModel is class.control_plane.
type classControlPlaneModel struct {
	Deletion    types.Dynamic `tfsdk:"deletion"`
	HealthCheck types.Dynamic `tfsdk:"health_check"`
}

func classControlPlaneAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"deletion": types.DynamicType, "health_check": types.DynamicType}
}

// classBootstrapModel names the worker classes' bootstrap provider.
type classBootstrapModel struct {
	Provider types.String `tfsdk:"provider"`
}

func classAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"name":      types.StringType,
		"variables": types.DynamicType,
		"patches":   types.DynamicType,
		"workers":   types.DynamicType,
		"bootstrap": types.ObjectType{AttrTypes: classBootstrapAttrTypes()},
		"control_plane": types.ObjectType{
			AttrTypes: classControlPlaneAttrTypes(),
		},
	}
}

func classBootstrapAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"provider": types.StringType}
}

// classWorkerKeys are the attributes of a class.workers entry.
var classWorkerKeys = map[string]bool{
	"machine_spec":   true,
	"bootstrap_spec": true,
	"failure_domain": true,
	"labels":         true,
	"annotations":    true,
	"deletion":       true,
	"health_check":   true,
}

// classWorkerKeyList names classWorkerKeys for a diagnostic.
var classWorkerKeyList = strings.Join(slices.Sorted(maps.Keys(classWorkerKeys)), ", ")

// extractClassSpec reads the class block as the engine's ClassSpec; nil
// without a class.
func extractClassSpec(
	ctx context.Context,
	data *clusterResourceModel,
) (*capi.ClassSpec, diag.Diagnostics) {
	if data.Class.IsNull() || data.Class.IsUnknown() {
		return nil, nil
	}
	var m classModel
	diags := data.Class.As(ctx, &m, basetypes.ObjectAsOptions{})
	if diags.HasError() {
		return nil, diags
	}
	spec := &capi.ClassSpec{Name: m.Name.ValueString()}
	if !m.Bootstrap.IsNull() && !m.Bootstrap.IsUnknown() {
		var b classBootstrapModel
		diags.Append(m.Bootstrap.As(ctx, &b, basetypes.ObjectAsOptions{})...)
		spec.BootstrapProvider = b.Provider.ValueString()
	}
	for _, f := range []struct {
		d    types.Dynamic
		into *[]any
		name string
	}{{m.Variables, &spec.Variables, "class.variables"}, {m.Patches, &spec.Patches, "class.patches"}} {
		v, d := dynamicToGo(f.d, f.name)
		diags.Append(d...)
		if v == nil {
			continue
		}
		list, ok := v.([]any)
		if !ok {
			diags.AddError("Invalid "+f.name, f.name+" must be a list, as CAPI defines it.")
			continue
		}
		*f.into = list
	}
	if !m.ControlPlane.IsNull() && !m.ControlPlane.IsUnknown() {
		var cp classControlPlaneModel
		diags.Append(m.ControlPlane.As(ctx, &cp, basetypes.ObjectAsOptions{})...)
		del, d := dynamicToMap(cp.Deletion)
		diags.Append(d...)
		hc, d := dynamicToMap(cp.HealthCheck)
		diags.Append(d...)
		spec.ControlPlaneDeletion, spec.ControlPlaneHealthCheck = del, hc
	}
	workers, d := classWorkers(m.Workers)
	diags.Append(d...)
	spec.Workers = workers
	return spec, diags
}

// classWorkers reads class.workers: an object keyed by worker class whose
// values carry machine_spec and bootstrap_spec (required), failure_domain,
// labels and annotations.
func classWorkers(d types.Dynamic) (map[string]capi.WorkerClassSpec, diag.Diagnostics) {
	v, diags := dynamicToGo(d, "class.workers")
	if v == nil || diags.HasError() {
		return nil, diags
	}
	byName, ok := v.(map[string]any)
	if !ok {
		diags.AddError(
			"Invalid class.workers",
			"class.workers must be an object keyed by worker class.",
		)
		return nil, diags
	}
	out := map[string]capi.WorkerClassSpec{}
	for name, raw := range byName {
		entry, ok := raw.(map[string]any)
		_, hasMachine := entry["machine_spec"]
		_, hasBootstrap := entry["bootstrap_spec"]
		if !ok || !hasMachine || !hasBootstrap {
			diags.AddError("Invalid class.workers", fmt.Sprintf(
				"class.workers.%s: machine_spec and bootstrap_spec are required.", name))
			continue
		}
		for k := range entry {
			if !classWorkerKeys[k] {
				diags.AddError("Invalid class.workers", fmt.Sprintf(
					"class.workers.%s: unknown attribute %q (%s).",
					name,
					k,
					classWorkerKeyList,
				))
			}
		}
		w := capi.WorkerClassSpec{}
		w.MachineSpec, _ = entry["machine_spec"].(map[string]any)
		w.BootstrapSpec, _ = entry["bootstrap_spec"].(map[string]any)
		if w.MachineSpec == nil {
			w.MachineSpec = map[string]any{}
		}
		if w.BootstrapSpec == nil {
			w.BootstrapSpec = map[string]any{}
		}
		w.FailureDomain, _ = entry["failure_domain"].(string)
		w.Labels = stringsOf(entry["labels"])
		w.Annotations = stringsOf(entry["annotations"])
		w.Deletion, _ = entry["deletion"].(map[string]any)
		w.HealthCheck, _ = entry["health_check"].(map[string]any)
		out[name] = w
	}
	return out, diags
}

// stringsOf reads an object of strings; nil otherwise.
func stringsOf(v any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, x := range m {
		if s, ok := x.(string); ok {
			out[k] = s
		}
	}
	return out
}

// extractTopologyVariables reads the top-level variables object.
func extractTopologyVariables(data *clusterResourceModel) (map[string]any, diag.Diagnostics) {
	v, diags := dynamicToGo(data.Variables, "variables")
	if v == nil || diags.HasError() {
		return nil, diags
	}
	m, ok := v.(map[string]any)
	if !ok {
		diags.AddError("Invalid variables", "variables must be an object keyed by variable name.")
		return nil, diags
	}
	return m, diags
}

// extractNetwork returns the Cluster.spec network settings (zero when unset).
func extractNetwork(
	ctx context.Context,
	data *clusterResourceModel,
) (capi.NetworkConfig, diag.Diagnostics) {
	var out capi.NetworkConfig
	var diags diag.Diagnostics
	if data.Network.IsNull() || data.Network.IsUnknown() {
		return out, diags
	}
	var nm clusterNetworkModel
	diags.Append(data.Network.As(ctx, &nm, basetypes.ObjectAsOptions{})...)
	if diags.HasError() {
		return out, diags
	}
	if !nm.ControlPlaneEndpoint.IsNull() && !nm.ControlPlaneEndpoint.IsUnknown() {
		var ep endpointModel
		diags.Append(nm.ControlPlaneEndpoint.As(ctx, &ep, basetypes.ObjectAsOptions{})...)
		out.ControlPlaneEndpoint = &capi.APIEndpoint{
			Host: ep.Host.ValueString(),
			Port: int32(ep.Port.ValueInt64()),
		}
	}
	ranges := func(obj types.Object) []string {
		if obj.IsNull() || obj.IsUnknown() {
			return nil
		}
		var r networkRangesModel
		diags.Append(obj.As(ctx, &r, basetypes.ObjectAsOptions{})...)
		cidrs, d := stringList(ctx, r.CIDRBlocks)
		diags.Append(d...)
		return cidrs
	}
	out.PodCIDRs = ranges(nm.Pods)
	out.ServiceCIDRs = ranges(nm.Services)
	if !nm.ServiceDomain.IsNull() && !nm.ServiceDomain.IsUnknown() {
		out.ServiceDomain = nm.ServiceDomain.ValueString()
	}
	return out, diags
}

// yamlObject decodes a YAML or JSON object attribute (e.g. yamlencode({...}))
// into plain Go values for the backend: integral numbers become int64, other
// numbers float64, sequences []any, mappings map[string]any, null nil. Null,
// unknown and blank yield nil; anything but an object is an error naming the
// attribute.
func yamlObject(s types.String, where string) (map[string]any, diag.Diagnostics) {
	var diags diag.Diagnostics
	if s.IsNull() || s.IsUnknown() || strings.TrimSpace(s.ValueString()) == "" {
		return nil, diags
	}
	jsonBytes, err := yaml.YAMLToJSON([]byte(s.ValueString()))
	if err != nil {
		diags.AddError(
			"Invalid "+where,
			fmt.Sprintf("%s is not valid YAML or JSON: %s.", where, err),
		)
		return nil, diags
	}
	dec := json.NewDecoder(bytes.NewReader(jsonBytes))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		diags.AddError(
			"Invalid "+where,
			fmt.Sprintf("%s is not valid YAML or JSON: %s.", where, err),
		)
		return nil, diags
	}
	m, ok := normalizeJSON(v).(map[string]any)
	if !ok {
		diags.AddError(
			"Invalid "+where,
			fmt.Sprintf(
				"%s must be a YAML/JSON object with the CRD's camelCase keys, e.g. yamlencode({ ... }).",
				where,
			),
		)
		return nil, diags
	}
	return m, diags
}

// normalizeJSON turns json.Number into int64 (integral) or float64, recursively.
func normalizeJSON(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		f, _ := t.Float64()
		return f
	case map[string]any:
		for k, x := range t {
			t[k] = normalizeJSON(x)
		}
		return t
	case []any:
		for i, x := range t {
			t[i] = normalizeJSON(x)
		}
		return t
	}
	return v
}

// splitNameVersion splits "name:version" (version optional).
func splitNameVersion(s string) (string, string) {
	parts := strings.SplitN(s, ":", 2)
	name := strings.TrimSpace(parts[0])
	if len(parts) == 2 {
		return name, strings.TrimSpace(parts[1])
	}
	return name, ""
}

// nullProviderModel is a providerModel with every attribute null.
func nullProviderModel() providerModel {
	return providerModel{
		Version:               types.StringNull(),
		FetchConfig:           types.ObjectNull(fetchConfigAttrTypes()),
		ConfigVariables:       types.MapNull(types.StringType),
		SecretConfigVariables: types.MapNull(types.StringType),
		Deployment:            types.ObjectNull(deploymentAttrTypes()),
		Manager:               types.ObjectNull(managerAttrTypes()),
		AdditionalManifests:   types.StringNull(),
		Namespace:             types.StringNull(),
		ManifestPatches:       types.ListNull(types.StringType),
		Patches:               types.ListNull(types.ObjectType{AttrTypes: patchAttrTypes()}),
		ResourceConfig:        types.StringNull(),
	}
}

func extractInventory(
	ctx context.Context,
	data *clusterResourceModel,
) (*inventoryModel, diag.Diagnostics) {
	if data.Inventory.IsNull() || data.Inventory.IsUnknown() {
		return nil, nil
	}
	var inv inventoryModel
	diags := data.Inventory.As(ctx, &inv, basetypes.ObjectAsOptions{})
	return &inv, diags
}

func extractWait(ctx context.Context, data *clusterResourceModel) (*waitModel, diag.Diagnostics) {
	if data.Wait.IsNull() || data.Wait.IsUnknown() {
		return nil, nil
	}
	var w waitModel
	diags := data.Wait.As(ctx, &w, basetypes.ObjectAsOptions{})
	return &w, diags
}

func extractStatus(ctx context.Context, data *clusterResourceModel) *statusModel {
	if data.Status.IsNull() || data.Status.IsUnknown() {
		return nil
	}
	var st statusModel
	if d := data.Status.As(ctx, &st, basetypes.ObjectAsOptions{}); d.HasError() {
		return nil
	}
	return &st
}

// --- State Population Helpers ---

func stringOrNull(s string) types.String {
	if s == "" {
		return types.StringNull()
	}
	return types.StringValue(s)
}

// setStatusWithFallback writes status from a result, keeping the previous
// value of anything the result does not carry. The bootstrap cluster is
// kept only while the pivot is unfinished (a Read through the bootstrap
// learns nothing about it, and destroy needs its name); a finished create
// clears it.
func setStatusWithFallback(
	ctx context.Context,
	data *clusterResourceModel,
	result *capi.ClusterResult,
	prevStatus *statusModel,
	phase capi.Phase,
) diag.Diagnostics {
	var diags diag.Diagnostics
	bootstrap := types.StringNull()
	switch {
	case result.BootstrapCluster != nil && result.BootstrapCluster.Name != "":
		bootstrap = types.StringValue(result.BootstrapCluster.Name)
	case prevStatus != nil && !pivotComplete(prevStatus):
		bootstrap = prevStatus.BootstrapCluster
	}
	keep := func(got string, prev types.String) string {
		if got == "" && prevStatus != nil && !prev.IsNull() {
			return prev.ValueString()
		}
		return got
	}
	var prevEndpoint, prevCA, prevDesc types.String
	if prevStatus != nil {
		prevEndpoint, prevCA, prevDesc = prevStatus.Endpoint, prevStatus.CACertificate, prevStatus.Description
	}
	conditions := types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()})
	if len(result.Conditions) > 0 {
		models := make([]conditionModel, 0, len(result.Conditions))
		for _, c := range result.Conditions {
			models = append(
				models,
				conditionModel{
					Type:    types.StringValue(c.Type),
					Status:  types.StringValue(c.Status),
					Reason:  stringOrNull(c.Reason),
					Message: stringOrNull(c.Message),
				},
			)
		}
		list, d := types.ListValueFrom(
			ctx,
			types.ObjectType{AttrTypes: conditionAttrTypes()},
			models,
		)
		diags.Append(d...)
		conditions = list
	} else if prevStatus != nil && !prevStatus.Conditions.IsNull() {
		conditions = prevStatus.Conditions
	}
	status := statusModel{
		Phase:            types.StringValue(string(phase)),
		Error:            types.StringNull(),
		Endpoint:         stringOrNull(keep(result.Endpoint, prevEndpoint)),
		CACertificate:    stringOrNull(keep(result.CACertificate, prevCA)),
		Description:      stringOrNull(keep(result.ClusterDescription, prevDesc)),
		BootstrapCluster: bootstrap,
		Conditions:       conditions,
	}
	val, d := types.ObjectValueFrom(ctx, statusAttrTypes(), status)
	diags.Append(d...)
	if diags.HasError() {
		return diags
	}
	data.Status = val
	return diags
}

// setPartialStatus records where a create stopped: the phase, the error and
// the bootstrap cluster left in place.
// setPartialStatus records a failed create's phase and error, with what the
// run learnt about reaching the cluster. bootstrapDeleted clears the
// bootstrap name once it is gone: a live node is a cluster member then and
// must not be powered off as a bootstrap again.
func setPartialStatus(
	ctx context.Context,
	data *clusterResourceModel,
	pe *capi.PhaseError,
	prevStatus *statusModel,
	bootstrapDeleted bool,
) diag.Diagnostics {
	status := statusModel{
		Phase:            types.StringValue(string(pe.Phase)),
		Error:            types.StringValue(pe.Err.Error()),
		Endpoint:         types.StringNull(),
		CACertificate:    types.StringNull(),
		Description:      types.StringNull(),
		BootstrapCluster: types.StringNull(),
		Conditions:       types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
	}
	switch {
	case bootstrapDeleted:
	case pe.Bootstrap != nil:
		status.BootstrapCluster = types.StringValue(pe.Bootstrap.Name)
	case prevStatus != nil:
		status.BootstrapCluster = prevStatus.BootstrapCluster
	}
	if prevStatus != nil {
		status.Endpoint, status.CACertificate = prevStatus.Endpoint, prevStatus.CACertificate
	}
	if pe.Result != nil && pe.Result.Endpoint != "" {
		status.Endpoint = types.StringValue(pe.Result.Endpoint)
		status.CACertificate = stringOrNull(pe.Result.CACertificate)
	}
	val, diags := types.ObjectValueFrom(ctx, statusAttrTypes(), status)
	if diags.HasError() {
		return diags
	}
	data.Status = val
	return nil
}

// nullStatusModel is a status with every field null.
func nullStatusModel() statusModel {
	return statusModel{
		Phase:            types.StringNull(),
		Error:            types.StringNull(),
		Endpoint:         types.StringNull(),
		CACertificate:    types.StringNull(),
		Description:      types.StringNull(),
		BootstrapCluster: types.StringNull(),
		Conditions:       types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
	}
}

func nullStatus(ctx context.Context, data *clusterResourceModel) diag.Diagnostics {
	val, diags := types.ObjectValueFrom(ctx, statusAttrTypes(), nullStatusModel())
	if diags.HasError() {
		return diags
	}
	data.Status = val
	return nil
}

// --- Option Builders ---

func buildCreateOptions(
	ctx context.Context,
	data *clusterResourceModel,
) (*capi.CreateClusterOptions, diag.Diagnostics) {
	var diags diag.Diagnostics
	opts := &capi.CreateClusterOptions{
		Name:      data.Name.ValueString(),
		Namespace: data.Namespace.ValueString(),
		Wait:      capi.DefaultWaitOptions(),
	}
	if opts.Namespace == "" {
		opts.Namespace = "default"
	}
	if !data.KubernetesVersion.IsNull() && !data.KubernetesVersion.IsUnknown() {
		opts.KubernetesVersion = data.KubernetesVersion.ValueString()
	}

	// Management: a self-managed cluster installs management.providers on
	// its bootstrap cluster and on itself; the caller decides the
	// management kubeconfig.
	mgmt, d := extractManagement(ctx, data)
	diags.Append(d...)
	if mgmt != nil {
		opts.SelfManaged = mgmt.SelfManaged.ValueBool()
	}
	providers, d := extractProviderSet(ctx, data)
	diags.Append(d...)
	opts.Providers = providers

	// Cluster.spec network settings
	network, d := extractNetwork(ctx, data)
	diags.Append(d...)
	opts.Network = network

	// Direct mode: the infrastructure object and the control plane; topology
	// mode: the class. Replicas apply to both.
	if infra, d := extractInfrastructure(ctx, data); infra != nil {
		diags.Append(d...)
		opts.Infrastructure.Provider = infra.Provider.ValueString()
		// Merged over the provider's defaults and resource_config: a null
		// member deletes.
		spec, d := dynamicToPatch(infra.Spec)
		diags.Append(d...)
		opts.Infrastructure.Spec = spec
	}
	if cp, d := extractControlPlane(ctx, data); cp != nil {
		diags.Append(d...)
		opts.ControlPlane.Provider = cp.Provider.ValueString()
		if !cp.Replicas.IsNull() && !cp.Replicas.IsUnknown() {
			v := cp.Replicas.ValueInt64()
			opts.ControlPlane.Replicas = &v
		}
		if ref := refFromModel(ctx, cp.Infrastructure, &diags); ref != nil {
			opts.ControlPlane.Template = &capi.TemplateRef{
				APIVersion: ref.APIVersion,
				Kind:       ref.Kind,
				Name:       ref.Name,
			}
		}
		machineSpec, d := dynamicToMap(cp.MachineSpec)
		diags.Append(d...)
		if !cp.MachineSpec.IsNull() && !cp.MachineSpec.IsUnknown() && machineSpec == nil {
			machineSpec = map[string]any{}
		}
		opts.ControlPlane.TemplateSpec = machineSpec
		spec, d := dynamicToPatch(cp.Spec)
		diags.Append(d...)
		opts.ControlPlane.Spec = spec
	}
	class, d := extractClassSpec(ctx, data)
	diags.Append(d...)
	opts.Class = class
	vars, d := extractTopologyVariables(data)
	diags.Append(d...)
	opts.TopologyVariables = vars

	// Wait
	wait, d := extractWait(ctx, data)
	diags.Append(d...)
	opts.WaitForReady = true
	if wait != nil {
		conditions, d := stringList(ctx, wait.Conditions)
		diags.Append(d...)
		if !wait.Conditions.IsNull() && !wait.Conditions.IsUnknown() {
			opts.WaitForReady = len(conditions) > 0
			opts.Wait.Conditions = conditions
		}
	}
	// The waits get what is left of the operation's timeout.
	opts.Wait.Timeout = remaining(ctx, defaultClusterUpdateTimeout)

	// Inventory: the machines CAPT may claim, and which of them hosts the
	// bootstrap cluster.
	inv, d := extractInventory(ctx, data)
	diags.Append(d...)
	if inv != nil {
		opts.ManageInventory = inv.Manage.IsNull() || inv.Manage.IsUnknown() ||
			inv.Manage.ValueBool()
		machines, d := extractInventoryMachines(ctx, inv)
		diags.Append(d...)
		opts.Inventory = machines
	}
	opts.BootstrapMachine = bootstrapMachineHostname(ctx, data)

	// Raw manifests for the management cluster.
	manifests, d := extractManifests(ctx, data)
	diags.Append(d...)
	opts.ManagementManifests = manifests

	// The bootstrap cluster's own stack, uninstalled again before the pivot.
	if mgmt != nil {
		bs, d := extractManagementBootstrap(ctx, mgmt)
		diags.Append(d...)
		ad, d := extractBootstrapAddons(ctx, bs)
		diags.Append(d...)
		opts.BootstrapAddons, d = addonSetFromModel(ctx, ad)
		diags.Append(d...)
		// What a live node starts itself, stopped where the addons are
		// uninstalled.
		if bs != nil {
			switch bs.Type.ValueString() {
			case bootstrapTypeKairos:
				k, d := extractKairos(ctx, bs)
				diags.Append(d...)
				if k != nil {
					opts.BootstrapWorkloads, d = workloadSelectors(ctx, k.Workloads)
					diags.Append(d...)
				}
			case bootstrapTypeCoreOS:
				c, d := extractCoreOS(ctx, bs)
				diags.Append(d...)
				if c != nil {
					opts.BootstrapWorkloads, d = workloadSelectors(ctx, c.Workloads)
					diags.Append(d...)
				}
			}
		}
	}

	return opts, diags
}

// workloadSelectors is management.bootstrap.kairos.workloads or
// management.bootstrap.coreos.workloads for the engine.
func workloadSelectors(
	ctx context.Context,
	list types.List,
) ([]capi.WorkloadSelector, diag.Diagnostics) {
	if list.IsNull() || list.IsUnknown() {
		return nil, nil
	}
	var entries []workloadSelectorModel
	diags := list.ElementsAs(ctx, &entries, false)
	out := make([]capi.WorkloadSelector, 0, len(entries))
	for _, e := range entries {
		out = append(out, capi.WorkloadSelector{
			Namespace: e.Namespace.ValueString(),
			Selector:  e.Selector.ValueString(),
		})
	}
	return out, diags
}

// Bootstrap types (management.bootstrap.type).
const (
	bootstrapTypeKind   = "kind"
	bootstrapTypeKairos = "kairos"
	bootstrapTypeCoreOS = "coreos"
)

// liveNode reports a bootstrap type that boots a disposable live node on an
// inventory machine (kairos, coreos) rather than a kind cluster.
func liveNode(bootstrapType string) bool {
	return bootstrapType == bootstrapTypeKairos || bootstrapType == bootstrapTypeCoreOS
}

// bootstrapType is management.bootstrap.type ("kind" when the block sets
// none), or "" without a bootstrap block.
func bootstrapType(ctx context.Context, data *clusterResourceModel) string {
	mgmt, _ := extractManagement(ctx, data)
	bs, _ := extractManagementBootstrap(ctx, mgmt)
	if bs == nil {
		return ""
	}
	if bs.Type.IsNull() || bs.Type.IsUnknown() || bs.Type.ValueString() == "" {
		return "kind"
	}
	return bs.Type.ValueString()
}

// bootstrapMachineHostname is management.bootstrap.machine when the bootstrap
// cluster runs on an inventory machine (type "kairos" or "coreos"), else "".
func bootstrapMachineHostname(ctx context.Context, data *clusterResourceModel) string {
	mgmt, _ := extractManagement(ctx, data)
	bs, _ := extractManagementBootstrap(ctx, mgmt)
	if bs == nil || !liveNode(bs.Type.ValueString()) {
		return ""
	}
	if bs.Machine.IsNull() || bs.Machine.IsUnknown() {
		return ""
	}
	return bs.Machine.ValueString()
}

// extractInventoryMachines converts inventory.machine entries to the backend type.
func extractInventoryMachines(
	ctx context.Context,
	inv *inventoryModel,
) ([]capi.InventoryMachine, diag.Diagnostics) {
	var diags diag.Diagnostics
	if inv == nil || inv.Machine.IsNull() || inv.Machine.IsUnknown() {
		return nil, diags
	}
	var models []machineModel
	diags.Append(inv.Machine.ElementsAs(ctx, &models, false)...)
	if diags.HasError() {
		return nil, diags
	}
	out := make([]capi.InventoryMachine, 0, len(models))
	for _, m := range models {
		im := capi.InventoryMachine{Hostname: m.Hostname.ValueString()}
		if !m.Network.IsNull() && !m.Network.IsUnknown() {
			var n networkModel
			diags.Append(m.Network.As(ctx, &n, basetypes.ObjectAsOptions{})...)
			im.IP = n.IPAddress.ValueString()
			im.Netmask = n.Netmask.ValueString()
			im.Gateway = n.Gateway.ValueString()
			im.MAC = n.MACAddress.ValueString()
			im.VLANID = n.VLANID.ValueString()
			ns, d := stringList(ctx, n.Nameservers)
			diags.Append(d...)
			im.Nameservers = ns
		}
		if !m.Disk.IsNull() && !m.Disk.IsUnknown() {
			var d diskModel
			diags.Append(m.Disk.As(ctx, &d, basetypes.ObjectAsOptions{})...)
			im.Disk = d.Device.ValueString()
		}
		if !m.BMC.IsNull() && !m.BMC.IsUnknown() {
			var b bmcModel
			diags.Append(m.BMC.As(ctx, &b, basetypes.ObjectAsOptions{})...)
			im.BMC = &capi.InventoryBMC{
				Address:  b.Address.ValueString(),
				Username: b.Username.ValueString(),
				Password: b.Password.ValueString(),
			}
		}
		if !m.Labels.IsNull() && !m.Labels.IsUnknown() {
			im.Labels = map[string]string{}
			diags.Append(m.Labels.ElementsAs(ctx, &im.Labels, false)...)
		}
		out = append(out, im)
	}
	return out, diags
}

// extractManifests returns manifests.management as raw YAML documents.
func extractManifests(
	ctx context.Context,
	data *clusterResourceModel,
) ([][]byte, diag.Diagnostics) {
	var diags diag.Diagnostics
	if data.Manifests.IsNull() || data.Manifests.IsUnknown() {
		return nil, diags
	}
	var m manifestsModel
	diags.Append(data.Manifests.As(ctx, &m, basetypes.ObjectAsOptions{})...)
	if diags.HasError() {
		return nil, diags
	}
	// Secrets first: an object that reads one (an IPAM instance, a BMC
	// connection) finds it.
	secrets, d := stringList(ctx, m.Secrets)
	diags.Append(d...)
	docs, d := stringList(ctx, m.Management)
	diags.Append(d...)
	docs = append(secrets, docs...)
	out := make([][]byte, 0, len(docs))
	for _, doc := range docs {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		out = append(out, []byte(doc))
	}
	return out, diags
}

// buildProviderConfig converts one provider map entry into a capi.ProviderConfig.
func buildProviderConfig(
	ctx context.Context,
	name string,
	typ capi.ProviderType,
	pm providerModel,
) (capi.ProviderConfig, diag.Diagnostics) {
	var diags diag.Diagnostics
	ac := capi.ProviderConfig{Name: name, Type: typ}
	if !pm.Version.IsNull() && !pm.Version.IsUnknown() {
		ac.Version = pm.Version.ValueString()
	}

	// ResourceConfig
	rc, d := yamlObject(
		pm.ResourceConfig,
		fmt.Sprintf("%s[%q].resource_config", providerAttrName(typ), name),
	)
	diags.Append(d...)
	ac.ResourceConfig = rc

	// ConfigVariables
	if !pm.ConfigVariables.IsNull() && !pm.ConfigVariables.IsUnknown() {
		vars := map[string]string{}
		diags.Append(pm.ConfigVariables.ElementsAs(ctx, &vars, false)...)
		ac.ConfigVariables = vars
	}

	// SecretConfigVariables
	if !pm.SecretConfigVariables.IsNull() && !pm.SecretConfigVariables.IsUnknown() {
		vars := map[string]string{}
		diags.Append(pm.SecretConfigVariables.ElementsAs(ctx, &vars, false)...)
		ac.SecretConfigVariables = vars
	}

	// FetchConfig
	if !pm.FetchConfig.IsNull() && !pm.FetchConfig.IsUnknown() {
		var fc fetchConfigModel
		diags.Append(pm.FetchConfig.As(ctx, &fc, basetypes.ObjectAsOptions{})...)
		ac.FetchConfig = &capi.FetchConfig{
			Owner:      fc.Owner.ValueString(),
			Repository: fc.Repository.ValueString(),
			URL:        fc.URL.ValueString(),
			OCI:        fc.OCI.ValueString(),
		}
	}

	// Deployment
	if !pm.Deployment.IsNull() && !pm.Deployment.IsUnknown() {
		var dep deploymentModel
		diags.Append(pm.Deployment.As(ctx, &dep, basetypes.ObjectAsOptions{})...)
		ac.Deployment = &capi.DeploymentConfig{}
		if !dep.Replicas.IsNull() {
			r := dep.Replicas.ValueInt64()
			ac.Deployment.Replicas = &r
		}
		if !dep.NodeSelector.IsNull() {
			ns := map[string]string{}
			diags.Append(dep.NodeSelector.ElementsAs(ctx, &ns, false)...)
			ac.Deployment.NodeSelector = ns
		}
		if !dep.ServiceAccountName.IsNull() {
			ac.Deployment.ServiceAccountName = dep.ServiceAccountName.ValueString()
		}
		if !dep.Containers.IsNull() && !dep.Containers.IsUnknown() {
			var containers []containerModel
			diags.Append(dep.Containers.ElementsAs(ctx, &containers, false)...)
			for _, c := range containers {
				cc := capi.ContainerConfig{Name: c.Name.ValueString()}
				if !c.ImageURL.IsNull() {
					cc.ImageURL = c.ImageURL.ValueString()
				}
				if !c.Args.IsNull() {
					args := map[string]string{}
					diags.Append(c.Args.ElementsAs(ctx, &args, false)...)
					cc.Args = args
				}
				if !c.Command.IsNull() {
					var cmd []string
					diags.Append(c.Command.ElementsAs(ctx, &cmd, false)...)
					cc.Command = cmd
				}
				ac.Deployment.Containers = append(ac.Deployment.Containers, cc)
			}
		}
	}

	// Manager
	if !pm.Manager.IsNull() && !pm.Manager.IsUnknown() {
		var mgr managerModel
		diags.Append(pm.Manager.As(ctx, &mgr, basetypes.ObjectAsOptions{})...)
		ac.Manager = &capi.ManagerConfig{}
		if !mgr.ProfilerAddress.IsNull() {
			ac.Manager.ProfilerAddress = mgr.ProfilerAddress.ValueString()
		}
		if !mgr.MaxConcurrentReconciles.IsNull() {
			v := mgr.MaxConcurrentReconciles.ValueInt64()
			ac.Manager.MaxConcurrentReconciles = &v
		}
		if !mgr.Verbosity.IsNull() {
			v := mgr.Verbosity.ValueInt64()
			ac.Manager.Verbosity = &v
		}
		if !mgr.FeatureGates.IsNull() {
			gates := map[string]bool{}
			diags.Append(mgr.FeatureGates.ElementsAs(ctx, &gates, false)...)
			ac.Manager.FeatureGates = gates
		}
		if !mgr.AdditionalArgs.IsNull() {
			args := map[string]string{}
			diags.Append(mgr.AdditionalArgs.ElementsAs(ctx, &args, false)...)
			ac.Manager.AdditionalArgs = args
		}
	}

	// AdditionalManifests
	if !pm.AdditionalManifests.IsNull() && !pm.AdditionalManifests.IsUnknown() {
		ac.AdditionalManifests = pm.AdditionalManifests.ValueString()
	}

	// Namespace: clusterctl's target namespace for this provider.
	if !pm.Namespace.IsNull() && !pm.Namespace.IsUnknown() {
		ac.Namespace = pm.Namespace.ValueString()
	}

	// ManifestPatches
	if !pm.ManifestPatches.IsNull() && !pm.ManifestPatches.IsUnknown() {
		var patches []string
		diags.Append(pm.ManifestPatches.ElementsAs(ctx, &patches, false)...)
		ac.ManifestPatches = patches
	}

	// Patches
	if !pm.Patches.IsNull() && !pm.Patches.IsUnknown() {
		var patchModels []patchModel
		diags.Append(pm.Patches.ElementsAs(ctx, &patchModels, false)...)
		for _, pm := range patchModels {
			pc := capi.PatchConfig{}
			if !pm.Patch.IsNull() {
				pc.Patch = pm.Patch.ValueString()
			}
			if !pm.Target.IsNull() && !pm.Target.IsUnknown() {
				var sel patchSelectorModel
				diags.Append(pm.Target.As(ctx, &sel, basetypes.ObjectAsOptions{})...)
				pc.Target = &capi.PatchSelector{}
				if !sel.Group.IsNull() {
					pc.Target.Group = sel.Group.ValueString()
				}
				if !sel.Version.IsNull() {
					pc.Target.Version = sel.Version.ValueString()
				}
				if !sel.Kind.IsNull() {
					pc.Target.Kind = sel.Kind.ValueString()
				}
				if !sel.Name.IsNull() {
					pc.Target.Name = sel.Name.ValueString()
				}
				if !sel.Namespace.IsNull() {
					pc.Target.Namespace = sel.Namespace.ValueString()
				}
				if !sel.LabelSelector.IsNull() {
					pc.Target.LabelSelector = sel.LabelSelector.ValueString()
				}
			}
			ac.Patches = append(ac.Patches, pc)
		}
	}

	return ac, diags
}

// --- Inventory Validation ---

func validateInventory(
	ctx context.Context,
	inv *inventoryModel,
	cpCount int64,
	diags *diag.Diagnostics,
) {
	if inv == nil {
		return
	}

	hasSource := !inv.Source.IsNull() && inv.Source.ValueString() != ""
	hasMachines := !inv.Machine.IsNull() && !inv.Machine.IsUnknown()
	if hasSource && hasMachines {
		diags.AddError("Invalid inventory", "Specify either source or machine, not both.")
		return
	}

	if !hasMachines {
		return
	}

	var machines []machineModel
	diags.Append(inv.Machine.ElementsAs(ctx, &machines, false)...)
	if diags.HasError() {
		return
	}

	hostnames := map[string]bool{}
	ips := map[string]bool{}
	macs := map[string]bool{}

	for _, m := range machines {
		h := m.Hostname.ValueString()
		if hostnames[h] {
			diags.AddError(
				"Duplicate hostname",
				fmt.Sprintf("hostname %q appears more than once", h),
			)
		}
		hostnames[h] = true

		var net networkModel
		diags.Append(m.Network.As(ctx, &net, basetypes.ObjectAsOptions{})...)
		if diags.HasError() {
			return
		}

		ip := net.IPAddress.ValueString()
		if ips[ip] {
			diags.AddError("Duplicate IP", fmt.Sprintf("ip_address %q appears more than once", ip))
		}
		ips[ip] = true

		mac := net.MACAddress.ValueString()
		if macs[mac] {
			diags.AddError(
				"Duplicate MAC",
				fmt.Sprintf("mac_address %q appears more than once", mac),
			)
		}
		macs[mac] = true
	}

	// Role counting
	cpMachines := 0
	for _, m := range machines {
		labels := map[string]string{}
		if !m.Labels.IsNull() {
			diags.Append(m.Labels.ElementsAs(ctx, &labels, false)...)
		}
		if labels["type"] == "cp" {
			cpMachines++
		}
	}
	// Only an inventory that seats control planes is held to the count: one
	// that labels none leaves them to Hardware from elsewhere (a
	// manifests.management object, as the talos example's pivot seeds its
	// control plane, capi_hardware or capi_object), which CAPT checks as the
	// machines come.
	if cpMachines > 0 && int64(cpMachines) < cpCount {
		diags.AddError(
			"Insufficient hardware",
			fmt.Sprintf(
				"Need %d control plane machines (type=cp label), have %d",
				cpCount,
				cpMachines,
			),
		)
	}
}

// --- Provider Validation ---

// validateProviderEntry checks the static rules of one provider map entry.
func validateProviderEntry(
	ctx context.Context,
	typ capi.ProviderType,
	name string,
	pm providerModel,
	diags *diag.Diagnostics,
) {
	where := fmt.Sprintf("%s[%q]", providerAttrName(typ), name)

	if !pm.FetchConfig.IsNull() && !pm.FetchConfig.IsUnknown() {
		var fc fetchConfigModel
		diags.Append(pm.FetchConfig.As(ctx, &fc, basetypes.ObjectAsOptions{})...)
		set := func(s types.String) bool { return !s.IsNull() && !s.IsUnknown() && s.ValueString() != "" }
		hasURL, hasOCI := set(fc.URL), set(fc.OCI)
		hasRepoParts := set(fc.Owner) || set(fc.Repository)
		switch {
		case hasURL && hasOCI:
			diags.AddError(
				"Invalid fetch_config",
				where+".fetch_config: url and oci are mutually exclusive.",
			)
		case (hasURL || hasOCI) && hasRepoParts:
			diags.AddError(
				"Invalid fetch_config",
				where+".fetch_config: owner/repository cannot be combined with url or oci.",
			)
		}
	}

	hasManifestPatches := !pm.ManifestPatches.IsNull() && !pm.ManifestPatches.IsUnknown() &&
		len(pm.ManifestPatches.Elements()) > 0
	hasPatches := !pm.Patches.IsNull() && !pm.Patches.IsUnknown() && len(pm.Patches.Elements()) > 0
	if hasManifestPatches && hasPatches {
		diags.AddError(
			"Invalid provider patches",
			where+": manifest_patches and patches cannot be used together.",
		)
	}

	if !pm.ResourceConfig.IsNull() && !pm.ResourceConfig.IsUnknown() {
		switch typ {
		case capi.ProviderTypeInfrastructure,
			capi.ProviderTypeControlPlane,
			capi.ProviderTypeBootstrap:
			_, d := yamlObject(pm.ResourceConfig, where+".resource_config")
			diags.Append(d...)
		default:
			diags.AddError(
				"Invalid resource_config",
				where+".resource_config: only infrastructure, control_plane and bootstrap providers own a cluster object; remove it here.",
			)
		}
	}
}

// providerAttrName maps a provider type to its schema attribute name.
func providerAttrName(typ capi.ProviderType) string {
	if typ == capi.ProviderTypeControlPlane {
		return "control_plane"
	}
	return string(typ)
}
