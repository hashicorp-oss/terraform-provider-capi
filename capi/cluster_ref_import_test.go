// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A selector names its cluster by the cluster-name label, alone or next to
// other labels; without one, the single cluster it matches is the cluster.
func TestImportedSelectorCluster(t *testing.T) {
	for name, c := range map[string]struct {
		selector map[string]string
		matching []string
		want     string
	}{
		"name label":            {map[string]string{clusterNameLabel: "prod"}, nil, "prod"},
		"name label and more":   {map[string]string{clusterNameLabel: "prod", "a": "b"}, nil, "prod"},
		"label wins over match": {map[string]string{clusterNameLabel: "prod"}, []string{"x"}, "prod"},
		"one match":             {map[string]string{"cni": "cilium"}, []string{"prod"}, "prod"},
		"several matches":       {map[string]string{"cni": "cilium"}, []string{"a", "b"}, ""},
		"no match":              {map[string]string{"cni": "cilium"}, nil, ""},
	} {
		if got := importedSelectorCluster(c.selector, c.matching); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// An imported object's cluster is read from the object: its label, a
// Cluster that owns it, an owner's label, or (a claimed Tinkerbell
// Hardware) the claiming machine's label. Nothing on the object names no
// cluster, whatever else is in the namespace.
func TestImportedObjectCluster(t *testing.T) {
	ctx := context.Background()
	hardwareGVK := gvkFor(capi.HardwareAPIVersion, capi.HardwareKind)
	machineGVK := gvkFor("infrastructure.cluster.x-k8s.io/v1beta1", "TinkerbellMachine")
	clusterGVK := gvkFor("cluster.x-k8s.io/v1beta2", "Cluster")
	client, _ := fakeObjectClient(t, hardwareGVK, machineGVK, clusterGVK)
	client = client.WithKindResolver(&countingResolver{
		catalog: capi.NewKindCatalog([]apiextv1.CustomResourceDefinition{
			testCRD(
				"clusters.cluster.x-k8s.io",
				"cluster.x-k8s.io",
				"Cluster",
				"clusters",
				"cluster-api",
				"v1beta2",
			),
			testCRD(
				"tinkerbellmachines.infrastructure.cluster.x-k8s.io",
				"infrastructure.cluster.x-k8s.io",
				"TinkerbellMachine",
				"tinkerbellmachines",
				"infrastructure-tinkerbell",
				"v1beta1",
			),
		}),
	})
	object := func(
		gvkAPIVersion, kind, name string,
		labels map[string]string,
		owners ...map[string]any,
	) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": gvkAPIVersion,
			"kind":       kind,
			"metadata":   map[string]any{"name": name, "namespace": "tinkerbell"},
		}}
		obj.SetLabels(labels)
		if len(owners) > 0 {
			refs := make([]any, 0, len(owners))
			for _, o := range owners {
				refs = append(refs, o)
			}
			obj.Object["metadata"].(map[string]any)["ownerReferences"] = refs //nolint:forcetypeassert // built above
		}
		return obj
	}
	// The only Cluster in the namespace, and a machine of it.
	for _, seed := range []*unstructured.Unstructured{
		object("cluster.x-k8s.io/v1beta2", "Cluster", "talos", nil),
		object(
			"infrastructure.cluster.x-k8s.io/v1beta1", "TinkerbellMachine", "talos-cp-1",
			map[string]string{clusterNameLabel: "talos"},
		),
	} {
		if _, err := client.Apply(ctx, seed, false); err != nil {
			t.Fatal(err)
		}
	}
	hardware := func(labels map[string]string, owners ...map[string]any) *unstructured.Unstructured {
		return object(capi.HardwareAPIVersion, capi.HardwareKind, "nuc", labels, owners...)
	}
	owner := func(apiVersion, kind, name string) map[string]any {
		return map[string]any{"apiVersion": apiVersion, "kind": kind, "name": name, "uid": "u"}
	}
	for name, c := range map[string]struct {
		obj  *unstructured.Unstructured
		want string
	}{
		"label": {hardware(map[string]string{clusterNameLabel: "edge"}), "edge"},
		"owned by a Cluster": {
			hardware(nil, owner("cluster.x-k8s.io/v1beta2", "Cluster", "talos")), "talos",
		},
		"owner's label": {
			hardware(nil, owner(
				"infrastructure.cluster.x-k8s.io/v1beta1", "TinkerbellMachine", "talos-cp-1",
			)),
			"talos",
		},
		"claimed hardware": {
			hardware(map[string]string{
				capi.HardwareOwnerNameLabel:      "talos-cp-1",
				capi.HardwareOwnerNamespaceLabel: "tinkerbell",
			}),
			"talos",
		},
		"claimed by a machine that is gone": {
			hardware(map[string]string{capi.HardwareOwnerNameLabel: "gone"}), "",
		},
		"nothing on the object": {hardware(nil), ""},
	} {
		if got := importedObjectCluster(ctx, client, c.obj); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
