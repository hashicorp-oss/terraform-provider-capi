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
