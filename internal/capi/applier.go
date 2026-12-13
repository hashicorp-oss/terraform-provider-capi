// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
)

// DynamicApplier applies and deletes Kubernetes manifests using the client-go
// dynamic client with server-side apply. This mirrors the pattern used by the
// hashicorp/kubernetes and kubectl providers instead of shelling out to kubectl.
type DynamicApplier struct {
	fieldManager string
	// clients, when set, serves every client (WithClients).
	clients func(cluster *Cluster, fieldManager string) (*ObjectClient, error)
}

// NewDynamicApplier creates a new DynamicApplier.
func NewDynamicApplier() *DynamicApplier {
	return &DynamicApplier{fieldManager: "terraform-provider-capi"}
}

// NewDynamicApplierWithFieldManager creates a DynamicApplier with a custom field manager name.
func NewDynamicApplierWithFieldManager(fieldManager string) *DynamicApplier {
	return &DynamicApplier{fieldManager: fieldManager}
}

// Apply applies a YAML manifest to the cluster using server-side apply.
// Multi-document YAML manifests are supported; each document is applied
// individually, forcing the applier's ownership of the fields it sets.
func (a *DynamicApplier) Apply(ctx context.Context, cluster *Cluster, manifest []byte) error {
	fail := func(err error) error {
		return &CAPIError{
			Operation: "apply-manifest",
			Cluster:   cluster.Name,
			Err:       fmt.Errorf("%w: %w", ErrManifestApply, err),
		}
	}
	client, err := a.client(cluster)
	if err != nil {
		return fail(err)
	}
	decoder := k8syaml.NewYAMLOrJSONDecoder(bytes.NewReader(manifest), 4096)
	for {
		var obj unstructured.Unstructured
		if err := decoder.Decode(&obj); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fail(fmt.Errorf("parsing manifest: %w", err))
		}
		if obj.Object == nil {
			continue
		}
		if _, err := client.Apply(ctx, &obj, true); err != nil {
			return fail(fmt.Errorf("applying %s/%s: %w", obj.GetKind(), obj.GetName(), err))
		}
	}
	return nil
}

// client is the applier's client on a cluster: NewObjectClient under the
// applier's field manager, or what WithClients serves.
func (a *DynamicApplier) client(cluster *Cluster) (*ObjectClient, error) {
	if a.clients != nil {
		return a.clients(cluster, a.fieldManager)
	}
	return NewObjectClient(cluster, a.fieldManager)
}

// WithClients serves the applier's clients from f instead of
// NewObjectClient: how a test drives the applier on a fake.
func (a *DynamicApplier) WithClients(
	f func(cluster *Cluster, fieldManager string) (*ObjectClient, error),
) *DynamicApplier {
	cp := *a
	cp.clients = f
	return &cp
}

// Delete deletes a CAPI cluster by name and namespace from the management
// cluster, at the core API version the cluster stores. Uses background
// propagation: Cluster API orders its own deletion (machines, then the
// infrastructure cluster), and foreground propagation let the garbage
// collector delete the infrastructure cluster beside the machines, which
// strands CAPD DockerMachines with their finalizers. A cluster
// that does not exist returns ErrClusterNotFound; callers wait for the
// object to disappear with Waiter.WaitForClusterDeleted.
func (a *DynamicApplier) Delete(
	ctx context.Context,
	cluster *Cluster,
	clusterName, namespace string,
) error {
	const op = "delete-cluster"
	clusters, err := a.clusters(ctx, cluster, namespace)
	if err != nil {
		return &CAPIError{
			Operation: op,
			Cluster:   cluster.Name,
			Err:       fmt.Errorf("%w: %w", ErrManifestDelete, err),
		}
	}

	// Delete the CAPI Cluster resource - CAPI controllers will cascade delete all owned resources.
	propagationPolicy := meta_v1.DeletePropagationBackground
	err = clusters.Delete(
		ctx,
		clusterName,
		meta_v1.DeleteOptions{PropagationPolicy: &propagationPolicy},
	)
	if apierrors.IsNotFound(err) {
		return &CAPIError{
			Operation: op,
			Cluster:   cluster.Name,
			Err:       fmt.Errorf("%w: %s/%s", ErrClusterNotFound, namespace, clusterName),
		}
	}
	if err != nil {
		return &CAPIError{
			Operation: op,
			Cluster:   cluster.Name,
			Err:       fmt.Errorf("%w: %w", ErrManifestDelete, err),
		}
	}
	return nil
}

// Get reads the core Cluster object. A cluster that does not exist returns
// ErrClusterNotFound; any other failure (unreachable management cluster,
// CAPI not installed) is reported as is, so a caller never mistakes an
// outage for a deleted cluster.
func (a *DynamicApplier) Get(
	ctx context.Context,
	cluster *Cluster,
	clusterName, namespace string,
) (*unstructured.Unstructured, error) {
	const op = "get-cluster"
	clusters, err := a.clusters(ctx, cluster, namespace)
	if err != nil {
		return nil, &CAPIError{Operation: op, Cluster: cluster.Name, Err: err}
	}
	obj, err := clusters.Get(ctx, clusterName, meta_v1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, &CAPIError{
			Operation: op,
			Cluster:   cluster.Name,
			Err:       fmt.Errorf("%w: %s/%s", ErrClusterNotFound, namespace, clusterName),
		}
	}
	if err != nil {
		return nil, &CAPIError{Operation: op, Cluster: cluster.Name, Err: err}
	}
	return obj, nil
}

// Pause sets spec.paused on the Cluster, so CAPI creates no further Machines
// or Workflows while management is handed over. A cluster that does not
// exist returns ErrClusterNotFound.
func (a *DynamicApplier) Pause(
	ctx context.Context,
	cluster *Cluster,
	clusterName, namespace string,
) error {
	return a.setPaused(ctx, cluster, clusterName, namespace, true)
}

// Unpause clears spec.paused on the Cluster: clusterctl move refuses a
// paused Cluster (it pauses and resumes the Clusters it moves itself). A
// cluster that does not exist returns ErrClusterNotFound.
func (a *DynamicApplier) Unpause(
	ctx context.Context,
	cluster *Cluster,
	clusterName, namespace string,
) error {
	return a.setPaused(ctx, cluster, clusterName, namespace, false)
}

func (a *DynamicApplier) setPaused(
	ctx context.Context,
	cluster *Cluster,
	clusterName, namespace string,
	paused bool,
) error {
	op := "pause-cluster"
	if !paused {
		op = "unpause-cluster"
	}
	clusters, err := a.clusters(ctx, cluster, namespace)
	if err != nil {
		return &CAPIError{Operation: op, Cluster: cluster.Name, Err: err}
	}
	patch := fmt.Appendf(nil, `{"spec":{"paused":%t}}`, paused)
	_, err = clusters.Patch(
		ctx,
		clusterName,
		k8stypes.MergePatchType,
		patch,
		meta_v1.PatchOptions{},
	)
	if apierrors.IsNotFound(err) {
		return &CAPIError{
			Operation: op,
			Cluster:   cluster.Name,
			Err:       fmt.Errorf("%w: %s/%s", ErrClusterNotFound, namespace, clusterName),
		}
	}
	if err != nil {
		return &CAPIError{Operation: op, Cluster: cluster.Name, Err: err}
	}
	return nil
}

// ReadSecret implements SecretReader: the Secret's data, base64-decoded. A
// Secret that does not exist returns ErrClusterNotFound, so a caller can try
// the next candidate name.
func (a *DynamicApplier) ReadSecret(
	ctx context.Context,
	cluster *Cluster,
	namespace, name string,
) (map[string]string, error) {
	secret, err := a.GetSecret(ctx, cluster, namespace, name)
	if err != nil {
		return nil, err
	}
	return secret.Data, nil
}

// Secret is a Secret as read: its type and its data, base64-decoded.
type Secret struct {
	Type string
	Data map[string]string
}

// GetSecret reads a Secret's type and decoded data. A Secret that does not
// exist returns ErrClusterNotFound.
func (a *DynamicApplier) GetSecret(
	ctx context.Context,
	cluster *Cluster,
	namespace, name string,
) (*Secret, error) {
	const op = "read-secret"
	client, err := a.client(cluster)
	if err != nil {
		return nil, &CAPIError{Operation: op, Cluster: cluster.Name, Err: err}
	}
	dynClient := client.dyn
	if namespace == "" {
		namespace = "default"
	}
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	obj, err := dynClient.Resource(gvr).Namespace(namespace).Get(ctx, name, meta_v1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, &CAPIError{
			Operation: op,
			Cluster:   cluster.Name,
			Err:       fmt.Errorf("%w: secret %s/%s", ErrClusterNotFound, namespace, name),
		}
	}
	if err != nil {
		return nil, &CAPIError{Operation: op, Cluster: cluster.Name, Err: err}
	}
	data, _, _ := unstructured.NestedStringMap(obj.Object, "data")
	out := make(map[string]string, len(data))
	for k, v := range data {
		decoded, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return nil, &CAPIError{
				Operation: op,
				Cluster:   cluster.Name,
				Err:       fmt.Errorf("decoding %s/%s key %s: %w", namespace, name, k, err),
			}
		}
		out[k] = string(decoded)
	}
	typ, _, _ := unstructured.NestedString(obj.Object, "type")
	return &Secret{Type: typ, Data: out}, nil
}

// clusters returns the namespaced client for core Cluster objects at the
// version the management cluster stores.
func (a *DynamicApplier) clusters(
	ctx context.Context,
	cluster *Cluster,
	namespace string,
) (dynamic.ResourceInterface, error) {
	client, err := a.client(cluster)
	if err != nil {
		return nil, err
	}
	catalog, err := client.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	coreVersion, err := catalog.CoreVersion()
	if err != nil {
		return nil, err
	}
	if namespace == "" {
		namespace = "default"
	}
	return client.dyn.Resource(clustersGVR(coreVersion)).Namespace(namespace), nil
}
