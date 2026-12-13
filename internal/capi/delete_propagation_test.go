// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// recordDeletePropagation records the propagation policy of every delete the
// fake receives, and lets the fake carry the delete out.
func recordDeletePropagation(fake *dynamicfake.FakeDynamicClient) *[]meta_v1.DeletionPropagation {
	var seen []meta_v1.DeletionPropagation
	fake.PrependReactor(
		"delete",
		"*",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			if d, ok := action.(k8stesting.DeleteActionImpl); ok &&
				d.DeleteOptions.PropagationPolicy != nil {
				seen = append(seen, *d.DeleteOptions.PropagationPolicy)
			} else {
				seen = append(seen, "")
			}
			return false, nil, nil
		},
	)
	return &seen
}

// A Cluster is deleted with background propagation: Cluster API orders its
// own deletion (machines, then the infrastructure cluster), and foreground
// propagation let the garbage collector delete the DockerCluster beside the
// machines, stranding CAPD DockerMachines (proofs report §6.1).
func TestDynamicApplier_DeleteUsesBackgroundPropagation(t *testing.T) {
	ctx := context.Background()
	client, fake := newFakeObjectClient(
		t,
		testCRD(coreCRDName, "cluster.x-k8s.io", "cluster-api", "Cluster", "1"),
	)
	applier := NewDynamicApplier().WithClients(func(*Cluster, string) (*ObjectClient, error) {
		return client, nil
	})
	mgmt := &Cluster{Name: "mgmt"}
	if err := applier.Apply(ctx, mgmt, []byte(`apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: dev
  namespace: default
spec: {}
`)); err != nil {
		t.Fatal(err)
	}
	seen := recordDeletePropagation(fake)
	if err := applier.Delete(ctx, mgmt, "dev", "default"); err != nil {
		t.Fatal(err)
	}
	if len(*seen) != 1 || (*seen)[0] != meta_v1.DeletePropagationBackground {
		t.Errorf("propagation = %v, want [Background]", *seen)
	}
}

// Every other object this provider deletes (templates, class entries' objects,
// a pool's machines) goes the same way: the owning controller orders the rest.
func TestObjectClient_DeleteUsesBackgroundPropagation(t *testing.T) {
	ctx := context.Background()
	client, fake := newFakeObjectClient(t)
	obj := testObject(
		gvkMachineTemplate,
		"worker-abc",
		map[string]any{"template": map[string]any{}},
	)
	if _, err := client.Apply(ctx, obj, false); err != nil {
		t.Fatal(err)
	}
	seen := recordDeletePropagation(fake)
	if err := client.Delete(ctx, gvkMachineTemplate, "capi", "worker-abc"); err != nil {
		t.Fatal(err)
	}
	if len(*seen) != 1 || (*seen)[0] != meta_v1.DeletePropagationBackground {
		t.Errorf("propagation = %v, want [Background]", *seen)
	}
}
