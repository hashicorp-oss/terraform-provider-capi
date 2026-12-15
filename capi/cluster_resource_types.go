// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// The attr.Type maps of every nested object in the capi_cluster schema
// (attr_types_test.go checks each against the schema).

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
		"installer":      types.StringType,
	}
}

func infrastructureSpecAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"provider": types.StringType,
		"kind":     types.StringType,
		"spec":     types.DynamicType,
	}
}

func controlPlaneSpecAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"provider": types.StringType,
		"kind":     types.StringType,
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
		"kind":       types.ObjectType{AttrTypes: kindBootstrapAttrTypes()},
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
