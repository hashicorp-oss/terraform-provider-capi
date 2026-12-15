// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// PoolTemplateOverrides are a pool's RFC 7396 merge patches over its two
// templates, each in the shape of the template object ({spec: {template:
// {spec: ...}}}); they merge last.
type PoolTemplateOverrides struct {
	Machine map[string]any
	Config  map[string]any
}

// PoolClass is what a pool renders on the cluster's ClusterClass: its worker
// class entry and the two templates the entry names, and the templates by
// role as rendered (name and spec hash).
type PoolClass struct {
	Entry     map[string]any
	Templates []unstructured.Unstructured
	Used      map[string]RecordedTemplate
}

// RenderPoolClass renders a pool's worker class the way the stack renders
// its class: the stack's options with this pool's class as the one worker,
// through the generator, so the templates and the entry are what a class
// rendering every pool would carry. recorded keeps template names a spec
// still hashes the same (RecordedFromClassEntry).
func RenderPoolClass(
	ctx context.Context,
	kinds *KindCatalog,
	s Stack,
	c StackCluster,
	p PoolSpec,
	recorded map[string]RecordedTemplate,
	overrides PoolTemplateOverrides,
) (PoolClass, error) {
	opts, err := s.Options(c, kinds)
	if err != nil {
		return PoolClass{}, err
	}
	w, err := s.WorkerClass(c, p)
	if err != nil {
		return PoolClass{}, err
	}
	if w.MachineSpec, err = overrideTemplateSpec(w.MachineSpec, overrides.Machine); err != nil {
		return PoolClass{}, fmt.Errorf("overrides.machine_template: %w", err)
	}
	if w.BootstrapSpec, err = overrideTemplateSpec(w.BootstrapSpec, overrides.Config); err != nil {
		return PoolClass{}, fmt.Errorf("overrides.config_template: %w", err)
	}
	opts.Class.Workers = map[string]WorkerClassSpec{p.Class: w}
	opts.Recorded = recorded
	out, err := NewManifestGenerator(staticKinds{kinds}).Render(ctx, &Cluster{Name: c.Name}, opts)
	if err != nil {
		return PoolClass{}, err
	}
	objs, err := DecodeDocuments(out.Manifest)
	if err != nil {
		return PoolClass{}, err
	}
	pc := PoolClass{Used: map[string]RecordedTemplate{}}
	machine, bootstrap := RoleWorkerMachine(p.Class), RoleWorkerBootstrap(p.Class)
	for _, role := range []string{machine, bootstrap} {
		used := out.Templates[role]
		pc.Used[role] = used
		for _, o := range objs {
			if o.GetKind() == used.Kind && o.GetName() == used.Name {
				pc.Templates = append(pc.Templates, *o)
			}
		}
	}
	for _, o := range objs {
		if o.GetKind() != "ClusterClass" {
			continue
		}
		mds, _, _ := unstructured.NestedSlice(o.Object, "spec", "workers", "machineDeployments")
		for _, md := range mds {
			if m, ok := md.(map[string]any); ok && m["class"] == p.Class {
				pc.Entry = m
			}
		}
	}
	if pc.Entry == nil || len(pc.Templates) != 2 {
		return PoolClass{}, fmt.Errorf(
			"worker class %s: the class rendered no entry for it",
			p.Class,
		)
	}
	return pc, nil
}

// overrideTemplateSpec merges an override in the template object's shape
// over the template spec it wraps.
func overrideTemplateSpec(spec, override map[string]any) (map[string]any, error) {
	if len(override) == 0 {
		return spec, nil
	}
	for k := range override {
		if k != "spec" {
			return nil, fmt.Errorf("only spec can be overridden, not %s", k)
		}
	}
	patch, ok := override["spec"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("spec is not an object")
	}
	wrapped := BuildSpec(
		map[string]any{"template": map[string]any{"spec": spec}},
		patch,
	)
	out, _, _ := unstructured.NestedMap(wrapped, "template", "spec")
	return out, nil
}

// RecordedFromClassEntry records the template names a live ClusterClass's
// worker class entry names, each with the hash this generator gives the
// live template's spec, as the record RenderPoolClass keeps names by: a
// pool that renders the spec a live template carries keeps its name,
// whatever generator chose it. live are the templates the entry names, as
// read; one not given is not recorded.
func RecordedFromClassEntry(
	class *unstructured.Unstructured,
	className string,
	live []*unstructured.Unstructured,
) (map[string]RecordedTemplate, error) {
	if class == nil {
		return nil, nil
	}
	mds, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	for _, md := range mds {
		m, ok := md.(map[string]any)
		if !ok || m["class"] != className {
			continue
		}
		out := map[string]RecordedTemplate{}
		for role, field := range map[string]string{
			RoleWorkerMachine(className):   "infrastructure",
			RoleWorkerBootstrap(className): "bootstrap",
		} {
			name, _, _ := unstructured.NestedString(m, field, "templateRef", "name")
			kind, _, _ := unstructured.NestedString(m, field, "templateRef", "kind")
			for _, t := range live {
				if t == nil || t.GetName() != name || t.GetKind() != kind {
					continue
				}
				spec, _, _ := unstructured.NestedMap(t.Object, "spec")
				h, err := specHash(spec)
				if err != nil {
					return nil, fmt.Errorf("hashing %s %s: %w", kind, name, err)
				}
				out[role] = RecordedTemplate{
					Name: name, Hash: h, APIVersion: t.GetAPIVersion(), Kind: kind,
				}
			}
		}
		return out, nil
	}
	return nil, nil
}

// RenderPlaceholderClass renders s's placeholder worker class for c the way
// RenderPoolClass renders a pool's: what the last pool's delete leaves on the
// class in its place.
func RenderPlaceholderClass(
	ctx context.Context,
	kinds *KindCatalog,
	s Stack,
	c StackCluster,
) (PoolClass, error) {
	return RenderPoolClass(ctx, kinds, s, c, placeholderPool(), nil, PoolTemplateOverrides{})
}

// ClassEntryTemplateRefs are the template references of a live worker class
// entry (infrastructure, then bootstrap); nil when the class has no entry.
func ClassEntryTemplateRefs(class *unstructured.Unstructured, className string) []map[string]any {
	if class == nil {
		return nil
	}
	mds, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	for _, md := range mds {
		m, ok := md.(map[string]any)
		if !ok || m["class"] != className {
			continue
		}
		var refs []map[string]any
		for _, field := range []string{"infrastructure", "bootstrap"} {
			if ref, ok, _ := unstructured.NestedMap(m, field, "templateRef"); ok {
				refs = append(refs, ref)
			}
		}
		return refs
	}
	return nil
}
