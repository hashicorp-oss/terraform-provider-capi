// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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
	if _, ok := got[PlaceholderWorkerClass]; !ok || len(got) != 4 {
		t.Errorf("applied classes = %v, want the placeholder and the three live ones",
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
	for _, class := range []string{PlaceholderWorkerClass, "amd64", "amd64_amd"} {
		if _, ok := got[class]; !ok {
			t.Errorf("rendered class has no worker class %s", class)
		}
	}
	if _, ok := got["amd64_intel"]; ok {
		t.Error("the rendered class carries a pool's worker class")
	}
}
