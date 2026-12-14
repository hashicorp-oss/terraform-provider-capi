// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func stackRenderCatalog(t *testing.T) *KindCatalog {
	t.Helper()
	return NewKindCatalog(loadTestCRDs(
		t,
		"core.yaml",
		"capt.yaml",
		"cacppt.yaml",
		"cabpt.yaml",
		"ipam-in-cluster.yaml",
	))
}

func renderStackCluster() StackCluster {
	return StackCluster{Name: "talos", Namespace: "tinkerbell", KubernetesVersion: "v1.37.0"}
}

func renderTalosStack() TinkerbellTalosStack {
	s := talosStack()
	s.Actions = TinkerbellActions{Repository: "ghcr.io/example/actions", Tag: "abc"}
	return s
}

func objectNamed(objs []unstructured.Unstructured, kind, name string) *unstructured.Unstructured {
	for i := range objs {
		if objs[i].GetKind() == kind && objs[i].GetName() == name {
			return &objs[i]
		}
	}
	return nil
}

func TestStackObjects_AddressRangeRendersAPool(t *testing.T) {
	in := StackInputs{
		Stack: renderTalosStack(),
		Range: &AddressRange{
			Start:   "10.1.40.21",
			End:     "10.1.40.60",
			Prefix:  24,
			Gateway: "10.1.40.1",
		},
	}
	objs, err := StackObjects(renderStackCluster(), in, stackRenderCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	pool := objectNamed(objs, "InClusterIPPool", "talos-nodes")
	if pool == nil {
		t.Fatalf("no InClusterIPPool talos-nodes in %d objects", len(objs))
	}
	if got := pool.GetAPIVersion(); got != "ipam.cluster.x-k8s.io/v1alpha2" {
		t.Errorf("pool apiVersion = %s, want the catalog's ipam.cluster.x-k8s.io/v1alpha2", got)
	}
	if pool.GetNamespace() != "tinkerbell" {
		t.Errorf("pool namespace = %q", pool.GetNamespace())
	}
	want := map[string]any{
		"addresses": []any{"10.1.40.21-10.1.40.60"},
		"prefix":    int64(24),
		"gateway":   "10.1.40.1",
	}
	if got := pool.Object["spec"]; !reflect.DeepEqual(got, want) {
		t.Errorf("pool spec = %#v, want %#v", got, want)
	}
	if objectNamed(objs, "Task", "talos-install") == nil {
		t.Error("the install Task is a stack object too")
	}

	// The machines draw from it: the stack names the pool.
	opts, err := StackGenerateOptions(renderStackCluster(), in, stackRenderCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	ref, _, _ := unstructured.NestedMap(opts.ControlPlane.TemplateSpec, "addressFromPool")
	wantRef := map[string]any{
		"apiGroup": "ipam.cluster.x-k8s.io",
		"kind":     "InClusterIPPool",
		"name":     "talos-nodes",
	}
	if !reflect.DeepEqual(ref, wantRef) {
		t.Errorf("addressFromPool = %v, want %v", ref, wantRef)
	}
	if got := opts.Variables["ipPool"]; got != "talos-nodes" {
		t.Errorf("ipPool variable = %v, want talos-nodes", got)
	}
}

func TestStackObjects_AddressPoolRendersNothing(t *testing.T) {
	in := StackInputs{Stack: renderTalosStack()}
	objs, err := StackObjects(renderStackCluster(), in, stackRenderCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range objs {
		if o.GetKind() != "Task" {
			t.Errorf("an existing pool renders nothing; got %s %s", o.GetKind(), o.GetName())
		}
	}
	if len(objs) != 1 {
		t.Errorf("objects = %d, want the install Task alone", len(objs))
	}
	opts, err := StackGenerateOptions(renderStackCluster(), in, stackRenderCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	ref, _, _ := unstructured.NestedString(
		opts.ControlPlane.TemplateSpec,
		"addressFromPool",
		"kind",
	)
	if ref != "IPPool" {
		t.Errorf("addressFromPool.kind = %q, want the configured pool's IPPool", ref)
	}
}

func TestStackObjects_CNIRendersAProxy(t *testing.T) {
	s := renderTalosStack()
	s.CNI = &CiliumCNI{Version: "1.18.0"}
	objs, err := StackObjects(renderStackCluster(), StackInputs{Stack: s}, stackRenderCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	if objectNamed(objs, "HelmChartProxy", "talos-cilium") == nil {
		t.Errorf("no HelmChartProxy talos-cilium in %v", objs)
	}
}

func TestStackGenerateOptions_OverridesMergeLast(t *testing.T) {
	plain, err := StackGenerateOptions(
		renderStackCluster(),
		StackInputs{Stack: renderTalosStack()},
		stackRenderCatalog(t),
	)
	if err != nil {
		t.Fatal(err)
	}
	in := StackInputs{
		Stack: renderTalosStack(),
		Overrides: StackOverrides{
			ControlPlaneTemplate: map[string]any{"spec": map[string]any{"template": map[string]any{
				"spec": map[string]any{
					"remediation": map[string]any{"maxRetry": int64(5)},
				},
			}}},
			MachineTemplate: map[string]any{"spec": map[string]any{"template": map[string]any{
				"spec": map[string]any{"bootOptions": map[string]any{"bootMode": "iso"}},
			}}},
		},
	}
	got, err := StackGenerateOptions(renderStackCluster(), in, stackRenderCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	wantSpec := BuildSpec(plain.ControlPlane.Spec, map[string]any{
		"remediation": map[string]any{"maxRetry": int64(5)},
	})
	if !reflect.DeepEqual(got.ControlPlane.Spec, wantSpec) {
		t.Errorf("control plane template spec = %v,\nwant only remediation.maxRetry changed: %v",
			got.ControlPlane.Spec, wantSpec)
	}
	if m, _, _ := unstructured.NestedString(
		got.ControlPlane.TemplateSpec,
		"bootOptions",
		"bootMode",
	); m != "iso" {
		t.Errorf("control plane machine template bootMode = %q, want iso", m)
	}
	placeholder := got.Class.Workers[PlaceholderWorkerClass]
	if m, _, _ := unstructured.NestedString(
		placeholder.MachineSpec,
		"bootOptions",
		"bootMode",
	); m != "iso" {
		t.Errorf("placeholder machine template bootMode = %q, want iso", m)
	}
	if !reflect.DeepEqual(got.Infrastructure, plain.Infrastructure) {
		t.Error("a control-plane override must leave the cluster template alone")
	}
}

func TestStackGenerateOptions_UnknownOverrideShapeFails(t *testing.T) {
	in := StackInputs{
		Stack: renderTalosStack(),
		Overrides: StackOverrides{
			ClusterTemplate: map[string]any{"metadata": map[string]any{}},
		},
	}
	if _, err := StackGenerateOptions(renderStackCluster(), in, stackRenderCatalog(t)); err == nil {
		t.Error("an override of anything but spec must fail")
	}
}

func TestStackGenerateOptions_AnnotatesTheNodeNetwork(t *testing.T) {
	seed := NetworkSeed{Prefix: 24, Gateway: "10.1.40.1", Nameservers: []string{"1.1.1.1"}}
	in := StackInputs{Stack: renderTalosStack(), NodeNetwork: &seed}
	opts, err := StackGenerateOptions(renderStackCluster(), in, stackRenderCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	out, err := NewManifestGenerator(staticKinds{stackRenderCatalog(t)}).
		Render(t.Context(), &Cluster{Name: "mgmt"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	objs, err := DecodeDocuments(out.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var cluster *unstructured.Unstructured
	for _, o := range objs {
		if o.GetKind() == "Cluster" {
			cluster = o
		}
	}
	if cluster == nil {
		t.Fatal("no Cluster rendered")
	}
	got, ok, err := NodeNetworkFromLive(cluster)
	if err != nil || !ok || !reflect.DeepEqual(got, seed) {
		t.Errorf("node network annotation = %+v, %v, %v; want %+v", got, ok, err, seed)
	}
}
