// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func dockerKubeadmStack() DockerKubeadmStack {
	return DockerKubeadmStack{ControlPlane: DockerKubeadmControlPlane{
		Replicas:        1,
		RolloutStrategy: "RollingUpdate",
		HealthCheck:     DefaultControlPlaneHealthCheck(),
		Deletion:        DefaultDeletion(),
	}}
}

func dockerStackCluster() StackCluster {
	return StackCluster{
		Name:              "dev",
		Namespace:         "default",
		KubernetesVersion: "v1.37.0",
		Network: NetworkConfig{
			PodCIDRs:      []string{"192.168.0.0/16"},
			ServiceCIDRs:  []string{"10.128.0.0/12"},
			ServiceDomain: "cluster.local",
		},
	}
}

func dockerKinds(t *testing.T) *KindCatalog {
	t.Helper()
	return NewKindCatalog(loadTestCRDs(t, "core.yaml", "docker-kubeadm.yaml"))
}

func TestDockerKubeadmStack_Golden(t *testing.T) {
	kinds := dockerKinds(t)
	opts, err := dockerKubeadmStack().Options(dockerStackCluster(), kinds)
	if err != nil {
		t.Fatal(err)
	}
	out, err := NewManifestGenerator(staticKindResolver{kinds}).
		Render(context.Background(), &Cluster{Name: "mgmt"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	assertManifestMatchesGolden(t, "stack-docker-kubeadm", out.Manifest)

	objs, err := DecodeDocuments(out.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	kinds2 := map[string]int{}
	for _, o := range objs {
		kinds2[o.GetKind()]++
	}
	for kind, n := range map[string]int{
		"ClusterClass":                1,
		"DockerClusterTemplate":       1,
		"KubeadmControlPlaneTemplate": 1,
		"DockerMachineTemplate":       2, // the control plane's and the placeholder's
		"KubeadmConfigTemplate":       1,
		"Cluster":                     1,
	} {
		if kinds2[kind] != n {
			t.Errorf("rendered %d %s, want %d", kinds2[kind], kind, n)
		}
	}
	for _, o := range objs {
		switch o.GetKind() {
		case "KubeadmControlPlaneTemplate":
			spec, _, _ := unstructured.NestedMap(
				o.Object, "spec", "template", "spec", "kubeadmConfigSpec",
			)
			if len(spec) == 0 {
				t.Error("the KubeadmControlPlaneTemplate has an empty kubeadmConfigSpec")
			}
		case "ClusterClass":
			workers, _, _ := unstructured.NestedSlice(
				o.Object,
				"spec",
				"workers",
				"machineDeployments",
			)
			if len(workers) != 1 {
				t.Fatalf("worker classes = %v, want the placeholder alone", workers)
			}
			w, _ := workers[0].(map[string]any)
			if w["class"] != PlaceholderWorkerClass {
				t.Errorf("worker class = %v, want %s", w["class"], PlaceholderWorkerClass)
			}
		}
	}
}

func TestDockerKubeadmStack_WorkerClassBounds(t *testing.T) {
	w, err := dockerKubeadmStack().WorkerClass(dockerStackCluster(), PoolSpec{
		Class:       "md-0",
		HealthCheck: DefaultPoolHealthCheck(),
		Deletion:    Deletion{DrainTimeout: time.Minute, VolumeDetachTimeout: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	if w.Deletion["nodeDrainTimeoutSeconds"] != int64(60) {
		t.Errorf("deletion = %v", w.Deletion)
	}
	if w.HealthCheck == nil {
		t.Error("no health check")
	}
	if len(w.BootstrapSpec) == 0 {
		t.Error("a KubeadmConfigTemplate spec needs at least one property")
	}
}

func TestDockerKubeadmStack_NoPoolVariables(t *testing.T) {
	vars, err := dockerKubeadmStack().PoolVariables(PoolOverrides{ConfigPatches: []string{"x"}})
	if err != nil || vars != nil {
		t.Errorf("PoolVariables() = %v, %v; want nil, nil", vars, err)
	}
}
