// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestDynamicApplier_NewDefaults(t *testing.T) {
	a := NewDynamicApplier()
	if a.fieldManager != "terraform-provider-capi" {
		t.Errorf("expected field manager 'terraform-provider-capi', got %q", a.fieldManager)
	}
}

func TestDynamicApplier_CustomFieldManager(t *testing.T) {
	a := NewDynamicApplierWithFieldManager("custom-manager")
	if a.fieldManager != "custom-manager" {
		t.Errorf("expected field manager 'custom-manager', got %q", a.fieldManager)
	}
}

// The applier, on a fake through WithClients: Apply server-side-applies
// every document under its field manager, Get reads the Cluster at the
// core version the catalog says, Pause and Unpause patch spec.paused, and a
// cluster that is not there is ErrClusterNotFound from each of them.
func TestDynamicApplier_OnAFake(t *testing.T) {
	ctx := context.Background()
	client, fake := newFakeObjectClient(
		t,
		testCRD(coreCRDName, "cluster.x-k8s.io", "cluster-api", "Cluster", "1"),
	)
	applier := NewDynamicApplier().WithClients(func(*Cluster, string) (*ObjectClient, error) {
		return client, nil
	})
	mgmt := &Cluster{Name: "mgmt"}
	manifest := []byte(`apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: dev
  namespace: default
spec: {}
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: extra
  namespace: default
data:
  k: v
`)
	if err := applier.Apply(ctx, mgmt, manifest); err != nil {
		t.Fatal(err)
	}
	applies := 0
	for _, a := range fake.Actions() {
		if a.GetVerb() == "patch" {
			applies++
		}
	}
	if applies != 2 {
		t.Errorf("applies = %d, want one per document", applies)
	}
	if _, err := applier.Get(ctx, mgmt, "dev", "default"); err != nil {
		t.Fatalf("get: %v", err)
	}
	if err := applier.Pause(ctx, mgmt, "dev", "default"); err != nil {
		t.Fatal(err)
	}
	obj, _ := applier.Get(ctx, mgmt, "dev", "default")
	if paused, _, _ := unstructured.NestedBool(obj.Object, "spec", "paused"); !paused {
		t.Error("Pause sets spec.paused")
	}
	if err := applier.Unpause(ctx, mgmt, "dev", "default"); err != nil {
		t.Fatal(err)
	}
	obj, _ = applier.Get(ctx, mgmt, "dev", "default")
	if paused, _, _ := unstructured.NestedBool(obj.Object, "spec", "paused"); paused {
		t.Error("Unpause clears spec.paused")
	}
	for name, op := range map[string]func() error{
		"get":     func() error { _, err := applier.Get(ctx, mgmt, "gone", "default"); return err },
		"pause":   func() error { return applier.Pause(ctx, mgmt, "gone", "default") },
		"unpause": func() error { return applier.Unpause(ctx, mgmt, "gone", "default") },
		"delete":  func() error { return applier.Delete(ctx, mgmt, "gone", "default") },
	} {
		if err := op(); !errors.Is(err, ErrClusterNotFound) {
			t.Errorf("%s of a missing cluster: err = %v, want ErrClusterNotFound", name, err)
		}
	}
	if err := applier.Delete(ctx, mgmt, "dev", "default"); err != nil {
		t.Fatal(err)
	}
	if _, err := applier.Get(ctx, mgmt, "dev", "default"); !errors.Is(err, ErrClusterNotFound) {
		t.Errorf("after delete: err = %v", err)
	}
	if err := applier.Apply(ctx, mgmt, []byte("not: [yaml")); !errors.Is(err, ErrManifestApply) {
		t.Errorf("a bad manifest: err = %v, want ErrManifestApply", err)
	}
}
