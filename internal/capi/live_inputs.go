// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// LiveInputs are the inputs of a Cluster a refresh can read without the
// ClusterClass and its templates: what the Cluster object and, in direct
// mode, its control-plane object carry. capi_cluster's Read compares them
// with the configured ones so an out-of-band edit plans the revert instead
// of being re-applied silently by the next unrelated update.
type LiveInputs struct {
	// Topology reports a Cluster with spec.topology (class mode).
	Topology bool
	// KubernetesVersion is spec.topology.version, else the control plane's
	// spec.version; empty when neither is set.
	KubernetesVersion string
	// ControlPlaneReplicas is spec.topology.controlPlane.replicas, else the
	// control plane's spec.replicas; nil when unset.
	ControlPlaneReplicas *int64
	// Network is spec.clusterNetwork and spec.controlPlaneEndpoint.
	Network NetworkConfig
	// Variables are spec.topology.variables by name (class mode).
	Variables map[string]any
}

// ReadLiveInputs reads the inputs of a Cluster already read. In direct mode
// the control-plane object is read by its controlPlaneRef; a missing or
// unresolvable one leaves the version and replicas unset rather than
// failing the refresh.
func ReadLiveInputs(
	ctx context.Context,
	client *ObjectClient,
	cluster *unstructured.Unstructured,
) (*LiveInputs, error) {
	obj := cluster.Object
	in := &LiveInputs{Network: readNetwork(obj)}
	if topology, ok, _ := unstructured.NestedMap(obj, "spec", "topology"); ok {
		in.Topology = true
		in.KubernetesVersion, _, _ = unstructured.NestedString(topology, "version")
		if r, ok, _ := unstructured.NestedInt64(topology, "controlPlane", "replicas"); ok {
			in.ControlPlaneReplicas = &r
		}
		in.Variables = topologyVariables(topology)
		return in, nil
	}
	ref := readRef(obj, "spec", "controlPlaneRef")
	if ref == nil {
		return in, nil
	}
	cp, err := client.GetByGroupKind(ctx, ref.GroupKind, cluster.GetNamespace(), ref.Name)
	if err != nil {
		return nil, fmt.Errorf("reading control plane %s: %w", ref, err)
	}
	in.KubernetesVersion, _, _ = unstructured.NestedString(cp.Object, "spec", "version")
	if r, ok, _ := unstructured.NestedInt64(cp.Object, "spec", "replicas"); ok {
		in.ControlPlaneReplicas = &r
	}
	return in, nil
}

// topologyVariables maps spec.topology.variables ([{name, value}]) by name.
func topologyVariables(topology map[string]any) map[string]any {
	raw, ok, _ := unstructured.NestedSlice(topology, "variables")
	if !ok {
		return nil
	}
	out := make(map[string]any, len(raw))
	for _, v := range raw {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		name, _, _ := unstructured.NestedString(m, "name")
		if name == "" {
			continue
		}
		out[name] = m["value"]
	}
	return out
}
