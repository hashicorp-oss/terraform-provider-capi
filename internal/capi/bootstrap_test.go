// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestKindBootstrapperConstructors(t *testing.T) {
	b := NewKindBootstrapper()
	if b.nodeImage != "" {
		t.Errorf("expected empty nodeImage, got %q", b.nodeImage)
	}

	b2 := NewKindBootstrapperWithNodeImage("kindest/node:v1.31.0")
	if b2.nodeImage != "kindest/node:v1.31.0" {
		t.Errorf("expected nodeImage 'kindest/node:v1.31.0', got %q", b2.nodeImage)
	}
}

func TestKindBootstrapper_GenerateKindConfig(t *testing.T) {
	b := NewKindBootstrapper()

	opts := BootstrapOptions{
		Name: "test",
		ExtraPortMappings: []PortMapping{
			{ContainerPort: 80, HostPort: 8080, Protocol: "TCP"},
			{ContainerPort: 443, HostPort: 8443},
		},
	}

	config, err := b.generateKindConfig("test", opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := `kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
  extraPortMappings:
  - containerPort: 80
    hostPort: 8080
    protocol: TCP
  - containerPort: 443
    hostPort: 8443
    protocol: TCP
`
	if config != expected {
		t.Errorf("config mismatch:\nexpected:\n%s\ngot:\n%s", expected, config)
	}
}

func TestKindBootstrapper_GenerateKindConfig_NoPortMappings(t *testing.T) {
	b := NewKindBootstrapper()
	config, err := b.generateKindConfig("test", BootstrapOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := `kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
`
	if config != expected {
		t.Errorf("config mismatch:\nexpected:\n%s\ngot:\n%s", expected, config)
	}
}

// The node image never follows the workload cluster's version: kind has no
// image for every version a workload cluster may run, and the bootstrap
// cluster only runs the CAPI providers.
func TestKindBootstrapper_ImageIgnoresTheWorkloadVersion(t *testing.T) {
	if got := NewKindBootstrapper().imageFor(BootstrapOptions{KubernetesVersion: "v1.37.0"}); got != "" {
		t.Errorf("image = %q, want kind's own default", got)
	}
	b := NewKindBootstrapperWithNodeImage("registry.local/kindest/node:v1.36.1")
	if got := b.imageFor(BootstrapOptions{KubernetesVersion: "v1.37.0"}); got != b.nodeImage {
		t.Errorf("image = %q, want the explicit %q", got, b.nodeImage)
	}
}

// TestKindBootstrapper_E2E drives a real kind cluster through Create, Exists
// and Delete: Docker and the kindest/node image are needed, so it runs only
// with KIND_E2E set (KIND_E2E_NAME names the cluster; default
// capi-tf-kind-e2e). The unit run never touches the Docker daemon.
func TestKindBootstrapper_E2E(t *testing.T) {
	if os.Getenv("KIND_E2E") == "" {
		t.Skip("set KIND_E2E=1 to run the kind bootstrapper against Docker")
	}
	name := os.Getenv("KIND_E2E_NAME")
	if name == "" {
		name = "capi-tf-kind-e2e"
	}
	ctx := context.Background()
	b := NewKindBootstrapper()
	if exists, err := b.Exists(ctx, name); err != nil {
		t.Fatalf("listing kind clusters: %v", err)
	} else if exists {
		t.Fatalf("kind cluster %s exists already; delete it first", name)
	}
	cluster, err := b.Create(ctx, BootstrapOptions{Name: name, KubernetesVersion: "v9.9.9"})
	if err != nil {
		t.Fatalf("creating %s (the workload version must not pick the image): %v", name, err)
	}
	t.Cleanup(func() { _ = b.Delete(ctx, cluster) })
	if _, err := os.Stat(cluster.KubeconfigPath); err != nil {
		t.Fatalf("kubeconfig %s: %v", cluster.KubeconfigPath, err)
	}
	if exists, err := b.Exists(ctx, name); err != nil || !exists {
		t.Fatalf("exists = %v, %v after create", exists, err)
	}
	again, err := b.Create(ctx, BootstrapOptions{Name: name})
	if err != nil || again.Name != name {
		t.Fatalf("a second create reuses the cluster: %+v, %v", again, err)
	}
	if err := b.Delete(ctx, cluster); err != nil {
		t.Fatalf("deleting %s: %v", name, err)
	}
	if exists, err := b.Exists(ctx, name); err != nil || exists {
		t.Fatalf("exists = %v, %v after delete", exists, err)
	}
	if _, err := os.Stat(cluster.KubeconfigPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the kubeconfig goes with the cluster: %v", err)
	}
}

// A kind cluster's kubeconfig is exported under the user's cache directory,
// not the temp directory a reboot clears.
func TestKindKubeconfigPath(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	got, err := kindKubeconfigPath("prod-bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(cache, "terraform-provider-capi", "kind", "prod-bootstrap-kubeconfig")
	if got != want {
		t.Errorf("path = %s, want %s", got, want)
	}
	if st, err := os.Stat(filepath.Dir(got)); err != nil || !st.IsDir() {
		t.Errorf("the directory is created: %v", err)
	}
	var _ KubeconfigExporter = NewKindBootstrapper()
}
