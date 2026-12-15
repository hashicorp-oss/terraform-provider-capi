// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// classTemplatePath is where a ClusterClass references one template.
type classTemplatePath struct {
	role   string
	where  string
	worker string   // worker class name; path is then within its entry
	path   []string // from the object root, or from the worker entry
}

// classTemplatePaths are a v1beta2 ClusterClass's template references.
func classTemplatePaths(cc *unstructured.Unstructured) []classTemplatePath {
	out := []classTemplatePath{
		{
			role:  RoleClusterTemplate,
			where: "spec.infrastructure",
			path:  []string{"spec", "infrastructure", "templateRef"},
		},
		{
			role:  RoleControlPlaneTemplate,
			where: "spec.controlPlane",
			path:  []string{"spec", "controlPlane", "templateRef"},
		},
		{
			role:  RoleControlPlaneMachine,
			where: "spec.controlPlane.machineInfrastructure",
			path:  []string{"spec", "controlPlane", "machineInfrastructure", "templateRef"},
		},
	}
	for _, w := range workerEntries(cc) {
		name, _, _ := unstructured.NestedString(w, "class")
		out = append(
			out,
			classTemplatePath{
				role:   RoleWorkerMachine(name),
				where:  "worker " + name + " infrastructure",
				worker: name,
				path:   []string{"infrastructure", "templateRef"},
			},
			classTemplatePath{
				role:   RoleWorkerBootstrap(name),
				where:  "worker " + name + " bootstrap",
				worker: name,
				path:   []string{"bootstrap", "templateRef"},
			},
		)
	}
	return out
}

// workerEntries are a ClusterClass's machine-deployment classes.
func workerEntries(cc *unstructured.Unstructured) []map[string]any {
	list, _, _ := unstructured.NestedSlice(cc.Object, "spec", "workers", "machineDeployments")
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// workerRef reads a reference inside one worker class's entry.
func workerRef(cc *unstructured.Unstructured, class string, path ...string) *liveRef {
	for _, w := range workerEntries(cc) {
		if name, _, _ := unstructured.NestedString(w, "class"); name == class {
			return readRef(w, path...)
		}
	}
	return nil
}

// hasWorkerEntry reports whether cc has the worker class entry class.
func hasWorkerEntry(cc *unstructured.Unstructured, class string) bool {
	return slices.ContainsFunc(workerEntries(cc), func(w map[string]any) bool {
		name, _, _ := unstructured.NestedString(w, "class")
		return name == class
	})
}

// readClass reads the ClusterClass a topology Cluster instantiates and every
// template it references. Only the v1beta2 shape (templateRef) is read.
func (l *LiveCluster) readClass(ctx context.Context, client *ObjectClient, core string) error {
	ref := liveClass(l.Cluster)
	gvk := schema.GroupVersionKind{Group: clusterAPIGroup, Version: core, Kind: "ClusterClass"}
	cc, err := client.Get(ctx, gvk, ref.Namespace, ref.Name)
	if err != nil {
		return fmt.Errorf("reading ClusterClass %s/%s: %w", ref.Namespace, ref.Name, err)
	}
	if _, legacy, _ := unstructured.NestedMap(cc.Object, "spec", "infrastructure", "ref"); legacy {
		return fmt.Errorf(
			"ClusterClass %s/%s has the legacy (v1beta1) shape; capi_cluster adopts v1beta2 classes only",
			ref.Namespace,
			ref.Name,
		)
	}
	l.Class = cc
	l.Templates = map[string]*unstructured.Unstructured{}
	for _, p := range classTemplatePaths(cc) {
		r := readRef(cc.Object, p.path...)
		if p.worker != "" {
			r = workerRef(cc, p.worker, p.path...)
		}
		if r == nil {
			return fmt.Errorf(
				"ClusterClass %s/%s: %s has no templateRef",
				ref.Namespace,
				ref.Name,
				p.where,
			)
		}
		_, tgvk, err := l.catalog.ProviderOf(r.GroupKind)
		if err != nil {
			return fmt.Errorf("ClusterClass %s/%s %s: %w", ref.Namespace, ref.Name, p.where, err)
		}
		tmpl, err := client.Get(ctx, tgvk, cc.GetNamespace(), r.Name)
		if err != nil {
			return fmt.Errorf("ClusterClass %s/%s %s: %w", ref.Namespace, ref.Name, p.where, err)
		}
		l.Templates[p.role] = tmpl
	}
	return nil
}

// templateSpecOf is a template's spec.template.spec ({} when empty).
func templateSpecOf(t *unstructured.Unstructured) map[string]any {
	spec, _, _ := unstructured.NestedMap(t.Object, "spec", "template", "spec")
	if spec == nil {
		spec = map[string]any{}
	}
	return spec
}

// classInputs fills in the inputs a topology cluster's ClusterClass
// states, and checks that capi_cluster would render every template back to
// the very spec it has (otherwise adopting it would roll machines).
func (l *LiveCluster) classInputs(in *ClusterInputs) error {
	cc, cluster := l.Class, l.Cluster
	what := fmt.Sprintf("ClusterClass %s/%s", cc.GetNamespace(), cc.GetName())
	if cc.GetNamespace() != cluster.GetNamespace() {
		return fmt.Errorf(
			"%s is in another namespace than Cluster %s; capi_cluster generates its class next to it",
			what,
			cluster.GetName(),
		)
	}
	if err := unexpressibleClassFields(cc); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	providerOf := func(role string, want ProviderType) (string, error) {
		t := l.Templates[role]
		key, _, err := l.catalog.ProviderOf(t.GroupVersionKind().GroupKind())
		if err != nil {
			return "", err
		}
		if key.Type != want {
			return "", fmt.Errorf(
				"%s: %s %s belongs to %s provider %s, not a %s provider",
				what,
				t.GetKind(),
				t.GetName(),
				key.Type,
				key.Name,
				want,
			)
		}
		return key.Name, nil
	}
	var err error
	if in.Infrastructure, err = providerOf(
		RoleClusterTemplate,
		ProviderTypeInfrastructure,
	); err != nil {
		return err
	}
	if in.ControlPlane, err = providerOf(
		RoleControlPlaneTemplate,
		ProviderTypeControlPlane,
	); err != nil {
		return err
	}
	if p, err := providerOf(RoleControlPlaneMachine, ProviderTypeInfrastructure); err != nil {
		return err
	} else if p != in.Infrastructure {
		return fmt.Errorf(
			"%s: the control plane's machines are on infrastructure provider %s, the cluster on %s",
			what,
			p,
			in.Infrastructure,
		)
	}
	in.InfrastructureSpec = templateSpecOf(l.Templates[RoleClusterTemplate])
	in.ControlPlaneSpec = templateSpecOf(l.Templates[RoleControlPlaneTemplate])
	in.MachineSpec = templateSpecOf(l.Templates[RoleControlPlaneMachine])

	spec := &ClassSpec{Workers: map[string]WorkerClassSpec{}}
	if cc.GetName() != cluster.GetName() {
		spec.Name = cc.GetName()
	}
	spec.ControlPlaneDeletion, _, _ = unstructured.NestedMap(
		cc.Object,
		"spec",
		"controlPlane",
		"deletion",
	)
	spec.ControlPlaneHealthCheck, _, _ = unstructured.NestedMap(
		cc.Object,
		"spec",
		"controlPlane",
		"healthCheck",
	)
	spec.Variables, _, _ = unstructured.NestedSlice(cc.Object, "spec", "variables")
	spec.Patches, _, _ = unstructured.NestedSlice(cc.Object, "spec", "patches")
	bootstrap := ""
	for _, w := range workerEntries(cc) {
		name, _, _ := unstructured.NestedString(w, "class")
		if p, err := providerOf(RoleWorkerMachine(name), ProviderTypeInfrastructure); err != nil {
			return err
		} else if p != in.Infrastructure {
			return fmt.Errorf(
				"%s: worker class %s is on infrastructure provider %s, the cluster on %s",
				what,
				name,
				p,
				in.Infrastructure,
			)
		}
		b, err := providerOf(RoleWorkerBootstrap(name), ProviderTypeBootstrap)
		if err != nil {
			return err
		}
		if bootstrap != "" && b != bootstrap {
			return fmt.Errorf(
				"%s: worker classes use two bootstrap providers (%s, %s)",
				what,
				bootstrap,
				b,
			)
		}
		bootstrap = b
		worker := WorkerClassSpec{
			MachineSpec:   templateSpecOf(l.Templates[RoleWorkerMachine(name)]),
			BootstrapSpec: templateSpecOf(l.Templates[RoleWorkerBootstrap(name)]),
		}
		worker.Deletion, _, _ = unstructured.NestedMap(w, "deletion")
		worker.HealthCheck, _, _ = unstructured.NestedMap(w, "healthCheck")
		worker.FailureDomain, _, _ = unstructured.NestedString(w, "failureDomain")
		worker.Labels, _, _ = unstructured.NestedStringMap(w, "metadata", "labels")
		worker.Annotations, _, _ = unstructured.NestedStringMap(w, "metadata", "annotations")
		spec.Workers[name] = worker
	}
	if bootstrap != "" && bootstrap != in.ControlPlane {
		spec.BootstrapProvider = bootstrap
	}
	if len(spec.Workers) == 0 {
		spec.Workers = nil
	}
	in.ClassSpec = spec

	if vars, ok, _ := unstructured.NestedSlice(
		cluster.Object,
		"spec",
		"topology",
		"variables",
	); ok {
		in.TopologyVariables = map[string]any{}
		for _, v := range vars {
			m, _ := v.(map[string]any)
			if name, _ := m["name"].(string); name != "" {
				in.TopologyVariables[name] = m["value"]
			}
		}
	}
	return l.recordTemplates(in)
}

// recordTemplates renders the cluster from in and compares every template
// with the live one of its role: equal specs record the live name with the
// generator's hash; a difference refuses the import.
func (l *LiveCluster) recordTemplates(in *ClusterInputs) error {
	opts := GenerateOptions{
		ClusterName:       l.Cluster.GetName(),
		Namespace:         l.Cluster.GetNamespace(),
		KubernetesVersion: in.KubernetesVersion,
		Network:           in.Network,
		Infrastructure: InfrastructureSpec{
			Provider: in.Infrastructure,
			Spec:     in.InfrastructureSpec,
		},
		ControlPlane: ControlPlaneSpec{
			Provider:     in.ControlPlane,
			Replicas:     in.ControlPlaneReplicas,
			TemplateSpec: in.MachineSpec,
			Spec:         in.ControlPlaneSpec,
		},
		Class:     in.ClassSpec,
		Variables: in.TopologyVariables,
	}
	out, err := NewManifestGenerator(
		staticKinds{l.catalog},
	).Render(context.Background(), &Cluster{}, opts)
	if err != nil {
		return fmt.Errorf("rendering the imported class: %w", err)
	}
	objs, err := DecodeDocuments(out.Manifest)
	if err != nil {
		return err
	}
	byName := map[string]*unstructured.Unstructured{}
	for _, o := range objs {
		byName[o.GetKind()+"/"+o.GetName()] = o
	}
	in.Recorded = map[string]RecordedTemplate{}
	in.Kinds = map[string]string{
		KindRoleInfrastructure: l.Templates[RoleClusterTemplate].GetKind(),
		KindRoleControlPlane:   l.Templates[RoleControlPlaneTemplate].GetKind(),
	}
	if k := out.Kinds[KindRoleBootstrap]; k != "" {
		in.Kinds[KindRoleBootstrap] = k
	}
	var problems []string
	roles := make([]string, 0, len(l.Templates))
	for role := range l.Templates {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	for _, role := range roles {
		live := l.Templates[role]
		rec, ok := out.Templates[role]
		rendered := byName[rec.Kind+"/"+rec.Name]
		if !ok || rendered == nil {
			problems = append(
				problems,
				fmt.Sprintf(
					"%s %s: no template of its role is rendered",
					live.GetKind(),
					live.GetName(),
				),
			)
			continue
		}
		if p := templateDiffers(live, rendered); p != "" {
			problems = append(problems, p)
			continue
		}
		in.Recorded[role] = RecordedTemplate{
			Name:       live.GetName(),
			Hash:       rec.Hash,
			APIVersion: live.GetAPIVersion(),
			Kind:       live.GetKind(),
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// differingKeys lists the top-level keys whose values differ, compared as
// JSON would encode them.
func differingKeys(a, b map[string]any) []string {
	norm := func(m map[string]any) map[string]any {
		raw, _ := json.Marshal(m)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return out
	}
	na, nb := norm(a), norm(b)
	seen := map[string]bool{}
	var out []string
	for _, m := range []map[string]any{na, nb} {
		for k := range m {
			if seen[k] {
				continue
			}
			seen[k] = true
			if !reflect.DeepEqual(na[k], nb[k]) {
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}

// staticKinds resolves kinds from a catalog already read.
type staticKinds struct{ catalog *KindCatalog }

func (s staticKinds) Kinds(context.Context, *Cluster) (*KindCatalog, error) {
	return s.catalog, nil
}

// The ClusterClass fields capi_cluster's class block expresses; any other is
// refused at import rather than silently dropped.
var (
	classSpecFields = map[string]bool{
		"infrastructure": true,
		"controlPlane":   true,
		"workers":        true,
		"variables":      true,
		"patches":        true,
	}
	classControlPlaneFields = map[string]bool{
		"templateRef": true, "machineInfrastructure": true, "deletion": true, "healthCheck": true,
	}
	classWorkersFields = map[string]bool{"machineDeployments": true}
	classWorkerFields  = map[string]bool{
		"class": true, "infrastructure": true, "bootstrap": true, "failureDomain": true,
		"metadata": true, "deletion": true, "healthCheck": true,
	}
)

// unexpressibleClassFields names the ClusterClass fields the class block
// cannot express.
func unexpressibleClassFields(cc *unstructured.Unstructured) error {
	var found []string
	check := func(m map[string]any, allowed map[string]bool, prefix string) {
		for k := range m {
			if !allowed[k] {
				found = append(found, prefix+k)
			}
		}
	}
	spec, _, _ := unstructured.NestedMap(cc.Object, "spec")
	check(spec, classSpecFields, "spec.")
	cp, _, _ := unstructured.NestedMap(cc.Object, "spec", "controlPlane")
	check(cp, classControlPlaneFields, "spec.controlPlane.")
	workers, _, _ := unstructured.NestedMap(cc.Object, "spec", "workers")
	check(workers, classWorkersFields, "spec.workers.")
	for _, w := range workerEntries(cc) {
		name, _, _ := unstructured.NestedString(w, "class")
		check(w, classWorkerFields, "spec.workers.machineDeployments["+name+"].")
	}
	if len(found) == 0 {
		return nil
	}
	sort.Strings(found)
	return fmt.Errorf(
		"sets %s, which capi_cluster's class block cannot express",
		strings.Join(found, ", "),
	)
}
