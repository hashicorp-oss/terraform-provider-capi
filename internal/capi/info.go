// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	addonsv1 "sigs.k8s.io/cluster-api/api/addons/v1beta2"
	controlplanev1 "sigs.k8s.io/cluster-api/api/controlplane/kubeadm/v1beta2"
	clusterv1beta1 "sigs.k8s.io/cluster-api/api/core/v1beta1" //nolint:staticcheck // a legacy-contract tree still carries v1beta1 objects
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	clusterctlclient "sigs.k8s.io/cluster-api/cmd/clusterctl/client"
	"sigs.k8s.io/cluster-api/cmd/clusterctl/client/tree"
)

// ClusterctlInfoRetriever retrieves cluster information using the clusterctl client library.
type ClusterctlInfoRetriever struct {
	configPath string
}

// NewClusterctlInfoRetriever creates a new info retriever. An empty configPath
// lets clusterctl fall back to its own default config file resolution.
func NewClusterctlInfoRetriever(configPath string) *ClusterctlInfoRetriever {
	return &ClusterctlInfoRetriever{configPath: configPath}
}

// GetKubeconfig retrieves the kubeconfig for a workload cluster.
func (r *ClusterctlInfoRetriever) GetKubeconfig(
	ctx context.Context,
	mgmtCluster *Cluster,
	clusterName, namespace string,
) (string, error) {
	client, err := clusterctlclient.New(ctx, r.configPath)
	if err != nil {
		return "", &CAPIError{
			Operation: "get-kubeconfig",
			Cluster:   clusterName,
			Err:       fmt.Errorf("%w: creating clusterctl client: %v", ErrKubeconfig, err),
		}
	}

	opts := clusterctlclient.GetKubeconfigOptions{
		Kubeconfig: clusterctlclient.Kubeconfig{
			Path: mgmtCluster.KubeconfigPath,
		},
		Namespace:           namespace,
		WorkloadClusterName: clusterName,
	}

	kubeconfig, err := client.GetKubeconfig(ctx, opts)
	if err != nil {
		return "", &CAPIError{
			Operation: "get-kubeconfig",
			Cluster:   clusterName,
			Err:       fmt.Errorf("%w: %v", ErrKubeconfig, err),
		}
	}

	return kubeconfig, nil
}

// Describe returns a human-readable description of the cluster's status:
// clusterctl's object tree, discovered through the connection's shared
// controller-runtime client rather than a clusterctl client, which would
// read the Cluster CRD again for its contract check on every refresh.
func (r *ClusterctlInfoRetriever) Describe(
	ctx context.Context,
	mgmtCluster *Cluster,
	clusterName, namespace string,
) (string, error) {
	client, err := DefaultClientCache.Controller(mgmtCluster, describeScheme)
	if err != nil {
		return "", &CAPIError{
			Operation: "describe",
			Cluster:   clusterName,
			Err:       fmt.Errorf("creating client: %w", err),
		}
	}
	if namespace == "" {
		namespace = "default"
	}

	// The v1beta2 object tree: Available/Ready conditions, machines grouped
	// by state, templates and MachineSets left out, as `clusterctl describe
	// cluster` shows by default.
	tree, err := tree.Discovery(ctx, client, namespace, clusterName, tree.DiscoverOptions{
		Grouping: true,
	})
	if err != nil {
		return "", &CAPIError{
			Operation: "describe",
			Cluster:   clusterName,
			Err:       fmt.Errorf("describing cluster: %w", err),
		}
	}

	if tree == nil || tree.GetRoot() == nil {
		return "", &CAPIError{
			Operation: "describe",
			Cluster:   clusterName,
			Err:       fmt.Errorf("cluster description is empty"),
		}
	}

	return RenderObjectTree(tree), nil
}

// describeScheme is what the object tree is discovered with: the kinds
// clusterctl's own scheme registers that a tree can hold (core, addons and
// the kubeadm control plane as typed objects; providers' objects are read
// unstructured).
var describeScheme = func() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = apiextensionsv1.AddToScheme(s)
	_ = clusterv1beta1.AddToScheme(s)
	_ = clusterv1.AddToScheme(s)
	_ = controlplanev1.AddToScheme(s)
	_ = addonsv1.AddToScheme(s)
	return s
}()

// WriteKubeconfig retrieves the workload cluster kubeconfig and writes it to disk.
func (r *ClusterctlInfoRetriever) WriteKubeconfig(
	ctx context.Context,
	mgmtCluster *Cluster,
	clusterName, namespace, outputPath string,
) error {
	kubeconfig, err := r.GetKubeconfig(ctx, mgmtCluster, clusterName, namespace)
	if err != nil {
		return err
	}

	// Ensure the directory exists
	dir := filepath.Dir(outputPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating kubeconfig directory: %w", err)
	}

	if err := os.WriteFile(outputPath, []byte(kubeconfig), 0o600); err != nil {
		return fmt.Errorf("writing kubeconfig to %s: %w", outputPath, err)
	}

	return nil
}
