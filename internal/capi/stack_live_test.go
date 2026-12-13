// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// liveTalosObject is the fixture object of kind and name.
func liveTalosObject(t *testing.T, kind, name string) *unstructured.Unstructured {
	t.Helper()
	for _, o := range liveTalosObjects(t) {
		if o.GetKind() == kind && o.GetName() == name {
			return o
		}
	}
	t.Fatalf("no %s %s in the talos fixture", kind, name)
	return nil
}

func TestStackFromLive_TalosFixture(t *testing.T) {
	cluster := liveTalosObject(t, "Cluster", "talos")
	class := liveTalosObject(t, "ClusterClass", "talos")
	cpMT := liveTalosObject(t, "TinkerbellMachineTemplate", "talos-control-plane-6ec32ec0")
	s, c, err := StackFromLive(cluster, class, cpMT, talosLiveCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	talos, ok := s.(TinkerbellTalosStack)
	if !ok {
		t.Fatalf("stack = %T, want TinkerbellTalosStack", s)
	}
	want := AddressPool{
		APIGroup: "unifi.ipam.cluster.x-k8s.io",
		Kind:     "IPPool",
		Name:     "talos-nodes",
	}
	if talos.Addresses != want {
		t.Errorf("Addresses = %+v, want %+v", talos.Addresses, want)
	}
	if talos.InstallTask != "talos-install" {
		t.Errorf("InstallTask = %q", talos.InstallTask)
	}
	if c.Name != "talos" || c.Namespace != "tinkerbell" || c.KubernetesVersion == "" {
		t.Errorf("cluster = %+v", c)
	}
	if len(c.Network.PodCIDRs) == 0 || len(c.Network.ServiceCIDRs) == 0 {
		t.Errorf("network = %+v", c.Network)
	}
}

func TestStackFromLive_UnknownInfrastructure(t *testing.T) {
	cluster := liveTalosObject(t, "Cluster", "talos")
	class := liveTalosObject(t, "ClusterClass", "talos").DeepCopy()
	if err := unstructured.SetNestedField(
		class.Object, "FooClusterTemplate", "spec", "infrastructure", "templateRef", "kind",
	); err != nil {
		t.Fatal(err)
	}
	cpMT := liveTalosObject(t, "TinkerbellMachineTemplate", "talos-control-plane-6ec32ec0")
	_, _, err := StackFromLive(cluster, class, cpMT, talosLiveCatalog(t))
	if err == nil || !strings.Contains(err.Error(), "FooClusterTemplate") {
		t.Errorf("err = %v, want one naming FooClusterTemplate", err)
	}
}

func TestStackFromLive_Docker(t *testing.T) {
	cluster := liveTalosObject(t, "Cluster", "talos")
	class := liveTalosObject(t, "ClusterClass", "talos").DeepCopy()
	if err := unstructured.SetNestedField(
		class.Object, "DockerClusterTemplate", "spec", "infrastructure", "templateRef", "kind",
	); err != nil {
		t.Fatal(err)
	}
	s, _, err := StackFromLive(cluster, class, nil, talosLiveCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(DockerKubeadmStack); !ok {
		t.Errorf("stack = %T, want DockerKubeadmStack", s)
	}
}

func TestNodeNetwork_RoundTrip(t *testing.T) {
	seed := NetworkSeed{
		Prefix:      24,
		Gateway:     "10.1.40.1",
		Nameservers: []string{"10.1.40.1"},
		Routes:      []Route{{Destination: "10.1.40.10/32", Gateway: "10.1.40.1"}},
	}
	value, err := NodeNetworkAnnotationValue(seed)
	if err != nil {
		t.Fatal(err)
	}
	cluster := &unstructured.Unstructured{Object: map[string]any{}}
	cluster.SetAnnotations(map[string]string{NodeNetworkAnnotation: value})
	got, ok, err := NodeNetworkFromLive(cluster)
	if err != nil || !ok || !reflect.DeepEqual(got, seed) {
		t.Errorf("NodeNetworkFromLive() = %+v, %v, %v; want %+v", got, ok, err, seed)
	}
	if _, ok, err := NodeNetworkFromLive(
		&unstructured.Unstructured{Object: map[string]any{}},
	); ok ||
		err != nil {
		t.Errorf("a cluster without the annotation: ok %v, err %v", ok, err)
	}
}
