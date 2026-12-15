// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// liveTalosClassOwned is the live talos ClusterClass with its worker class
// entries owned by the managers given, by class.
func liveTalosClassOwned(t *testing.T, owners map[string][]string) *unstructured.Unstructured {
	t.Helper()
	data, err := os.ReadFile("testdata/live/talos/class.yaml")
	if err != nil {
		t.Fatal(err)
	}
	objs, err := DecodeDocuments(data)
	if err != nil {
		t.Fatal(err)
	}
	var class *unstructured.Unstructured
	for _, o := range objs {
		if o.GetKind() == "ClusterClass" {
			class = o
		}
	}
	if class == nil {
		t.Fatal("no ClusterClass in the talos fixture")
	}
	byManager := map[string]map[string]any{}
	for cls, managers := range owners {
		key, _ := json.Marshal(map[string]string{"class": cls})
		for _, m := range managers {
			if byManager[m] == nil {
				byManager[m] = map[string]any{}
			}
			byManager[m]["k:"+string(key)] = map[string]any{".": map[string]any{}}
		}
	}
	var entries []metav1.ManagedFieldsEntry
	for _, m := range slices.Sorted(func(yield func(string) bool) {
		for m := range byManager {
			if !yield(m) {
				return
			}
		}
	}) {
		raw, _ := json.Marshal(map[string]any{"f:spec": map[string]any{
			"f:workers": map[string]any{"f:machineDeployments": byManager[m]},
		}})
		entries = append(entries, metav1.ManagedFieldsEntry{
			Manager:    m,
			Operation:  metav1.ManagedFieldsOperationApply,
			APIVersion: class.GetAPIVersion(),
			FieldsType: "FieldsV1",
			FieldsV1:   metav1.NewFieldsV1(string(raw)),
		})
	}
	class.SetManagedFields(entries)
	return class
}

func liveWorkerEntries(t *testing.T, class *unstructured.Unstructured) map[string]any {
	t.Helper()
	mds, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	out := map[string]any{}
	for _, md := range mds {
		m := md.(map[string]any)     //nolint:forcetypeassert
		out[m["class"].(string)] = m //nolint:forcetypeassert
	}
	return out
}

func TestKeptWorkerEntries_OwnedOnlyByTheCluster(t *testing.T) {
	live := liveTalosClassOwned(t, map[string][]string{
		"amd64":       {DefaultFieldManager},
		"amd64_amd":   {DefaultFieldManager, "terraform-provider-capi/node-pool/amd64-amd"},
		"amd64_intel": {"terraform-provider-capi/node-pool/amd64-intel"},
	})
	kept, err := KeptWorkerEntries(live)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || kept[0].(map[string]any)["class"] != "amd64" { //nolint:forcetypeassert
		t.Errorf("kept = %v, want amd64 alone", kept)
	}
}

// classManager runs an external create whose generator renders a
// ClusterClass talos with only the placeholder, against a management
// cluster holding live.
func classManager(t *testing.T, live *unstructured.Unstructured) (*Manager, *MockApplier) {
	t.Helper()
	client, _ := newFakeObjectClient(t, live)
	rendered := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"workers": map[string]any{"machineDeployments": []any{
			map[string]any{"class": PlaceholderWorkerClass},
		}}},
	}}
	rendered.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	rendered.SetKind("ClusterClass")
	rendered.SetName("talos")
	rendered.SetNamespace("tinkerbell")
	manifest, err := renderManifest([]unstructured.Unstructured{*rendered})
	if err != nil {
		t.Fatal(err)
	}
	applier := &MockApplier{}
	mgr := NewManager(
		WithApplier(applier),
		WithWaiter(&MockWaiter{}),
		WithInstaller(&MockInstaller{}),
		WithManifestGenerator(&MockManifestGenerator{
			GenerateFunc: func(context.Context, *Cluster, GenerateOptions) ([]byte, error) {
				return manifest, nil
			},
		}),
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
	return mgr, applier
}

// appliedWorkers are the worker class entries of the ClusterClass the
// manager applied, by class.
func appliedWorkers(t *testing.T, applier *MockApplier) map[string]any {
	t.Helper()
	for _, c := range applier.ApplyCalls {
		objs, err := DecodeDocuments(c.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range objs {
			if o.GetKind() == "ClusterClass" {
				return liveWorkerEntries(t, o)
			}
		}
	}
	t.Fatal("no ClusterClass applied")
	return nil
}

func createOnTalos(t *testing.T, mgr *Manager) {
	t.Helper()
	if _, err := mgr.CreateCluster(context.Background(), CreateClusterOptions{
		Name:                 "talos",
		Namespace:            "tinkerbell",
		ManagementKubeconfig: "/tmp/mgmt",
		SkipInit:             true,
		Providers:            tinkerbellProviders(),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClusterApply_KeepsUnclaimedWorkerEntries(t *testing.T) {
	live := liveTalosClassOwned(t, map[string][]string{
		"amd64":       {DefaultFieldManager},
		"amd64_amd":   {DefaultFieldManager},
		"amd64_intel": {DefaultFieldManager},
	})
	want := liveWorkerEntries(t, live)
	mgr, applier := classManager(t, live)
	createOnTalos(t, mgr)
	got := appliedWorkers(t, applier)
	if _, ok := got[PlaceholderWorkerClass]; ok || len(got) != 3 {
		t.Errorf("applied classes = %v, want the three live ones and no placeholder",
			slices.Sorted(func(yield func(string) bool) {
				for k := range got {
					if !yield(k) {
						return
					}
				}
			}))
	}
	for class, entry := range want {
		if !reflect.DeepEqual(got[class], entry) {
			t.Errorf("worker class %s applied as\n%v\nwant the live entry verbatim\n%v",
				class, got[class], entry)
		}
	}
}

func TestClusterApply_LeavesPoolEntriesToPools(t *testing.T) {
	live := liveTalosClassOwned(t, map[string][]string{
		"amd64":       {DefaultFieldManager, "terraform-provider-capi/node-pool/amd64"},
		"amd64_amd":   {DefaultFieldManager},
		"amd64_intel": {DefaultFieldManager},
	})
	mgr, applier := classManager(t, live)
	createOnTalos(t, mgr)
	got := appliedWorkers(t, applier)
	if _, ok := got["amd64"]; ok {
		t.Error("a pool's entry is the pool's to apply, not the cluster's")
	}
	if _, ok := got["amd64_amd"]; !ok {
		t.Error("an unclaimed entry is kept")
	}
}

// The first update after an import renders the cluster as CreateCluster
// does: the live class's unclaimed worker classes stay, so neither the
// adoption check nor the re-apply drops them.
func TestRenderCluster_KeepsUnclaimedWorkerEntries(t *testing.T) {
	live := liveTalosClassOwned(t, map[string][]string{
		"amd64":       {DefaultFieldManager},
		"amd64_amd":   {DefaultFieldManager},
		"amd64_intel": {DefaultFieldManager, "terraform-provider-capi/node-pool/amd64-intel"},
	})
	mgr, _ := classManager(t, live)
	objs, err := mgr.RenderCluster(context.Background(), CreateClusterOptions{
		Name:                 "talos",
		Namespace:            "tinkerbell",
		ManagementKubeconfig: "/tmp/mgmt",
		Providers:            tinkerbellProviders(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	for _, o := range objs {
		if o.GetKind() == "ClusterClass" {
			got = liveWorkerEntries(t, o)
		}
	}
	for _, class := range []string{"amd64", "amd64_amd"} {
		if _, ok := got[class]; !ok {
			t.Errorf("rendered class has no worker class %s", class)
		}
	}
	if _, ok := got["amd64_intel"]; ok {
		t.Error("the rendered class carries a pool's worker class")
	}
	if _, ok := got[PlaceholderWorkerClass]; ok {
		t.Error("the rendered class carries the placeholder beside the live worker classes")
	}
}

// placeholderManager is classManager with a generator that renders the
// placeholder's entry and its two templates, recorded under their roles.
func placeholderManager(t *testing.T, live *unstructured.Unstructured) (*Manager, *MockApplier) {
	t.Helper()
	var objs []runtime.Object
	if live != nil {
		objs = append(objs, live)
	}
	client, _ := newFakeObjectClient(t, objs...)
	entry := map[string]any{
		"class": PlaceholderWorkerClass,
		"infrastructure": map[string]any{"templateRef": map[string]any{
			"apiVersion": "infrastructure.cluster.x-k8s.io/v1beta1",
			"kind":       "TinkerbellMachineTemplate",
			"name":       "talos-capi-placeholder-aaaa",
		}},
		"bootstrap": map[string]any{"templateRef": map[string]any{
			"apiVersion": "bootstrap.cluster.x-k8s.io/v1alpha3",
			"kind":       "TalosConfigTemplate",
			"name":       "talos-capi-placeholder-bbbb",
		}},
	}
	class := unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"workers": map[string]any{"machineDeployments": []any{entry}}},
	}}
	class.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	class.SetKind("ClusterClass")
	class.SetName("talos")
	class.SetNamespace("tinkerbell")
	rendered := []unstructured.Unstructured{class}
	for _, ref := range ClassEntryTemplateRefs(&class, PlaceholderWorkerClass) {
		tmpl := unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
		tmpl.SetAPIVersion(ref["apiVersion"].(string)) //nolint:forcetypeassert
		tmpl.SetKind(ref["kind"].(string))             //nolint:forcetypeassert
		tmpl.SetName(ref["name"].(string))             //nolint:forcetypeassert
		tmpl.SetNamespace("tinkerbell")
		rendered = append(rendered, tmpl)
	}
	manifest, err := renderManifest(rendered)
	if err != nil {
		t.Fatal(err)
	}
	applier := &MockApplier{}
	mgr := NewManager(
		WithApplier(applier),
		WithWaiter(&MockWaiter{}),
		WithInstaller(&MockInstaller{}),
		WithManifestGenerator(&MockManifestGenerator{
			GenerateFunc: func(context.Context, *Cluster, GenerateOptions) ([]byte, error) {
				return manifest, nil
			},
			Templates: map[string]RecordedTemplate{
				RoleWorkerMachine(PlaceholderWorkerClass): {
					Kind: "TinkerbellMachineTemplate", Name: "talos-capi-placeholder-aaaa",
				},
				RoleWorkerBootstrap(PlaceholderWorkerClass): {
					Kind: "TalosConfigTemplate", Name: "talos-capi-placeholder-bbbb",
				},
			},
		}),
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
	return mgr, applier
}

// appliedNames are the kind/name of every object the manager applied.
func appliedNames(t *testing.T, applier *MockApplier) []string {
	t.Helper()
	var out []string
	for _, c := range applier.ApplyCalls {
		objs, err := DecodeDocuments(c.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range objs {
			out = append(out, o.GetKind()+"/"+o.GetName())
		}
	}
	return out
}

func createWithResult(t *testing.T, mgr *Manager) *ClusterResult {
	t.Helper()
	res, err := mgr.CreateCluster(context.Background(), CreateClusterOptions{
		Name:                 "talos",
		Namespace:            "tinkerbell",
		ManagementKubeconfig: "/tmp/mgmt",
		SkipInit:             true,
		Providers:            tinkerbellProviders(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// A class with worker classes of its own (the live talos class, or pools'
// classes) needs no placeholder: the placeholder's entry, its templates and
// their recorded roles all go, so an earlier revision's are retired.
func TestClusterApply_NoPlaceholderBesideOtherWorkerClasses(t *testing.T) {
	live := liveTalosClassOwned(t, map[string][]string{
		"amd64":       {"terraform-provider-capi/node-pool/amd64"},
		"amd64_amd":   {"terraform-provider-capi/node-pool/amd64-amd"},
		"amd64_intel": {"terraform-provider-capi/node-pool/amd64-intel"},
	})
	mgr, applier := placeholderManager(t, live)
	res := createWithResult(t, mgr)
	if _, ok := appliedWorkers(t, applier)[PlaceholderWorkerClass]; ok {
		t.Error("the placeholder was applied beside the pools' worker classes")
	}
	for _, name := range appliedNames(t, applier) {
		if strings.Contains(name, PlaceholderWorkerClass) {
			t.Errorf("applied the placeholder's template %s", name)
		}
	}
	for role := range res.Templates {
		if strings.Contains(role, PlaceholderWorkerClass) {
			t.Errorf("recorded the placeholder's template role %s", role)
		}
	}
}

// Without another worker class the placeholder stays, templates and all:
// the ClusterClass webhook refuses a "*" worker selector that matches no
// worker class.
func TestClusterApply_PlaceholderWhileNoOtherWorkerClass(t *testing.T) {
	onlyPlaceholder := liveTalosClassOwned(t, nil)
	if err := unstructured.SetNestedSlice(onlyPlaceholder.Object, []any{
		map[string]any{"class": PlaceholderWorkerClass},
	}, "spec", "workers", "machineDeployments"); err != nil {
		t.Fatal(err)
	}
	for name, live := range map[string]*unstructured.Unstructured{
		"no live class":             nil,
		"only the placeholder live": onlyPlaceholder,
	} {
		t.Run(name, func(t *testing.T) {
			mgr, applier := placeholderManager(t, live)
			res := createWithResult(t, mgr)
			if _, ok := appliedWorkers(t, applier)[PlaceholderWorkerClass]; !ok {
				t.Error("the placeholder was not applied")
			}
			names := appliedNames(t, applier)
			for _, want := range []string{
				"TinkerbellMachineTemplate/talos-capi-placeholder-aaaa",
				"TalosConfigTemplate/talos-capi-placeholder-bbbb",
			} {
				if !slices.Contains(names, want) {
					t.Errorf("did not apply %s; applied %v", want, names)
				}
			}
			if _, ok := res.Templates[RoleWorkerMachine(PlaceholderWorkerClass)]; !ok {
				t.Error("the placeholder's machine template is not recorded")
			}
		})
	}
}
