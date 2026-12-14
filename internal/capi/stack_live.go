// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"encoding/json"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// NodeNetworkAnnotation is where capi_cluster records network.nodes on the
// Cluster it applies, so a pool seeds the Hardware it creates the way the
// cluster seeds its control planes'. JSON of a NetworkSeed.
const NodeNetworkAnnotation = "terraform-provider-capi/node-network"

// NodeNetworkAnnotationValue is the annotation value for seed.
func NodeNetworkAnnotationValue(seed NetworkSeed) (string, error) {
	data, err := json.Marshal(seed)
	if err != nil {
		return "", fmt.Errorf("encoding the node network: %w", err)
	}
	return string(data), nil
}

// NodeNetworkFromLive reads the node network a Cluster records; false when
// it records none (a cluster no v7 capi_cluster has applied yet).
func NodeNetworkFromLive(cluster *unstructured.Unstructured) (NetworkSeed, bool, error) {
	value, ok := cluster.GetAnnotations()[NodeNetworkAnnotation]
	if !ok {
		return NetworkSeed{}, false, nil
	}
	var seed NetworkSeed
	if err := json.Unmarshal([]byte(value), &seed); err != nil {
		return NetworkSeed{}, false, fmt.Errorf(
			"cluster %s/%s: annotation %s: %w",
			cluster.GetNamespace(), cluster.GetName(), NodeNetworkAnnotation, err,
		)
	}
	return seed, true, nil
}

// StackFromLive is the stack a live cluster was rendered with, as far as a
// pool needs it: chosen by the ClusterClass's infrastructure template kind
// (Tinkerbell* is tinkerbell_talos, Docker* docker_kubeadm). A talos stack
// takes the address pool and install Task from the control plane's machine
// template, which every worker template shares; the class carries no record
// of them until a v7 capi_cluster applies it, and a pool may import before
// that.
func StackFromLive(
	cluster, class, controlPlaneMachineTemplate *unstructured.Unstructured,
	_ *KindCatalog,
) (Stack, StackCluster, error) {
	c := stackClusterFromLive(cluster)
	kind, _, _ := unstructured.NestedString(
		class.Object, "spec", "infrastructure", "templateRef", "kind",
	)
	switch {
	case strings.HasPrefix(kind, "Tinkerbell"):
		if controlPlaneMachineTemplate == nil {
			return nil, c, fmt.Errorf(
				"ClusterClass %s/%s: no control-plane machine template to read the address pool and install Task from",
				class.GetNamespace(),
				class.GetName(),
			)
		}
		spec, _, _ := unstructured.NestedMap(
			controlPlaneMachineTemplate.Object, "spec", "template", "spec",
		)
		s := TinkerbellTalosStack{}
		s.Addresses.APIGroup, _, _ = unstructured.NestedString(spec, "addressFromPool", "apiGroup")
		s.Addresses.Kind, _, _ = unstructured.NestedString(spec, "addressFromPool", "kind")
		s.Addresses.Name, _, _ = unstructured.NestedString(spec, "addressFromPool", "name")
		tasks, _, _ := unstructured.NestedSlice(spec, "tasks")
		for _, task := range tasks {
			m, ok := task.(map[string]any)
			if !ok {
				continue
			}
			if name, _, _ := unstructured.NestedString(m, "taskRef", "name"); name != "" {
				s.InstallTask = name
				break
			}
		}
		return s, c, nil
	case strings.HasPrefix(kind, "Docker"):
		return DockerKubeadmStack{}, c, nil
	default:
		return nil, c, fmt.Errorf(
			"ClusterClass %s/%s: infrastructure template kind %q is no stack this provider renders (tinkerbell_talos, docker_kubeadm)",
			class.GetNamespace(),
			class.GetName(),
			kind,
		)
	}
}

// stackClusterFromLive reads a topology Cluster's identity, version and
// network.
func stackClusterFromLive(cluster *unstructured.Unstructured) StackCluster {
	c := StackCluster{Name: cluster.GetName(), Namespace: cluster.GetNamespace()}
	c.KubernetesVersion, _, _ = unstructured.NestedString(
		cluster.Object, "spec", "topology", "version",
	)
	c.Network.PodCIDRs, _, _ = unstructured.NestedStringSlice(
		cluster.Object, "spec", "clusterNetwork", "pods", "cidrBlocks",
	)
	c.Network.ServiceCIDRs, _, _ = unstructured.NestedStringSlice(
		cluster.Object, "spec", "clusterNetwork", "services", "cidrBlocks",
	)
	c.Network.ServiceDomain, _, _ = unstructured.NestedString(
		cluster.Object, "spec", "clusterNetwork", "serviceDomain",
	)
	return c
}

// PoolSelectorFromLive reads a Tinkerbell worker class's board selection
// from its TinkerbellMachineTemplate, as WorkerClass renders it: the variant
// its required affinity matches, and whether a required term also takes
// auto-discovered Hardware.
func PoolSelectorFromLive(machineTemplate *unstructured.Unstructured) (string, bool) {
	if machineTemplate == nil {
		return "", false
	}
	required, _, _ := unstructured.NestedSlice(machineTemplate.Object,
		"spec", "template", "spec", "hardwareAffinity", "required")
	var variant string
	var discovered bool
	for _, term := range required {
		m, _ := term.(map[string]any)
		if v, ok, _ := unstructured.NestedString(
			m, "labelSelector", "matchLabels", tinkerbellVariantLabel,
		); ok {
			variant = v
		}
		exprs, _, _ := unstructured.NestedSlice(m, "labelSelector", "matchExpressions")
		for _, e := range exprs {
			if em, _ := e.(map[string]any); em["key"] == "tinkerbell.org/auto-discovered" {
				discovered = true
			}
		}
	}
	return variant, discovered
}

// PoolOverridesFromLive reads a pool's Talos overrides back from its
// topology entry's variable overrides, by name, as PoolVariables renders
// them.
func PoolOverridesFromLive(vars map[string]any) (PoolOverrides, error) {
	var out PoolOverrides
	if v, ok := vars[talosVariableImage]; ok {
		m, isMap := v.(map[string]any)
		if !isMap {
			return out, fmt.Errorf("variable %s is a %T, not an object", talosVariableImage, v)
		}
		img := &TalosImage{
			Extensions:      anyStrings(m["extensions"]),
			ExtraKernelArgs: anyStrings(m["extraKernelArgs"]),
		}
		img.Bootloader, _ = m["bootloader"].(string)
		if o, ok := m["overlay"].(map[string]any); ok {
			img.Overlay = &TalosOverlay{}
			img.Overlay.Name, _ = o["name"].(string)
			img.Overlay.Image, _ = o["image"].(string)
		}
		out.TalosImage = img
	}
	if v, ok := vars[talosVariableWorkerPatches]; ok {
		list, isList := v.([]any)
		if !isList {
			return out, fmt.Errorf(
				"variable %s is a %T, not a list", talosVariableWorkerPatches, v,
			)
		}
		out.ConfigPatches = anyStrings(list)
	}
	return out, nil
}

func anyStrings(v any) []string {
	list, _ := v.([]any)
	if len(list) == 0 {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// StackMachineFromLive reads a machine back from its v1alpha2 Hardware, as
// MachineObjects renders it, and names the Secret its BMC credentials are
// in ("" for none). The username is in that Secret and the password is
// write-only: neither is read here.
func StackMachineFromLive(hw *unstructured.Unstructured) (StackMachine, string) {
	m := StackMachine{
		Name:    hw.GetName(),
		Role:    hw.GetLabels()[tinkerbellRoleLabel],
		Variant: hw.GetLabels()[tinkerbellVariantLabel],
		Arch:    hw.GetAnnotations()[hardwareArchAnnotation],
	}
	spec, _, _ := unstructured.NestedMap(hw.Object, "spec")
	m.MAC, _, _ = unstructured.NestedString(spec, "agent", "id")
	if devices, _ := spec["storageDevices"].([]any); len(devices) > 0 {
		if d, ok := devices[0].(map[string]any); ok {
			m.Disk, _ = d["name"].(string)
		}
	}
	if iface, ok, _ := unstructured.NestedMap(
		spec, "networkInterfaces", strings.ToLower(m.MAC),
	); ok {
		m.IP, _, _ = unstructured.NestedString(iface, "ipam", "ipv4", "address")
		m.IPXEBinary, _, _ = unstructured.NestedString(iface, "netboot", "ipxe", "binary")
	}
	bmc, ok, _ := unstructured.NestedMap(spec, "bmc")
	if !ok {
		return m, ""
	}
	b := &StackBMC{Protocol: BMCProtocolRedfish}
	b.Host, _ = bmc["host"].(string)
	b.InsecureTLS, _, _ = unstructured.NestedBool(bmc, "tls", "verificationDisabled")
	b.BootMode, _, _ = unstructured.NestedString(spec, "platform", "firmware")
	options, _, _ := unstructured.NestedMap(bmc, "providerOptions")
	// The configured port is the Redfish block's, which an Intel AMT machine
	// keeps beside its intelAMT one (hardwareBMC).
	b.Port = int64Of(nestedValue(options, "redfish", "port"))
	providers, _, _ := unstructured.NestedStringSlice(bmc, "providerSelection", "providers")
	if len(providers) > 0 && providers[0] == "IntelAMT" {
		b.Protocol = BMCProtocolIntelAMT
	}
	m.BMC = b
	secret, _, _ := unstructured.NestedString(bmc, "credentialsSecretRef", "name")
	return m, secret
}

// nestedValue is the value at path in m, nil when any step is missing.
func nestedValue(m map[string]any, path ...string) any {
	v, _, _ := unstructured.NestedFieldNoCopy(m, path...)
	return v
}

// int64Of reads an integer an object decoded from JSON carries: int64 from
// the API server, float64 from a generic decoder.
func int64Of(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	}
	return 0
}
