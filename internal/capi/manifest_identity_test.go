// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

func configMap(namespace, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("v1")
	u.SetKind("ConfigMap")
	u.SetNamespace(namespace)
	u.SetName(name)
	return u
}

func configMapDoc(namespace, name string) []byte {
	if namespace == "" {
		return []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: " + name + "\n")
	}
	return []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: " + name +
		"\n  namespace: " + namespace + "\n")
}

// deletedNames lists the namespace/name of every delete the fake client saw.
func deletedNames(actions []k8stesting.Action) []string {
	var out []string
	for _, a := range actions {
		if d, ok := a.(k8stesting.DeleteAction); ok {
			out = append(out, d.GetNamespace()+"/"+d.GetName())
		}
	}
	return out
}

func TestManifestIdentities_MultiDoc(t *testing.T) {
	doc := []byte("# a comment-only document\n---\n" +
		"apiVersion: tinkerbell.org/v1alpha1\nkind: Hardware\nmetadata: {name: nuc, namespace: tinkerbell}\n" +
		"---\n---\n" +
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: c}\n")
	ids, err := ManifestIdentities([][]byte{doc})
	if err != nil {
		t.Fatal(err)
	}
	want := []ObjectIdentity{
		{
			APIVersion: "tinkerbell.org/v1alpha1",
			Kind:       "Hardware",
			Namespace:  "tinkerbell",
			Name:       "nuc",
		},
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "", Name: "c"},
	}
	if len(ids) != len(want) || ids[0] != want[0] || ids[1] != want[1] {
		t.Errorf("identities = %+v, want %+v", ids, want)
	}
}

// Review Focus 4: a namespaced object written without a namespace lives in
// "default"; naming that namespace later is not a removal.
func TestManifestIdentities_DefaultNamespace(t *testing.T) {
	client, fake := newFakeObjectClient(t,
		runtime.Object(configMap("default", "a")),
		runtime.Object(configMap("other", "b")),
	)
	mgr := NewManager(
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
	err := mgr.pruneManagementObjects(
		context.Background(),
		&Cluster{Name: "mgmt"},
		[][]byte{configMapDoc("", "a"), configMapDoc("other", "b")},
		[][]byte{configMapDoc("default", "a")},
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := deletedNames(fake.Actions()); len(got) != 1 || got[0] != "other/b" {
		t.Errorf("deleted = %v, want only other/b", got)
	}
}

func TestManager_PrunesRemovedManifests(t *testing.T) {
	client, fake := newFakeObjectClient(t,
		runtime.Object(configMap("capi", "p1")),
		runtime.Object(configMap("capi", "p2")),
	)
	mgr := NewManager(
		WithApplier(&MockApplier{}),
		WithWaiter(&MockWaiter{}),
		WithInstaller(&MockInstaller{}),
		WithManifestGenerator(&MockManifestGenerator{}),
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
	opts := CreateClusterOptions{
		Name:                 "test",
		Namespace:            "capi",
		ManagementKubeconfig: "/tmp/mgmt",
		SkipInit:             true,
		Infrastructure:       InfrastructureSpec{Provider: "docker"},
		ControlPlane:         ControlPlaneSpec{Provider: "kubeadm"},
		Providers:            dockerProviders(),
		ManagementManifests:  [][]byte{configMapDoc("capi", "p1")},
	}
	if _, err := mgr.CreateCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if got := deletedNames(fake.Actions()); len(got) != 0 {
		t.Errorf("a create prunes nothing: %v", got)
	}

	opts.PreviousManagementManifests = [][]byte{
		configMapDoc("capi", "p1"),
		configMapDoc("capi", "p2"),
	}
	if _, err := mgr.CreateCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if got := deletedNames(fake.Actions()); len(got) != 1 || got[0] != "capi/p2" {
		t.Errorf("deleted = %v, want capi/p2", got)
	}
}

// After the pivot the bootstrap machine is an ordinary inventory member on
// the cluster; an update must not prune its Hardware.
func TestManager_PruneKeepsBootstrapMachineAfterPivot(t *testing.T) {
	client, fake := newFakeObjectClient(t)
	mgr := NewManager(
		WithApplier(&MockApplier{}),
		WithWaiter(&MockWaiter{}),
		WithInstaller(&MockInstaller{}),
		WithManifestGenerator(&MockManifestGenerator{}),
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
	opts := pivotOptions()
	opts.ManagementKubeconfig = "/tmp/self" // the cluster itself, after the pivot
	opts.SelfManaged = false
	opts.SkipInit = true
	opts.Checkpoint = nil
	opts.ManagementManifests = nil
	previous, err := inventoryManifest(opts, opts.Namespace, true)
	if err != nil || previous == nil {
		t.Fatalf("inventory: %v", err)
	}
	opts.PreviousManagementManifests = [][]byte{previous}
	if _, err := mgr.CreateCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	for _, d := range deletedNames(fake.Actions()) {
		t.Errorf("deleted %s: the inventory did not change", d)
	}
}

func TestManager_DeleteExternalDeletesManifests(t *testing.T) {
	client, fake := newFakeObjectClient(t,
		runtime.Object(configMap("capi", "first")),
		runtime.Object(configMap("capi", "second")),
	)
	mgr := NewManager(
		WithApplier(&MockApplier{}),
		WithWaiter(&MockWaiter{}),
		WithInstaller(&MockInstaller{}),
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
	err := mgr.DeleteCluster(context.Background(), DeleteClusterOptions{
		Name:                 "test",
		Namespace:            "capi",
		ManagementKubeconfig: "/tmp/mgmt",
		ManagementManifests: [][]byte{
			configMapDoc("capi", "first"),
			configMapDoc("capi", "second"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := deletedNames(fake.Actions())
	if len(got) != 2 || got[0] != "capi/second" || got[1] != "capi/first" {
		t.Errorf("deleted = %v, want second then first", got)
	}
}

var _ = schema.GroupVersionKind{}

// Review #3: Hardware a machine has claimed is not pruned (capi_hardware
// refuses the same), and pruning waits for the new cluster objects.
func TestManager_PruneSkipsClaimedHardware(t *testing.T) {
	claimed := &unstructured.Unstructured{}
	claimed.SetAPIVersion("tinkerbell.org/v1alpha1")
	claimed.SetKind("Hardware")
	claimed.SetNamespace("capi")
	claimed.SetName("nuc")
	claimed.SetLabels(map[string]string{"v1alpha1.tinkerbell.org/ownerName": "talos-cp-abcde"})
	client, fake := newFakeObjectClient(
		t,
		runtime.Object(claimed),
		runtime.Object(configMap("capi", "gone")),
	)
	mgr := NewManager(
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
	hw := []byte(
		"apiVersion: tinkerbell.org/v1alpha1\nkind: Hardware\nmetadata: {name: nuc, namespace: capi}\n",
	)
	err := mgr.pruneManagementObjects(
		context.Background(),
		&Cluster{Name: "mgmt"},
		[][]byte{hw, configMapDoc("capi", "gone")},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := deletedNames(fake.Actions()); len(got) != 1 || got[0] != "capi/gone" {
		t.Errorf("deleted = %v, want only capi/gone (nuc is claimed)", got)
	}
}
