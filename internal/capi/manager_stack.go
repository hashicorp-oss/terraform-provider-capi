// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// stackHardwareGVK is the Hardware a stack's machines are.
var stackHardwareGVK = schema.FromAPIVersionAndKind(stackHardwareAPIVersion, tinkHardwareKind)

// kindSource is a manifest generator that exposes the kind catalog it
// renders with (CatalogManifestGenerator).
type kindSource interface {
	Kinds(ctx context.Context, mgmt *Cluster) (*KindCatalog, error)
}

// Kinds is the kind catalog of mgmt, as Render resolves it.
func (g *CatalogManifestGenerator) Kinds(ctx context.Context, mgmt *Cluster) (*KindCatalog, error) {
	return g.resolver.Kinds(ctx, mgmt)
}

// kindsOn is cluster's kind catalog, through the generator.
func (m *Manager) kindsOn(ctx context.Context, cluster *Cluster) (*KindCatalog, error) {
	ks, ok := m.generator.(kindSource)
	if !ok {
		return nil, errors.New("the manifest generator resolves no kinds for a stack")
	}
	kinds, err := ks.Kinds(ctx, cluster)
	if err != nil {
		return nil, fmt.Errorf("discovering provider kinds: %w", err)
	}
	return kinds, nil
}

// stackClusterOf is the cluster opts' stack renders for.
func stackClusterOf(opts CreateClusterOptions, namespace string) StackCluster {
	return StackCluster{
		Name:              opts.Name,
		Namespace:         namespace,
		KubernetesVersion: opts.KubernetesVersion,
		Network:           opts.Network,
	}
}

// renderOptions are the generate options of opts: its stack's, resolved
// against mgmt's kinds, or without a stack the options as given.
func (m *Manager) renderOptions(
	ctx context.Context,
	mgmt *Cluster,
	opts CreateClusterOptions,
	namespace string,
) (GenerateOptions, error) {
	if opts.Stack == nil {
		return generateOptions(opts, namespace), nil
	}
	kinds, err := m.kindsOn(ctx, mgmt)
	if err != nil {
		return GenerateOptions{}, err
	}
	g, err := StackGenerateOptions(stackClusterOf(opts, namespace), *opts.Stack, kinds)
	if err != nil {
		return GenerateOptions{}, err
	}
	g.Recorded = opts.Recorded
	g.RecordedKinds = opts.RecordedKinds
	return g, nil
}

// stackObjectManifests renders the objects in's stack renders beside its
// templates (StackObjects) for opts' cluster on cluster, as one manifest;
// nil without a stack.
func (m *Manager) stackObjectManifests(
	ctx context.Context,
	cluster *Cluster,
	opts CreateClusterOptions,
	in *StackInputs,
	namespace string,
) ([][]byte, error) {
	if in == nil {
		return nil, nil
	}
	kinds, err := m.kindsOn(ctx, cluster)
	if err != nil {
		return nil, err
	}
	objs, err := StackObjects(stackClusterOf(opts, namespace), *in, kinds)
	if err != nil {
		return nil, err
	}
	if len(objs) == 0 {
		return nil, nil
	}
	manifest, err := renderManifest(objs)
	if err != nil {
		return nil, err
	}
	return [][]byte{manifest}, nil
}

// machineManifests renders the objects of the machines keep admits (all
// with a nil keep) as one manifest. With live, each Hardware is read on
// cluster first, so only one that does not exist yet carries the seed
// (B2); without, the rendering serves only for the objects' identities.
func (m *Manager) machineManifests(
	ctx context.Context,
	cluster *Cluster,
	opts CreateClusterOptions,
	machines []StackMachine,
	namespace string,
	keep func(string) bool,
	live bool,
) ([][]byte, error) {
	var client *ObjectClient
	var objs []unstructured.Unstructured
	for _, sm := range machines {
		if keep != nil && !keep(sm.Name) {
			continue
		}
		var current *unstructured.Unstructured
		if live {
			if client == nil {
				var err error
				if client, err = m.objects(cluster); err != nil {
					return nil, fmt.Errorf("connecting to %s: %w", cluster.Name, err)
				}
			}
			got, err := client.Get(ctx, stackHardwareGVK, namespace, sm.Name)
			switch {
			case errors.Is(err, ErrObjectNotFound):
			case err != nil:
				return nil, fmt.Errorf("reading Hardware %s/%s: %w", namespace, sm.Name, err)
			default:
				current = got
			}
		}
		rendered, err := MachineObjects(namespace, opts.Name, sm, opts.NodeNetwork, current)
		if err != nil {
			return nil, err
		}
		objs = append(objs, rendered...)
	}
	if len(objs) == 0 {
		return nil, nil
	}
	manifest, err := renderManifest(objs)
	if err != nil {
		return nil, err
	}
	return [][]byte{manifest}, nil
}

// applyCredentials sends the BMC passwords of the machines keep admits (nil:
// every one) to cluster, after their own apply wrote the Secrets
// (ApplyCredentials).
func (m *Manager) applyCredentials(
	ctx context.Context,
	cluster *Cluster,
	machines []StackMachine,
	namespace string,
	keep func(string) bool,
) error {
	var send []StackMachine
	for _, sm := range machines {
		if (keep == nil || keep(sm.Name)) && sm.BMC != nil && sm.BMC.Password != "" {
			send = append(send, sm)
		}
	}
	if len(send) == 0 {
		return nil
	}
	client, err := m.objects(cluster)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", cluster.Name, err)
	}
	return ApplyCredentials(ctx, client, namespace, send)
}

// seedFirst admits only the seed machine while a pivot has not moved
// management (nil: every machine).
func seedFirst(opts CreateClusterOptions, pivot bool) func(string) bool {
	if !pivot || opts.SeedMachine == "" {
		return nil
	}
	return func(name string) bool { return name == opts.SeedMachine }
}

// RenderObjects renders every object an apply of opts writes on the
// management cluster, without applying anything: the stack's objects, the
// control plane's machines (each Hardware read first, as the apply does)
// and the cluster's objects (RenderCluster). What a plan compares with the
// live objects to say what it cannot show (ObjectChanges).
func (m *Manager) RenderObjects(
	ctx context.Context,
	opts CreateClusterOptions,
) ([]unstructured.Unstructured, error) {
	namespace := opts.Namespace
	if namespace == "" {
		namespace = "default"
	}
	mgmt := &Cluster{Name: "management", KubeconfigPath: opts.ManagementKubeconfig}
	stack, err := m.stackObjectManifests(ctx, mgmt, opts, opts.Stack, namespace)
	if err != nil {
		return nil, fmt.Errorf("rendering the stack's objects: %w", err)
	}
	machines, err := m.machineManifests(ctx, mgmt, opts, opts.Machines, namespace, nil, true)
	if err != nil {
		return nil, fmt.Errorf("rendering the control plane's machines: %w", err)
	}
	var out []unstructured.Unstructured
	for _, manifest := range append(stack, machines...) {
		objs, err := DecodeDocuments(manifest)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			out = append(out, *o)
		}
	}
	cluster, err := m.RenderCluster(ctx, opts)
	if err != nil {
		return nil, err
	}
	for _, o := range cluster {
		out = append(out, *o)
	}
	return append(out, CredentialsSecrets(namespace, opts.Machines)...), nil
}
