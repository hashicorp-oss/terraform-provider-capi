// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	kindcluster "sigs.k8s.io/kind/pkg/cluster"
)

// KindBootstrapper creates bootstrap clusters using kind (Kubernetes in Docker).
// Uses the kind Go library directly instead of shelling out to the kind CLI.
// This mirrors EKS Anywhere's bootstrap cluster approach.
type KindBootstrapper struct {
	// nodeImage overrides the default kind node image (e.g. "kindest/node:v1.31.0").
	nodeImage string
}

// NewKindBootstrapper creates a new KindBootstrapper.
func NewKindBootstrapper() *KindBootstrapper {
	return &KindBootstrapper{}
}

// NewKindBootstrapperWithNodeImage creates a KindBootstrapper with a specific node image.
func NewKindBootstrapperWithNodeImage(nodeImage string) *KindBootstrapper {
	return &KindBootstrapper{
		nodeImage: nodeImage,
	}
}

// Create creates a new kind cluster for use as a CAPI bootstrap cluster.
func (b *KindBootstrapper) Create(ctx context.Context, opts BootstrapOptions) (*Cluster, error) {
	provider := kindcluster.NewProvider()

	name := opts.Name
	if name == "" {
		name = "capi-bootstrap"
	}

	// Check if cluster already exists
	exists, err := b.Exists(ctx, name)
	if err != nil {
		return nil, &BootstrapError{ClusterName: name, Operation: "check-exists", Err: err}
	}
	if exists {
		// Return existing cluster info
		return b.clusterFromName(name)
	}

	// Build kind create options
	var createOpts []kindcluster.CreateOption

	if image := b.imageFor(opts); image != "" {
		createOpts = append(createOpts, kindcluster.CreateWithNodeImage(image))
	}

	// If extra port mappings are needed, generate a kind config
	if len(opts.ExtraPortMappings) > 0 {
		config, err := b.generateKindConfig(name, opts)
		if err != nil {
			return nil, &BootstrapError{ClusterName: name, Operation: "generate-config", Err: err}
		}
		createOpts = append(createOpts, kindcluster.CreateWithRawConfig([]byte(config)))
	}

	// Wait for ready
	createOpts = append(createOpts, kindcluster.CreateWithWaitForReady(5*time.Minute))

	if err := provider.Create(name, createOpts...); err != nil {
		return nil, &BootstrapError{
			ClusterName: name,
			Operation:   "create",
			Err:         fmt.Errorf("%w: %v", ErrBootstrapClusterCreate, err),
		}
	}

	return b.clusterFromName(name)
}

// imageFor is the node image the bootstrap cluster runs: the one the
// bootstrapper was built with, else "" for kind's own pinned default, the
// image the vendored kind release is tested with. The workload cluster's
// Kubernetes version (BootstrapOptions.KubernetesVersion) plays no part: the
// bootstrap cluster only runs the CAPI providers, and kind has no image for
// every version a workload cluster may run.
func (b *KindBootstrapper) imageFor(BootstrapOptions) string {
	return b.nodeImage
}

// Delete deletes a kind bootstrap cluster and the kubeconfig written for it
// (an admin credential that would otherwise stay in the temp dir).
func (b *KindBootstrapper) Delete(ctx context.Context, cluster *Cluster) error {
	provider := kindcluster.NewProvider()

	if err := provider.Delete(cluster.Name, ""); err != nil {
		return &BootstrapError{
			ClusterName: cluster.Name,
			Operation:   "delete",
			Err:         fmt.Errorf("%w: %v", ErrBootstrapClusterDelete, err),
		}
	}
	if path, err := kindKubeconfigPath(cluster.Name); err == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return &BootstrapError{
				ClusterName: cluster.Name,
				Operation:   "remove-kubeconfig",
				Err:         err,
			}
		}
	}

	return nil
}

// Exists checks if a kind cluster with the given name exists.
func (b *KindBootstrapper) Exists(ctx context.Context, name string) (bool, error) {
	provider := kindcluster.NewProvider()

	clusters, err := provider.List()
	if err != nil {
		return false, fmt.Errorf("listing kind clusters: %w", err)
	}

	for _, c := range clusters {
		if c == name {
			return true, nil
		}
	}

	return false, nil
}

// Kubeconfig exports the kubeconfig of an existing kind cluster and returns
// its path, for a resource that reaches a bootstrap cluster it recorded
// (a Read or destroy of an unfinished create). The file is written on
// every call: the kind cluster outlives a cleared temp directory, the
// export must not. A cluster kind does not list returns an error wrapping
// ErrBootstrapClusterNotFound.
func (b *KindBootstrapper) Kubeconfig(ctx context.Context, name string) (string, error) {
	exists, err := b.Exists(ctx, name)
	if err != nil {
		return "", &BootstrapError{ClusterName: name, Operation: "check-exists", Err: err}
	}
	if !exists {
		return "", &BootstrapError{
			ClusterName: name,
			Operation:   "get-kubeconfig",
			Err:         ErrBootstrapClusterNotFound,
		}
	}
	cluster, err := b.clusterFromName(name)
	if err != nil {
		return "", err
	}
	return cluster.KubeconfigPath, nil
}

// kindKubeconfigPath is where a kind cluster's kubeconfig is exported:
// <user cache dir>/terraform-provider-capi/kind/<name>-kubeconfig (the
// directory the ISO cache uses), or the temp directory when the user has no
// cache directory. The temp directory is cleared on a reboot and by
// systemd-tmpfiles' age rule, while Docker restarts the kind cluster itself.
func kindKubeconfigPath(name string) (string, error) {
	if cache, err := os.UserCacheDir(); err == nil {
		dir := filepath.Join(cache, "terraform-provider-capi", "kind")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		return filepath.Join(dir, name+"-kubeconfig"), nil
	}
	// No cache directory for this user: the temp directory is the fallback.
	return filepath.Join(os.TempDir(), fmt.Sprintf("kind-%s-kubeconfig", name)), nil
}

// clusterFromName creates a Cluster from a kind cluster name, exporting its
// kubeconfig.
func (b *KindBootstrapper) clusterFromName(name string) (*Cluster, error) {
	provider := kindcluster.NewProvider()

	kubeconfigPath, err := kindKubeconfigPath(name)
	if err != nil {
		return nil, &BootstrapError{ClusterName: name, Operation: "write-kubeconfig", Err: err}
	}

	// Get kubeconfig content using the kind Go library
	kubeconfig, err := provider.KubeConfig(name, false)
	if err != nil {
		return nil, &BootstrapError{
			ClusterName: name,
			Operation:   "get-kubeconfig",
			Err:         fmt.Errorf("getting kubeconfig: %w", err),
		}
	}

	if err := os.WriteFile(kubeconfigPath, []byte(kubeconfig), 0o600); err != nil {
		return nil, &BootstrapError{
			ClusterName: name,
			Operation:   "write-kubeconfig",
			Err:         err,
		}
	}

	return &Cluster{
		Name:           name,
		KubeconfigPath: kubeconfigPath,
	}, nil
}

// generateKindConfig generates a kind cluster configuration with port mappings.
func (b *KindBootstrapper) generateKindConfig(name string, opts BootstrapOptions) (string, error) {
	var buf bytes.Buffer
	buf.WriteString("kind: Cluster\n")
	buf.WriteString("apiVersion: kind.x-k8s.io/v1alpha4\n")
	buf.WriteString("nodes:\n")
	buf.WriteString("- role: control-plane\n")

	if len(opts.ExtraPortMappings) > 0 {
		buf.WriteString("  extraPortMappings:\n")
		for _, pm := range opts.ExtraPortMappings {
			protocol := pm.Protocol
			if protocol == "" {
				protocol = "TCP"
			}
			fmt.Fprintf(&buf, "  - containerPort: %d\n", pm.ContainerPort)
			fmt.Fprintf(&buf, "    hostPort: %d\n", pm.HostPort)
			fmt.Fprintf(&buf, "    protocol: %s\n", protocol)
		}
	}

	return buf.String(), nil
}
