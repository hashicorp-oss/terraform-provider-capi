// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// StackOverrides are a cluster's RFC 7396 merge patches over the templates
// its stack renders, each in the template object's shape ({spec: {template:
// {spec: ...}}}), merged last. MachineTemplate and ConfigTemplate patch the
// placeholder worker class's templates too (the control plane has no config
// template).
type StackOverrides struct {
	ClusterTemplate      map[string]any
	ControlPlaneTemplate map[string]any
	MachineTemplate      map[string]any
	ConfigTemplate       map[string]any
}

// AddressRange is a range of node addresses the stack renders an in-cluster
// IPAM pool for (AddressPoolName), with the prefix and gateway of the node
// network.
type AddressRange struct {
	Start, End string
	Prefix     int64
	Gateway    string
}

// AddressPoolName is the in-cluster pool an address range renders.
func AddressPoolName(cluster string) string { return cluster + "-nodes" }

// StackInputs are what a cluster renders through its stack beyond the
// stack's own settings.
type StackInputs struct {
	Stack     Stack
	Overrides StackOverrides
	// Range, when set, renders an in-cluster pool the stack's machines draw
	// from, in place of the pool the stack names.
	Range *AddressRange
	// NodeNetwork, when set, is recorded on the Cluster
	// (NodeNetworkAnnotation) for the pools to seed their machines with.
	NodeNetwork *NetworkSeed
}

// stackObjecter is a stack that renders objects of its own beside its
// templates (the install Task, the CNI's HelmChartProxy).
type stackObjecter interface {
	Objects(c StackCluster) ([]unstructured.Unstructured, error)
}

// withAddresses is s drawing its machines' addresses from pool.
func withAddresses(s Stack, pool AddressPool) Stack {
	if t, ok := s.(TinkerbellTalosStack); ok {
		t.Addresses = pool
		return t
	}
	return s
}

// rangePool is the pool an address range renders, kind and API version from
// the catalog's in-cluster IPAM provider.
func rangePool(
	c StackCluster,
	r *AddressRange,
	kinds *KindCatalog,
) (*unstructured.Unstructured, error) {
	gvk, err := kinds.Resolve(ProviderKey{Type: ProviderTypeIPAM, Name: "in-cluster"}, "IPPool")
	if err != nil {
		return nil, fmt.Errorf("addresses.range needs the in-cluster IPAM provider: %w", err)
	}
	spec := map[string]any{"addresses": []any{r.Start + "-" + r.End}}
	if r.Prefix != 0 {
		spec["prefix"] = r.Prefix
	}
	if r.Gateway != "" {
		spec["gateway"] = r.Gateway
	}
	pool := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	pool.SetAPIVersion(gvk.GroupVersion().String())
	pool.SetKind(gvk.Kind)
	pool.SetName(AddressPoolName(c.Name))
	pool.SetNamespace(c.Namespace)
	pool.SetLabels(map[string]string{clusterNameLabel: c.Name})
	return pool, nil
}

// stackOf is in's stack, drawing from the range's pool when it has one.
func stackOf(
	c StackCluster,
	in StackInputs,
	kinds *KindCatalog,
) (Stack, *unstructured.Unstructured, error) {
	if in.Stack == nil {
		return nil, nil, fmt.Errorf("cluster %s: no stack", c.Name)
	}
	if in.Range == nil {
		return in.Stack, nil, nil
	}
	pool, err := rangePool(c, in.Range, kinds)
	if err != nil {
		return nil, nil, err
	}
	gvk := pool.GroupVersionKind()
	return withAddresses(in.Stack, AddressPool{
		APIGroup: gvk.Group,
		Kind:     gvk.Kind,
		Name:     pool.GetName(),
	}), pool, nil
}

// StackObjects are the objects a cluster's stack renders beside its
// templates, in apply order: the in-cluster pool of an address range, then
// the stack's own (the install Task, the CNI's HelmChartProxy). A pool the
// configuration names renders nothing.
func StackObjects(
	c StackCluster,
	in StackInputs,
	kinds *KindCatalog,
) ([]unstructured.Unstructured, error) {
	s, pool, err := stackOf(c, in, kinds)
	if err != nil {
		return nil, err
	}
	var out []unstructured.Unstructured
	if pool != nil {
		out = append(out, *pool)
	}
	if o, ok := s.(stackObjecter); ok {
		objs, err := o.Objects(c)
		if err != nil {
			return nil, err
		}
		out = append(out, objs...)
	}
	return out, nil
}

// StackGenerateOptions renders a cluster's stack as generate options: the
// stack's templates with the overrides merged last, the placeholder's
// included, and the node network recorded on the Cluster.
func StackGenerateOptions(
	c StackCluster,
	in StackInputs,
	kinds *KindCatalog,
) (GenerateOptions, error) {
	s, _, err := stackOf(c, in, kinds)
	if err != nil {
		return GenerateOptions{}, err
	}
	opts, err := s.Options(c, kinds)
	if err != nil {
		return GenerateOptions{}, err
	}
	o := in.Overrides
	if opts.Infrastructure.Spec, err = overrideTemplateSpec(
		opts.Infrastructure.Spec, o.ClusterTemplate,
	); err != nil {
		return GenerateOptions{}, fmt.Errorf("overrides.cluster_template: %w", err)
	}
	if opts.ControlPlane.Spec, err = overrideTemplateSpec(
		opts.ControlPlane.Spec, o.ControlPlaneTemplate,
	); err != nil {
		return GenerateOptions{}, fmt.Errorf("overrides.control_plane_template: %w", err)
	}
	if opts.ControlPlane.TemplateSpec, err = overrideTemplateSpec(
		opts.ControlPlane.TemplateSpec, o.MachineTemplate,
	); err != nil {
		return GenerateOptions{}, fmt.Errorf("overrides.machine_template: %w", err)
	}
	if opts.Class != nil {
		for name, w := range opts.Class.Workers {
			if w.MachineSpec, err = overrideTemplateSpec(
				w.MachineSpec,
				o.MachineTemplate,
			); err != nil {
				return GenerateOptions{}, fmt.Errorf("overrides.machine_template: %w", err)
			}
			if w.BootstrapSpec, err = overrideTemplateSpec(
				w.BootstrapSpec, o.ConfigTemplate,
			); err != nil {
				return GenerateOptions{}, fmt.Errorf("overrides.config_template: %w", err)
			}
			opts.Class.Workers[name] = w
		}
	}
	if in.NodeNetwork != nil {
		value, err := NodeNetworkAnnotationValue(*in.NodeNetwork)
		if err != nil {
			return GenerateOptions{}, err
		}
		opts.ClusterAnnotations = map[string]string{NodeNetworkAnnotation: value}
	}
	return opts, nil
}
