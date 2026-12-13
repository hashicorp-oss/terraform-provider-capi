// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/restmapper"
)

// Every object the docker_kubeadm stack renders is one the proof cluster's
// CRDs and webhooks accept: a server-side dry run creates nothing. The
// Cluster is left out: its webhook needs the ClusterClass to exist.
func TestProof_DockerKubeadmStackIsAccepted(t *testing.T) {
	cfg := proofAdminConfig(t)
	c := proofClient(t, cfg, "proof/docker-kubeadm-stack")
	ns := proofNamespace(t, c)
	sc := dockerStackCluster()
	sc.Namespace = ns
	mgmt := &Cluster{Name: "capi-proof", KubeconfigPath: proofKubeconfig(t), RESTConfig: cfg}
	kinds, err := NewCRDKindResolver().Kinds(context.Background(), mgmt)
	if err != nil {
		t.Fatal(err)
	}
	opts, err := dockerKubeadmStack().Options(sc, kinds)
	if err != nil {
		t.Fatal(err)
	}
	objs := proofRender(t, opts)

	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	disc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(disc))
	for _, o := range objs {
		if o.GetKind() == "Cluster" {
			continue
		}
		gvk := o.GroupVersionKind()
		m, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			t.Fatalf("mapping %s: %v", gvk, err)
		}
		if _, err := dyn.Resource(m.Resource).Namespace(ns).Apply(
			context.Background(),
			o.GetName(),
			o,
			meta_v1.ApplyOptions{
				FieldManager: "proof/docker-kubeadm-stack",
				DryRun:       []string{meta_v1.DryRunAll},
			},
		); err != nil {
			t.Errorf("dry run of %s %s: %v", o.GetKind(), o.GetName(), err)
		}
	}
}
