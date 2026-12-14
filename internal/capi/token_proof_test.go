// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

// poolOperation is one call a pool makes, by name.
type poolOperation struct {
	name string
	run  func() error
}

// denials runs every operation and returns the ones the API server refused
// as forbidden, by name; any other failure fails the test.
func denials(t *testing.T, ops []poolOperation) []string {
	t.Helper()
	var denied []string
	for _, op := range ops {
		err := op.run()
		switch {
		case err == nil:
		case apierrors.IsForbidden(err) || strings.Contains(err.Error(), "forbidden"):
			denied = append(denied, op.name)
			t.Logf("denied: %s: %v", op.name, err)
		default:
			t.Fatalf("%s: %v", op.name, err)
		}
	}
	return denied
}

// dockerTokenResources are the kinds a docker_kubeadm pool applies.
var dockerTokenResources = []schema.GroupVersionResource{
	{
		Group:    "infrastructure.cluster.x-k8s.io",
		Version:  "v1beta2",
		Resource: "dockermachinetemplates",
	},
	{Group: "bootstrap.cluster.x-k8s.io", Version: "v1beta2", Resource: "kubeadmconfigtemplates"},
}

// Proof S4 (proofs §4) on TokenObjects: a whole pool lifecycle runs through
// the cluster's token, and the ServiceAccount does not list its Secret.
func TestProof_TokenRunsAPool(t *testing.T) {
	ctx := context.Background()
	adminCfg := proofAdminConfig(t)
	admin := proofClient(t, adminCfg, "proof/cluster")
	ns := proofNamespace(t, admin)
	opts := proofDockerClass(ns, nil) // no worker patch: the only pool comes and goes

	// The CRD-read ClusterRole and its binding are cluster scoped: cleanup
	// removes them however the test ends.
	objs := TokenObjects(ns, "proof", dockerTokenResources)
	t.Cleanup(func() {
		for _, o := range objs {
			if o.GetNamespace() != "" {
				continue
			}
			if err := admin.Delete(
				context.Background(), o.GroupVersionKind(), "", o.GetName(),
			); err != nil {
				t.Errorf("cleanup: deleting %s %s: %v", o.GetKind(), o.GetName(), err)
			}
		}
	})
	applyAll(t, admin, proofRender(t, opts))
	waitUntil(t, 10*time.Minute, "the workload kubeconfig Secret", func() (bool, error) {
		_, err := admin.Get(
			ctx,
			schema.GroupVersionKind{Version: "v1", Kind: "Secret"},
			ns,
			"proof-kubeconfig",
		)
		return err == nil, err
	})

	ptrs := make([]*unstructured.Unstructured, len(objs))
	for i := range objs {
		ptrs[i] = &objs[i]
	}
	applyAll(t, admin, ptrs)
	token, ca, err := ReadToken(ctx, admin, ns, "proof")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &rest.Config{
		Host:            adminCfg.Host,
		TLSClientConfig: rest.TLSClientConfig{CAData: []byte(ca)},
		BearerToken:     token,
	}

	entry, templates := poolObjects(t, opts, "md-t")
	classGVK := proofGVK(t, admin, "ClusterClass")
	clusterGVK := proofGVK(t, admin, "Cluster")
	c := proofClient(t, cfg, "proof/pool/md-t")
	apply := func(o *unstructured.Unstructured) func() error {
		return func() error { _, err := c.Apply(ctx, o, false); return err }
	}
	operations := []poolOperation{
		{"list CRDs (the kind catalog)", func() error { _, err := c.Catalog(ctx); return err }},
		{"apply the worker templates", func() error {
			for _, tmpl := range templates {
				if err := apply(tmpl)(); err != nil {
					return err
				}
			}
			return nil
		}},
		{"apply the worker class entry", apply(classEntryApply(classGVK, ns, "proof", entry))},
		{
			"apply the topology entry",
			apply(topologyEntry(clusterGVK, ns, "proof", "md-t", "md-t", 0, nil)),
		},
		{"list MachineDeployments", func() error {
			_, err := c.List(ctx, proofGVK(t, admin, "MachineDeployment"), ns, "")
			return err
		}},
		{"get the workload kubeconfig Secret", func() error {
			_, err := c.Get(
				ctx,
				schema.GroupVersionKind{Version: "v1", Kind: "Secret"},
				ns,
				"proof-kubeconfig",
			)
			return err
		}},
	}
	if denied := denials(t, operations); len(denied) > 0 {
		t.Fatalf("denied through the token: %v", denied)
	}
	removePool(t, c, opts, ns, "proof", "md-t") // releases what the operations applied
	addPool(t, c, opts, ns, "proof", "md-t")
	removePool(t, c, opts, ns, "proof", "md-t")

	sa, err := admin.Get(
		ctx,
		schema.GroupVersionKind{Version: "v1", Kind: "ServiceAccount"},
		ns,
		"proof-capi",
	)
	if err != nil {
		t.Fatal(err)
	}
	refs, _, _ := unstructured.NestedSlice(sa.Object, "secrets")
	for _, r := range refs {
		if ref, _ := r.(map[string]any); ref["name"] == "proof-capi-token" {
			t.Errorf("the ServiceAccount lists its token Secret: %v", refs)
		}
	}
}
