// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"reflect"
	"testing"

	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/structured-merge-diff/v6/fieldpath"
)

var gvkTestClusterClass = schema.GroupVersionKind{
	Group:   "cluster.x-k8s.io",
	Version: "v1beta2",
	Kind:    "ClusterClass",
}

const (
	amd64Entry = `"k:{\"class\":\"amd64\"}":{".":{},"f:class":{},"f:infrastructure":{"f:templateRef":{}}}`
	clusterOwn = `{"f:spec":{"f:variables":{},"f:workers":{"f:machineDeployments":{` +
		amd64Entry + `,"k:{\"class\":\"capi-placeholder\"}":{".":{},"f:class":{}}}}}}`
	clusterRest = `{"f:spec":{"f:variables":{},"f:workers":{"f:machineDeployments":{` +
		`"k:{\"class\":\"capi-placeholder\"}":{".":{},"f:class":{}}}}}}`
	poolOwn = `{"f:spec":{"f:workers":{"f:machineDeployments":{` + amd64Entry + `}}}}`
)

func classEntryPath() fieldpath.Path {
	return fieldpath.MakePathOrDie(
		"spec", "workers", "machineDeployments", fieldpath.KeyByFields("class", "amd64"),
	)
}

func sharedClass(t *testing.T, entries ...meta_v1.ManagedFieldsEntry) *unstructured.Unstructured {
	t.Helper()
	obj := testObject(gvkTestClusterClass, "talos", map[string]any{
		"workers": map[string]any{"machineDeployments": []any{
			map[string]any{"class": "amd64"},
			map[string]any{"class": "capi-placeholder"},
		}},
	})
	obj.SetResourceVersion("3")
	obj.SetManagedFields(entries)
	return obj
}

func classManagers(t *testing.T, client *ObjectClient) []meta_v1.ManagedFieldsEntry {
	t.Helper()
	live, err := client.Get(context.Background(), gvkTestClusterClass, "capi", "talos")
	if err != nil {
		t.Fatal(err)
	}
	return live.GetManagedFields()
}

func TestReleaseEntry_DropsTheClusterManagerFromAPoolEntry(t *testing.T) {
	pool := "terraform-provider-capi/node-pool/amd64"
	client, _ := newFakeObjectClient(t, sharedClass(
		t,
		fieldsEntry(
			t,
			DefaultFieldManager,
			meta_v1.ManagedFieldsOperationApply,
			clusterV1beta2,
			clusterOwn,
		),
		fieldsEntry(t, pool, meta_v1.ManagedFieldsOperationApply, clusterV1beta2, poolOwn),
	))
	released, err := client.ReleaseEntry(
		context.Background(),
		gvkTestClusterClass,
		"capi",
		"talos",
		DefaultFieldManager,
		classEntryPath(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !released {
		t.Fatal("ReleaseEntry released nothing")
	}
	entries := classManagers(t, client)
	if got, want := entryFields(
		t,
		entries,
		DefaultFieldManager,
	), decodeJSON(
		t,
		clusterRest,
	); !reflect.DeepEqual(
		got,
		want,
	) {
		t.Errorf("%s keeps %v, want %v", DefaultFieldManager, got, want)
	}
	if got, want := entryFields(
		t,
		entries,
		pool,
	), decodeJSON(
		t,
		poolOwn,
	); !reflect.DeepEqual(
		got,
		want,
	) {
		t.Errorf("the pool's manager keeps %v, want %v", got, want)
	}
}

func TestReleaseEntry_NeverOrphans(t *testing.T) {
	client, _ := newFakeObjectClient(t, sharedClass(
		t,
		fieldsEntry(
			t,
			DefaultFieldManager,
			meta_v1.ManagedFieldsOperationApply,
			clusterV1beta2,
			clusterOwn,
		),
	))
	released, err := client.ReleaseEntry(
		context.Background(),
		gvkTestClusterClass,
		"capi",
		"talos",
		DefaultFieldManager,
		classEntryPath(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if released {
		t.Error("ReleaseEntry released an entry no other manager owns")
	}
	if got, want := entryFields(
		t,
		classManagers(t, client),
		DefaultFieldManager,
	), decodeJSON(
		t,
		clusterOwn,
	); !reflect.DeepEqual(
		got,
		want,
	) {
		t.Errorf("%s keeps %v, want %v", DefaultFieldManager, got, want)
	}
}

// An entry the manager never owned is nothing to release.
func TestReleaseEntry_NotOwned(t *testing.T) {
	pool := "terraform-provider-capi/node-pool/amd64"
	client, _ := newFakeObjectClient(t, sharedClass(
		t,
		fieldsEntry(
			t,
			DefaultFieldManager,
			meta_v1.ManagedFieldsOperationApply,
			clusterV1beta2,
			clusterRest,
		),
		fieldsEntry(t, pool, meta_v1.ManagedFieldsOperationApply, clusterV1beta2, poolOwn),
	))
	released, err := client.ReleaseEntry(
		context.Background(),
		gvkTestClusterClass,
		"capi",
		"talos",
		DefaultFieldManager,
		classEntryPath(),
	)
	if err != nil || released {
		t.Errorf("ReleaseEntry() = %v, %v; want false, nil", released, err)
	}
}

// The co-owner is compared at the same API version only: a path recorded at
// another version is not comparable.
func TestReleaseEntry_OtherVersionIsNoCoOwner(t *testing.T) {
	pool := "terraform-provider-capi/node-pool/amd64"
	client, _ := newFakeObjectClient(t, sharedClass(
		t,
		fieldsEntry(
			t,
			DefaultFieldManager,
			meta_v1.ManagedFieldsOperationApply,
			clusterV1beta2,
			clusterOwn,
		),
		fieldsEntry(
			t,
			pool,
			meta_v1.ManagedFieldsOperationApply,
			"cluster.x-k8s.io/v1beta1",
			poolOwn,
		),
	))
	released, err := client.ReleaseEntry(
		context.Background(),
		gvkTestClusterClass,
		"capi",
		"talos",
		DefaultFieldManager,
		classEntryPath(),
	)
	if err != nil || released {
		t.Errorf("ReleaseEntry() = %v, %v; want false, nil", released, err)
	}
}
