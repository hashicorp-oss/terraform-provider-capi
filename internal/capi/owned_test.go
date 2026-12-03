// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"reflect"
	"testing"

	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func managedEntry(manager, apiVersion, fields string) meta_v1.ManagedFieldsEntry {
	return meta_v1.ManagedFieldsEntry{
		Manager:    manager,
		Operation:  meta_v1.ManagedFieldsOperationApply,
		APIVersion: apiVersion,
		FieldsType: "FieldsV1",
		FieldsV1:   meta_v1.NewFieldsV1(fields),
	}
}

func ownedHardware(entries ...meta_v1.ManagedFieldsEntry) *unstructured.Unstructured {
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "tinkerbell.org/v1alpha2",
		"kind":       "Hardware",
		"metadata": map[string]any{
			"name":      "nuc",
			"namespace": "tinkerbell",
			"labels": map[string]any{
				"tinkerbell.org/role":               "worker",
				"v1alpha1.tinkerbell.org/ownerName": "talos-abc",
			},
			"annotations": map[string]any{
				"tinkerbell.org/talos-arch":           "amd64",
				"v1alpha1.tinkerbell.org/provisioned": "true",
			},
		},
		"spec": map[string]any{
			"agentID": "aa",
			"auto":    map[string]any{"enrollmentEnabled": true},
			"bmc": map[string]any{"connection": map[string]any{
				"host": "10.0.0.1",
				"port": int64(443),
			}},
			"instance": map[string]any{"lookupID": "aa", "userdata": "machine: {}\n"},
			"networkInterfaces": map[string]any{
				"aa": map[string]any{"netboot": map[string]any{"disabled": true}},
			},
			"storageDevices": []any{map[string]any{"name": "/dev/sda"}},
			"tags":           []any{"a", "b", "c"},
			"volumes": []any{
				map[string]any{"name": "data", "size": int64(10), "class": "fast"},
				map[string]any{"name": "logs", "size": int64(5)},
			},
			"empty": map[string]any{"filled": "by a controller"},
		},
	}}
	live.SetManagedFields(entries)
	return live
}

// What a manager applied is what its managedFields entry names: a field
// owned outright whole, an object member by member, a merged list item by
// item, and nothing a controller, a seed or another manager wrote.
func TestOwnedBy(t *testing.T) {
	const mine = `{
		"f:metadata": {
			"f:labels": {"f:tinkerbell.org/role": {}},
			"f:annotations": {"f:tinkerbell.org/talos-arch": {}}
		},
		"f:spec": {
			"f:agentID": {},
			"f:auto": {"f:enrollmentEnabled": {}},
			"f:bmc": {"f:connection": {"f:host": {}, "f:port": {}}},
			"f:instance": {".": {}, "f:lookupID": {}},
			"f:storageDevices": {},
			"f:tags": {"v:\"a\"": {}, "v:\"c\"": {}},
			"f:volumes": {"k:{\"name\":\"data\"}": {".": {}, "f:name": {}, "f:size": {}}},
			"f:empty": {".": {}},
			"f:gone": {}
		}
	}`
	live := ownedHardware(
		managedEntry(DefaultFieldManager, "tinkerbell.org/v1alpha2", mine),
		managedEntry(
			DefaultFieldManager+"/seed",
			"tinkerbell.org/v1alpha2",
			`{"f:spec":{"f:networkInterfaces":{}}}`,
		),
		meta_v1.ManagedFieldsEntry{
			Manager:    "capt",
			Operation:  meta_v1.ManagedFieldsOperationUpdate,
			APIVersion: "tinkerbell.org/v1alpha2",
			FieldsV1:   meta_v1.NewFieldsV1(`{"f:spec":{"f:instance":{"f:userdata":{}}}}`),
		},
	)
	got, applied, err := OwnedBy(live, DefaultFieldManager)
	if err != nil || !applied {
		t.Fatalf("applied %v, err %v", applied, err)
	}
	wantSpec := map[string]any{
		"agentID": "aa",
		"auto":    map[string]any{"enrollmentEnabled": true},
		"bmc": map[string]any{"connection": map[string]any{
			"host": "10.0.0.1",
			"port": int64(443),
		}},
		"instance":       map[string]any{"lookupID": "aa"},
		"storageDevices": []any{map[string]any{"name": "/dev/sda"}},
		"tags":           []any{"a", "c"},
		"volumes":        []any{map[string]any{"name": "data", "size": int64(10)}},
		"empty":          map[string]any{},
	}
	if !reflect.DeepEqual(got.Spec, wantSpec) {
		t.Errorf("spec = %v\nwant   %v", got.Spec, wantSpec)
	}
	if !reflect.DeepEqual(got.Labels, map[string]string{"tinkerbell.org/role": "worker"}) {
		t.Errorf("labels = %v", got.Labels)
	}
	if !reflect.DeepEqual(
		got.Annotations,
		map[string]string{"tinkerbell.org/talos-arch": "amd64"},
	) {
		t.Errorf("annotations = %v", got.Annotations)
	}
}

// An object the manager never applied, or applied at another API version
// (whose field paths are that version's), records no apply.
func TestOwnedBy_NoComparableApply(t *testing.T) {
	for name, live := range map[string]*unstructured.Unstructured{
		"no entries": ownedHardware(),
		"another manager": ownedHardware(
			managedEntry("terraform", "tinkerbell.org/v1alpha2", `{"f:spec":{"f:agentID":{}}}`),
		),
		"another version": ownedHardware(
			managedEntry(
				DefaultFieldManager,
				"tinkerbell.org/v1alpha1",
				`{"f:spec":{"f:disks":{}}}`,
			),
		),
		"an update, not an apply": ownedHardware(meta_v1.ManagedFieldsEntry{
			Manager:    DefaultFieldManager,
			Operation:  meta_v1.ManagedFieldsOperationUpdate,
			APIVersion: "tinkerbell.org/v1alpha2",
			FieldsV1:   meta_v1.NewFieldsV1(`{"f:spec":{"f:agentID":{}}}`),
		}),
	} {
		if got, applied, err := OwnedBy(live, DefaultFieldManager); applied || got != nil ||
			err != nil {
			t.Errorf("%s: owned %v, applied %v, err %v", name, got, applied, err)
		}
	}

	// An apply that set metadata only owns no spec.
	live := ownedHardware(managedEntry(
		DefaultFieldManager,
		"tinkerbell.org/v1alpha2",
		`{"f:metadata":{"f:labels":{"f:tinkerbell.org/role":{}}}}`,
	))
	got, applied, err := OwnedBy(live, DefaultFieldManager)
	if err != nil || !applied || got.Spec != nil || len(got.Labels) != 1 || got.Annotations != nil {
		t.Errorf("metadata only: %+v, applied %v, err %v", got, applied, err)
	}
}
