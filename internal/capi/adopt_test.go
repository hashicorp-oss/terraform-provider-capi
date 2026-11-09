// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func adoptCatalog(t *testing.T) *KindCatalog {
	t.Helper()
	return NewKindCatalog(
		loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "docker-kubeadm.yaml"),
	)
}

// render runs the real generator for a docker/kubeadm or topology cluster.
func render(t *testing.T, opts GenerateOptions) []*unstructured.Unstructured {
	t.Helper()
	gen := NewManifestGenerator(staticKindResolver{adoptCatalog(t)})
	raw, err := gen.Generate(context.Background(), &Cluster{Name: "mgmt"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	objs, err := DecodeDocuments(raw)
	if err != nil {
		t.Fatal(err)
	}
	return objs
}

func runtimeObjects(objs []*unstructured.Unstructured) []runtime.Object {
	out := make([]runtime.Object, 0, len(objs))
	for _, o := range objs {
		out = append(out, o.DeepCopy())
	}
	return out
}

func directOptions(spec map[string]any, template *TemplateRef) GenerateOptions {
	replicas := int64(3)
	return GenerateOptions{
		ClusterName:       "dev",
		Namespace:         "capi",
		KubernetesVersion: "v1.31.0",
		Network: NetworkConfig{
			ControlPlaneEndpoint: &APIEndpoint{Host: "10.0.0.10", Port: 6443},
			PodCIDRs:             []string{"10.42.0.0/16"},
			ServiceCIDRs:         []string{"10.43.0.0/16"},
		},
		Infrastructure: InfrastructureSpec{Provider: "docker"},
		ControlPlane: ControlPlaneSpec{
			Provider:     "kubeadm",
			Replicas:     &replicas,
			Template:     template,
			TemplateSpec: spec,
		},
	}
}

func TestKindCatalog_ProviderOf(t *testing.T) {
	c := adoptCatalog(t)
	for gk, want := range map[schema.GroupKind]ProviderKey{
		{Group: "cluster.x-k8s.io", Kind: "Cluster"}:                          {Type: ProviderTypeCore, Name: "cluster-api"},
		{Group: "infrastructure.cluster.x-k8s.io", Kind: "TinkerbellCluster"}: {Type: ProviderTypeInfrastructure, Name: "tinkerbell"},
		{Group: "controlplane.cluster.x-k8s.io", Kind: "TalosControlPlane"}:   {Type: ProviderTypeControlPlane, Name: "talos"},
		{Group: "controlplane.cluster.x-k8s.io", Kind: "KubeadmControlPlane"}: {Type: ProviderTypeControlPlane, Name: "kubeadm"},
	} {
		key, gvk, err := c.ProviderOf(gk)
		if err != nil || key != want || gvk.GroupKind() != gk || gvk.Version == "" {
			t.Errorf("ProviderOf(%s) = %v, %v, %v; want %v", gk, key, gvk, err, want)
		}
	}
	if _, _, err := c.ProviderOf(
		schema.GroupKind{Group: "example.com", Kind: "Widget"},
	); !errors.Is(
		err,
		ErrKindNotFound,
	) {
		t.Errorf("unknown kind: err = %v, want ErrKindNotFound", err)
	}
}

// A direct cluster whose control-plane template the generator named itself
// reads back as machine_spec, and everything else as configured.
func TestReadLiveCluster_DirectOwnTemplate(t *testing.T) {
	spec := map[string]any{
		"customImage": "kindest/node:v1.31.0",
		"extraMounts": []any{map[string]any{"containerPath": "/x"}},
	}
	objs := render(t, directOptions(spec, nil))
	client, _ := newFakeObjectClient(t, runtimeObjects(objs)...)

	live, err := readLiveCluster(context.Background(), client, adoptCatalog(t), "capi", "dev")
	if err != nil {
		t.Fatal(err)
	}
	in, err := live.Inputs()
	if err != nil {
		t.Fatal(err)
	}
	if in.Infrastructure != "docker" || in.ControlPlane != "kubeadm" ||
		in.KubernetesVersion != "v1.31.0" {
		t.Errorf("inputs = %+v", in)
	}
	if in.ControlPlaneReplicas == nil || *in.ControlPlaneReplicas != 3 {
		t.Errorf("replicas = %v, want 3", in.ControlPlaneReplicas)
	}
	if in.Template != nil || !reflect.DeepEqual(in.MachineSpec, spec) {
		t.Errorf(
			"template = %+v, machine spec = %#v; want the spec back",
			in.Template,
			in.MachineSpec,
		)
	}
	want := NetworkConfig{
		ControlPlaneEndpoint: &APIEndpoint{Host: "10.0.0.10", Port: 6443},
		PodCIDRs:             []string{"10.42.0.0/16"},
		ServiceCIDRs:         []string{"10.43.0.0/16"},
	}
	if !reflect.DeepEqual(in.Network, want) {
		t.Errorf("network = %+v, want %+v", in.Network, want)
	}
	if in.Class != nil {
		t.Errorf("class = %+v, want none", in.Class)
	}
	if err := CheckAdoption(objs, live); err != nil {
		t.Errorf("CheckAdoption of the same rendering: %v", err)
	}
}

// A control-plane template not named by the generator is a reference, with
// the version the catalog resolves for its kind.
func TestReadLiveCluster_DirectForeignTemplate(t *testing.T) {
	ref := &TemplateRef{
		APIVersion: "infrastructure.cluster.x-k8s.io/v1beta2",
		Kind:       "DockerMachineTemplate",
		Name:       "dev-cp",
	}
	objs := render(t, directOptions(nil, ref))
	tmpl := &unstructured.Unstructured{
		Object: map[string]any{
			"spec": map[string]any{"template": map[string]any{"spec": map[string]any{}}},
		},
	}
	tmpl.SetAPIVersion(ref.APIVersion)
	tmpl.SetKind(ref.Kind)
	tmpl.SetNamespace("capi")
	tmpl.SetName("dev-cp")
	client, _ := newFakeObjectClient(t, append(runtimeObjects(objs), tmpl)...)

	live, err := readLiveCluster(context.Background(), client, adoptCatalog(t), "capi", "dev")
	if err != nil {
		t.Fatal(err)
	}
	in, err := live.Inputs()
	if err != nil {
		t.Fatal(err)
	}
	wantRef := &TypedRef{
		GVK:  schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind),
		Name: "dev-cp",
	}
	if in.MachineSpec != nil || !reflect.DeepEqual(in.Template, wantRef) {
		t.Errorf(
			"template = %+v, machine spec = %#v; want ref %+v",
			in.Template,
			in.MachineSpec,
			wantRef,
		)
	}
}

// The first update after an import refuses to re-point the Cluster, and
// names each difference.
func TestCheckAdoption_Mismatches(t *testing.T) {
	ref := &TemplateRef{
		APIVersion: "infrastructure.cluster.x-k8s.io/v1beta2",
		Kind:       "DockerMachineTemplate",
		Name:       "dev-cp",
	}
	live := &LiveCluster{}
	for _, o := range render(t, directOptions(nil, ref)) {
		switch o.GetKind() {
		case "Cluster":
			live.Cluster = o
		case "KubeadmControlPlane":
			live.ControlPlane = o
		}
	}
	// Built by other tooling: the control plane is "dev-kcp" on "dev-cp-v2".
	_ = unstructured.SetNestedField(
		live.Cluster.Object,
		"dev-kcp",
		"spec",
		"controlPlaneRef",
		"name",
	)
	_ = unstructured.SetNestedField(live.ControlPlane.Object, "dev-cp-v2",
		"spec", "machineTemplate", "spec", "infrastructureRef", "name")

	err := CheckAdoption(render(t, directOptions(nil, ref)), live)
	if err == nil {
		t.Fatal("CheckAdoption accepted a Cluster with another control plane")
	}
	for _, want := range []string{"spec.controlPlaneRef", "dev-control-plane", "dev-kcp", "machine template", "dev-cp-v2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "infrastructureRef") {
		t.Errorf("error %q reports the matching infrastructureRef", err)
	}

	// The configuration sets class; the live Cluster is direct.
	topology := render(t, GenerateOptions{
		ClusterName: "dev", Namespace: "capi", KubernetesVersion: "v1.31.0",
		ClassRef: &ClassRef{Name: "main"},
	})
	if err := CheckAdoption(
		topology,
		live,
	); err == nil ||
		!strings.Contains(err.Error(), "no topology") {
		t.Errorf("mode mismatch: err = %v", err)
	}
}

// A topology cluster reads back its class with the effective namespace,
// version, replicas and network; the v1beta1 shape (class, classNamespace)
// reads the same way.
func TestLiveCluster_TopologyInputs(t *testing.T) {
	replicas := int64(3)
	objs := render(t, GenerateOptions{
		ClusterName: "talos", Namespace: "tinkerbell", KubernetesVersion: "v1.37.0",
		ClassRef:     &ClassRef{Name: "talos", Namespace: "tinkerbell"},
		ControlPlane: ControlPlaneSpec{Replicas: &replicas},
		Network: NetworkConfig{
			ControlPlaneEndpoint: &APIEndpoint{Host: "10.1.40.100", Port: 6443},
			PodCIDRs:             []string{"10.42.0.0/16"},
			ServiceCIDRs:         []string{"10.43.0.0/16"},
		},
	})
	client, _ := newFakeObjectClient(t, runtimeObjects(objs)...)
	// A class that cannot be read fails the read: import needs it.
	if _, err := readLiveCluster(
		context.Background(),
		client,
		adoptCatalog(t),
		"tinkerbell",
		"talos",
	); err == nil || !strings.Contains(err.Error(), "ClusterClass tinkerbell/talos") {
		t.Fatalf("err = %v, want the missing ClusterClass", err)
	}
	var cluster *unstructured.Unstructured
	for _, o := range objs {
		if o.GetKind() == "Cluster" {
			cluster = o
		}
	}
	live := &LiveCluster{Cluster: cluster, catalog: adoptCatalog(t)}
	in, err := live.Inputs()
	if err != nil {
		t.Fatal(err)
	}
	if in.Class == nil || *in.Class != (ClassRef{Name: "talos", Namespace: "tinkerbell"}) {
		t.Errorf("class = %+v", in.Class)
	}
	if in.KubernetesVersion != "v1.37.0" || in.ControlPlaneReplicas == nil ||
		*in.ControlPlaneReplicas != 3 {
		t.Errorf("inputs = %+v", in)
	}
	if in.Infrastructure != "" || in.ControlPlane != "" || in.MachineSpec != nil ||
		in.Template != nil {
		t.Errorf("direct-mode inputs set on a topology cluster: %+v", in)
	}
	if err := CheckAdoption(objs, live); err != nil {
		t.Errorf("CheckAdoption of the same rendering: %v", err)
	}

	other := render(t, GenerateOptions{
		ClusterName: "talos", Namespace: "tinkerbell", KubernetesVersion: "v1.37.0",
		ClassRef: &ClassRef{Name: "talos-v2"},
	})
	if err := CheckAdoption(
		other,
		live,
	); err == nil ||
		!strings.Contains(err.Error(), "tinkerbell/talos-v2") {
		t.Errorf("class mismatch: err = %v", err)
	}

	legacy := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"topology": map[string]any{
			"class": "shared", "classNamespace": "classes", "version": "v1.30.0",
		}},
	}}
	legacy.SetNamespace("tinkerbell")
	in, err = (&LiveCluster{Cluster: legacy}).Inputs()
	if err != nil {
		t.Fatal(err)
	}
	if *in.Class != (ClassRef{Name: "shared", Namespace: "classes"}) ||
		in.ControlPlaneReplicas != nil {
		t.Errorf("legacy inputs = %+v", in)
	}
}

func TestReadLiveCluster_NotFound(t *testing.T) {
	client, _ := newFakeObjectClient(t)
	_, err := readLiveCluster(context.Background(), client, adoptCatalog(t), "capi", "gone")
	if !errors.Is(err, ErrClusterNotFound) {
		t.Errorf("err = %v, want ErrClusterNotFound", err)
	}
}
