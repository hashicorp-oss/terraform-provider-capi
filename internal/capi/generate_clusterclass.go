// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"errors"
	"fmt"
	"sort"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// clusterClass generates the cluster's ClusterClass from its own specs: the
// infrastructure ClusterTemplate, the ControlPlaneTemplate, the control
// plane's machine template, a machine template and a bootstrap config
// template per worker class (all hash-named, or under their recorded
// names), the ClusterClass, and a Cluster whose spec.topology instantiates
// it. Node groups are not part of it: they are topology entries
// capi_machine_deployment applies under its own field manager.
func (b *manifestBuilder) clusterClass() ([]unstructured.Unstructured, error) {
	name := b.opts.ClusterName
	class := b.opts.Class
	if b.coreRefShape() != RefShapeContract {
		return nil, fmt.Errorf(
			"generating cluster %s: ClusterClass generation needs the v1beta2 core contract, but the management cluster stores %s",
			name,
			b.coreVersion,
		)
	}
	if b.opts.KubernetesVersion == "" {
		return nil, fmt.Errorf(
			"generating cluster %s: kubernetes_version is required with a class (Cluster.spec.topology.version)",
			name,
		)
	}
	if b.opts.ControlPlane.TemplateSpec == nil {
		return nil, fmt.Errorf(
			"generating cluster %s: control_plane.machine_spec is required with a class",
			name,
		)
	}

	core := ProviderKey{ProviderTypeCore, "cluster-api"}
	clusterGVK, err := b.catalog.Resolve(core, "Cluster")
	if err != nil {
		return nil, err
	}
	classGVK, err := b.catalog.Resolve(core, "ClusterClass")
	if err != nil {
		return nil, err
	}
	infraCTGVK, err := b.resolveKind(
		KindRoleInfrastructure,
		"infrastructure.kind",
		b.infra.key(),
		"ClusterTemplate",
		b.opts.Infrastructure.Kind,
	)
	if err != nil {
		return nil, err
	}
	infraMTGVK, err := b.resolveKind(
		RoleControlPlaneMachine,
		"infrastructure.kind",
		b.infra.key(),
		"MachineTemplate",
		b.opts.Infrastructure.Kind,
	)
	if err != nil {
		return nil, err
	}
	cpTGVK, err := b.resolveKind(
		KindRoleControlPlane,
		"control_plane.kind",
		b.cp.key(),
		"ControlPlaneTemplate",
		b.opts.ControlPlane.Kind,
	)
	if err != nil {
		return nil, err
	}
	bootTGVK, err := b.resolveKind(
		KindRoleBootstrap,
		"class.bootstrap.kind",
		b.bootstrap.key(),
		"ConfigTemplate",
		class.BootstrapKind,
	)
	if len(class.Workers) > 0 && err != nil {
		if errors.Is(err, ErrKindNotFound) {
			return nil, fmt.Errorf(
				"generating cluster %s: bootstrap provider %s serves no ConfigTemplate kind: set class.bootstrap.provider: %w",
				name,
				b.bootstrap.Name,
				err,
			)
		}
		return nil, err
	}

	cpName := name + "-control-plane"
	className := class.Name
	if className == "" {
		className = name
	}

	infraCT, err := b.templateObject(
		infraCTGVK,
		name,
		buildSpec(
			buildSpec(providerDefaults(b.infra.key()), b.infra.ResourceConfig),
			b.opts.Infrastructure.Spec,
		),
		RoleClusterTemplate,
	)
	if err != nil {
		return nil, err
	}
	cpT, err := b.templateObject(
		cpTGVK,
		cpName,
		buildSpec(
			buildSpec(providerDefaults(b.cp.key()), b.cp.ResourceConfig),
			b.opts.ControlPlane.Spec,
		),
		RoleControlPlaneTemplate,
	)
	if err != nil {
		return nil, err
	}
	cpMT, err := b.templateObject(
		infraMTGVK,
		cpName,
		b.opts.ControlPlane.TemplateSpec,
		RoleControlPlaneMachine,
	)
	if err != nil {
		return nil, err
	}
	objs := []unstructured.Unstructured{infraCT, cpT, cpMT}

	names := make([]string, 0, len(class.Workers))
	for w := range class.Workers {
		names = append(names, w)
	}
	sort.Strings(names)
	var workers []any
	for _, w := range names {
		spec := class.Workers[w]
		mt, err := b.templateObject(infraMTGVK, name+"-"+w, spec.MachineSpec, RoleWorkerMachine(w))
		if err != nil {
			return nil, err
		}
		bt, err := b.templateObject(
			bootTGVK,
			name+"-"+w,
			buildSpec(
				buildSpec(providerDefaults(b.bootstrap.key()), b.bootstrap.ResourceConfig),
				spec.BootstrapSpec,
			),
			RoleWorkerBootstrap(w),
		)
		if err != nil {
			return nil, err
		}
		objs = append(objs, mt, bt)
		entry := map[string]any{
			"class":          w,
			"infrastructure": map[string]any{"templateRef": templateRefOf(mt)},
			"bootstrap":      map[string]any{"templateRef": templateRefOf(bt)},
		}
		if spec.FailureDomain != "" {
			entry["failureDomain"] = spec.FailureDomain
		}
		if md := metadataOf(spec.Labels, spec.Annotations); md != nil {
			entry["metadata"] = md
		}
		if spec.Deletion != nil {
			entry["deletion"] = spec.Deletion
		}
		if spec.HealthCheck != nil {
			entry["healthCheck"] = spec.HealthCheck
		}
		workers = append(workers, entry)
	}

	classSpec := map[string]any{
		"infrastructure": map[string]any{"templateRef": templateRefOf(infraCT)},
		"controlPlane": map[string]any{
			"templateRef":           templateRefOf(cpT),
			"machineInfrastructure": map[string]any{"templateRef": templateRefOf(cpMT)},
		},
	}
	controlPlane, _ := classSpec["controlPlane"].(map[string]any)
	if class.ControlPlaneDeletion != nil {
		controlPlane["deletion"] = class.ControlPlaneDeletion
	}
	if class.ControlPlaneHealthCheck != nil {
		controlPlane["healthCheck"] = class.ControlPlaneHealthCheck
	}
	if len(workers) > 0 {
		classSpec["workers"] = map[string]any{"machineDeployments": workers}
	}
	if class.Variables != nil {
		classSpec["variables"] = class.Variables
	}
	if class.Patches != nil {
		classSpec["patches"] = class.Patches
	}
	cc := b.newObject(classGVK, className)
	cc.Object["spec"] = classSpec

	topology := map[string]any{
		"classRef": map[string]any{"name": className},
		"version":  b.opts.KubernetesVersion,
	}
	if b.opts.ControlPlane.Replicas != nil {
		topology["controlPlane"] = map[string]any{"replicas": *b.opts.ControlPlane.Replicas}
	}
	if len(b.opts.Variables) > 0 {
		keys := make([]string, 0, len(b.opts.Variables))
		for k := range b.opts.Variables {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		vars := make([]any, 0, len(keys))
		for _, k := range keys {
			vars = append(vars, map[string]any{"name": k, "value": b.opts.Variables[k]})
		}
		topology["variables"] = vars
	}
	cluster := b.newObject(clusterGVK, name)
	if len(b.opts.ClusterAnnotations) > 0 {
		cluster.SetAnnotations(b.opts.ClusterAnnotations)
	}
	clusterSpec := b.clusterNetworkSpec()
	clusterSpec["topology"] = topology
	cluster.Object["spec"] = clusterSpec

	return append(objs, cc, cluster), nil
}

// templateRefOf is a v1beta2 templateRef to a rendered template.
func templateRefOf(obj unstructured.Unstructured) map[string]any {
	return map[string]any{
		"apiVersion": obj.GetAPIVersion(),
		"kind":       obj.GetKind(),
		"name":       obj.GetName(),
	}
}

// metadataOf is a {labels, annotations} block, nil when both are empty.
func metadataOf(labels, annotations map[string]string) map[string]any {
	if len(labels) == 0 && len(annotations) == 0 {
		return nil
	}
	md := map[string]any{}
	if len(labels) > 0 {
		l := map[string]any{}
		for k, v := range labels {
			l[k] = v
		}
		md["labels"] = l
	}
	if len(annotations) > 0 {
		a := map[string]any{}
		for k, v := range annotations {
			a[k] = v
		}
		md["annotations"] = a
	}
	return md
}
