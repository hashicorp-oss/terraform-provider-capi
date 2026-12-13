// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
)

// The kubeadm control plane the generator renders with no spec of its own is
// one Cluster API v1.14 accepts: its CRD refuses an empty kubeadmConfigSpec
// (proofs report §6.2). A server-side dry run on the proof cluster runs the
// CRD's validation and the webhooks without creating anything.
func TestProof_KubeadmDefaultIsAccepted(t *testing.T) {
	cfg := proofAdminConfig(t)
	c := proofClient(t, cfg, "proof/kubeadm-default")
	ns := proofNamespace(t, c)
	objs := proofRender(t, GenerateOptions{
		ClusterName:       "kubeadm-default",
		Namespace:         ns,
		KubernetesVersion: "v1.34.0",
		Infrastructure:    InfrastructureSpec{Provider: "docker"},
		ControlPlane:      ControlPlaneSpec{Provider: "kubeadm", TemplateSpec: map[string]any{}},
	})
	kcps := objectsOfKind(objs, "KubeadmControlPlane")
	if len(kcps) != 1 {
		t.Fatalf("rendered %d KubeadmControlPlanes", len(kcps))
	}
	kcp := kcps[0]
	gvk := kcp.GroupVersionKind()
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	gvr := gvk.GroupVersion().WithResource("kubeadmcontrolplanes")
	if _, err := dyn.Resource(gvr).Namespace(ns).Apply(
		context.Background(),
		kcp.GetName(),
		kcp,
		meta_v1.ApplyOptions{
			FieldManager: "proof/kubeadm-default",
			DryRun:       []string{meta_v1.DryRunAll},
		},
	); err != nil {
		t.Fatalf("dry run of the rendered KubeadmControlPlane: %v", err)
	}
}
