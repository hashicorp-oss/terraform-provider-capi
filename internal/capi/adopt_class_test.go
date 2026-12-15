// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func talosCatalog(t *testing.T) *KindCatalog {
	t.Helper()
	return NewKindCatalog(loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"))
}

// liveTalosClass renders classOptions as a live tinkerbell/talos would hold
// it, then renames its templates the way cluster-bootstrap named them: the
// cluster template without a suffix, the others with arbitrary hashes. edit
// may change a live object before it is stored.
func liveTalosClass(
	t *testing.T,
	edit func(objs []*unstructured.Unstructured),
) (*LiveCluster, map[string]string) {
	t.Helper()
	gen := NewManifestGenerator(staticKindResolver{talosCatalog(t)})
	out, err := gen.Render(context.Background(), &Cluster{}, classOptions())
	if err != nil {
		t.Fatal(err)
	}
	objs, err := DecodeDocuments(out.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	liveNames := map[string]string{}
	renamed := map[string]string{}
	for role, rec := range out.Templates {
		live := strings.TrimSuffix(rec.Name, rec.Hash) + "live0001"
		if role == RoleClusterTemplate {
			live = "acc"
		}
		liveNames[role] = live
		renamed[rec.Kind+"/"+rec.Name] = live
	}
	for _, o := range objs {
		if n, ok := renamed[o.GetKind()+"/"+o.GetName()]; ok {
			o.SetName(n)
		}
		if o.GetKind() == "ClusterClass" {
			renameRefs(o.Object, renamed)
		}
	}
	if edit != nil {
		edit(objs)
	}
	client, _ := newFakeObjectClient(t, runtimeObjects(objs)...)
	live, err := readLiveCluster(context.Background(), client, talosCatalog(t), "capi", "acc")
	if err != nil {
		t.Fatal(err)
	}
	return live, liveNames
}

// renameRefs rewrites every {kind, name} reference under v.
func renameRefs(v any, renamed map[string]string) {
	switch t := v.(type) {
	case map[string]any:
		kind, _ := t["kind"].(string)
		name, _ := t["name"].(string)
		if n, ok := renamed[kind+"/"+name]; ok {
			t["name"] = n
		}
		for _, c := range t {
			renameRefs(c, renamed)
		}
	case []any:
		for _, c := range t {
			renameRefs(c, renamed)
		}
	}
}

func TestReadLiveCluster_TopologyReadsClassAndTemplates(t *testing.T) {
	live, liveNames := liveTalosClass(t, nil)
	in, err := live.Inputs()
	if err != nil {
		t.Fatal(err)
	}
	if in.ClassSpec == nil || in.Infrastructure != "tinkerbell" || in.ControlPlane != "talos" {
		t.Fatalf("inputs = %+v", in)
	}
	for role, name := range liveNames {
		if in.Recorded[role].Name != name || in.Recorded[role].Hash == "" ||
			in.Recorded[role].Kind == "" {
			t.Errorf("recorded %s = %+v, want live name %s", role, in.Recorded[role], name)
		}
	}
	want := classOptions().Class.Workers["md-0"].BootstrapSpec["talosVersion"]
	if got := in.ClassSpec.Workers["md-0"].BootstrapSpec["talosVersion"]; got != want {
		t.Errorf("md-0 bootstrap talosVersion = %v, want %v", got, want)
	}
	if in.ClassSpec.ControlPlaneDeletion["nodeDrainTimeoutSeconds"] != int64(600) ||
		in.ClassSpec.ControlPlaneHealthCheck["checks"] == nil ||
		in.ClassSpec.Workers["gpu"].Deletion["nodeVolumeDetachTimeoutSeconds"] != int64(300) ||
		in.ClassSpec.Workers["gpu"].HealthCheck["remediation"] == nil {
		t.Errorf("deletion/healthCheck not read: %+v", in.ClassSpec)
	}
	if in.ClassSpec.Workers["gpu"].FailureDomain != "rack-a" ||
		in.ClassSpec.Workers["gpu"].Labels["gpu"] != "true" {
		t.Errorf("gpu worker = %+v", in.ClassSpec.Workers["gpu"])
	}
	if len(in.ClassSpec.Variables) != 1 || len(in.ClassSpec.Patches) != 1 {
		t.Errorf("variables %v patches %v", in.ClassSpec.Variables, in.ClassSpec.Patches)
	}
	if in.TopologyVariables["talosVersion"] != "v1.13" {
		t.Errorf("topology variables = %v", in.TopologyVariables)
	}
	if in.Kinds[KindRoleInfrastructure] != "TinkerbellClusterTemplate" ||
		in.Kinds[KindRoleControlPlane] != "TalosControlPlaneTemplate" ||
		in.Kinds[KindRoleBootstrap] != "TalosConfigTemplate" {
		t.Errorf("kinds = %v, want the class's template kinds", in.Kinds)
	}
	if in.ClassSpec.Name != "" || in.ClassSpec.BootstrapProvider != "" {
		t.Errorf(
			"defaults must stay unset: name %q bootstrap %q",
			in.ClassSpec.Name,
			in.ClassSpec.BootstrapProvider,
		)
	}
	if in.MachineSpec == nil || in.InfrastructureSpec == nil || in.ControlPlaneSpec == nil {
		t.Errorf("specs = %v / %v / %v", in.MachineSpec, in.InfrastructureSpec, in.ControlPlaneSpec)
	}
}

func TestLiveCluster_InputsRefusesRollingTemplate(t *testing.T) {
	live, _ := liveTalosClass(t, func(objs []*unstructured.Unstructured) {
		for _, o := range objs {
			if o.GetKind() == "TalosConfigTemplate" && strings.Contains(o.GetName(), "md-0") {
				unstructured.RemoveNestedField(o.Object, "spec", "template", "spec", "generateType")
			}
		}
	})
	_, err := live.Inputs()
	if err == nil || !strings.Contains(err.Error(), "generateType") ||
		!strings.Contains(err.Error(), "acc-md-0-live0001") {
		t.Fatalf("err = %v, want one naming the template and generateType", err)
	}
}

func TestLiveCluster_InputsRefusesControlPlaneMetadata(t *testing.T) {
	live, _ := liveTalosClass(t, func(objs []*unstructured.Unstructured) {
		for _, o := range objs {
			if o.GetKind() == "ClusterClass" {
				_ = unstructured.SetNestedField(
					o.Object,
					map[string]any{"labels": map[string]any{"a": "b"}},
					"spec",
					"controlPlane",
					"metadata",
				)
			}
		}
	})
	if _, err := live.Inputs(); err == nil ||
		!strings.Contains(err.Error(), "controlPlane.metadata") {
		t.Fatalf("err = %v", err)
	}
}

func TestLiveCluster_InputsRefusesMixedProviders(t *testing.T) {
	live, names := liveTalosClass(t, nil)
	// The gpu class's bootstrap points at the control-plane template: a
	// control-plane provider's kind where a bootstrap provider's belongs.
	cp := live.Templates[RoleControlPlaneTemplate]
	mds, _, _ := unstructured.NestedSlice(
		live.Class.Object,
		"spec",
		"workers",
		"machineDeployments",
	)
	for _, item := range mds {
		md, _ := item.(map[string]any)
		if md["class"] == "gpu" {
			_ = unstructured.SetNestedField(md, map[string]any{
				"apiVersion": cp.GetAPIVersion(), "kind": cp.GetKind(), "name": cp.GetName(),
			}, "bootstrap", "templateRef")
		}
	}
	_ = unstructured.SetNestedSlice(live.Class.Object, mds, "spec", "workers", "machineDeployments")
	live.Templates[RoleWorkerBootstrap("gpu")] = cp
	_, err := live.Inputs()
	if err == nil || !strings.Contains(err.Error(), "not a bootstrap provider") ||
		!strings.Contains(err.Error(), names[RoleControlPlaneTemplate]) {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckAdoption_TopologyTemplateRefs(t *testing.T) {
	live, liveNames := liveTalosClass(t, nil)
	gen := NewManifestGenerator(staticKindResolver{talosCatalog(t)})
	opts := classOptions()
	opts.Recorded = map[string]RecordedTemplate{}
	in, err := live.Inputs()
	if err != nil {
		t.Fatal(err)
	}
	for role, rec := range in.Recorded {
		opts.Recorded[role] = rec
	}
	render := func(o GenerateOptions) []*unstructured.Unstructured {
		out, err := gen.Render(context.Background(), &Cluster{}, o)
		if err != nil {
			t.Fatal(err)
		}
		objs, err := DecodeDocuments(out.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		return objs
	}
	if err := CheckAdoption(render(opts), live); err != nil {
		t.Fatalf("the recorded names adopt cleanly: %v", err)
	}
	delete(opts.Recorded, RoleControlPlaneTemplate)
	err = CheckAdoption(render(opts), live)
	if err == nil || !strings.Contains(err.Error(), liveNames[RoleControlPlaneTemplate]) {
		t.Fatalf("err = %v, want one naming the live control-plane template", err)
	}
}

// A worker class the cluster does not render is a node pool's
// (KeptWorkerEntries): the first update after an import neither compares
// nor re-points it. A worker class it renders is still compared.
func TestCheckAdoption_SkipsPoolWorkerClasses(t *testing.T) {
	live, liveNames := liveTalosClass(t, nil)
	gen := NewManifestGenerator(staticKindResolver{talosCatalog(t)})
	opts := classOptions()
	opts.Recorded = map[string]RecordedTemplate{}
	in, err := live.Inputs()
	if err != nil {
		t.Fatal(err)
	}
	for role, rec := range in.Recorded {
		opts.Recorded[role] = rec
	}
	out, err := gen.Render(context.Background(), &Cluster{}, opts)
	if err != nil {
		t.Fatal(err)
	}
	objs, err := DecodeDocuments(out.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var class *unstructured.Unstructured
	for _, o := range objs {
		if o.GetKind() == "ClusterClass" {
			class = o
		}
	}
	if class == nil || !hasWorkerEntry(class, "gpu") {
		t.Fatal("the rendered class has no gpu worker class")
	}
	mds, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	withGPU := slices.Clone(mds)
	mds = slices.DeleteFunc(mds, func(item any) bool {
		md, _ := item.(map[string]any)
		return md["class"] == "gpu"
	})
	_ = unstructured.SetNestedSlice(class.Object, mds, "spec", "workers", "machineDeployments")
	if err := CheckAdoption(objs, live); err != nil {
		t.Fatalf("a pool's worker class failed the adoption: %v", err)
	}

	_ = unstructured.SetNestedSlice(class.Object, withGPU, "spec", "workers", "machineDeployments")
	delete(opts.Recorded, RoleWorkerMachine("gpu"))
	out, err = gen.Render(context.Background(), &Cluster{}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if objs, err = DecodeDocuments(out.Manifest); err != nil {
		t.Fatal(err)
	}
	err = CheckAdoption(objs, live)
	if err == nil || !strings.Contains(err.Error(), liveNames[RoleWorkerMachine("gpu")]) {
		t.Fatalf("err = %v, want one naming the live gpu machine template", err)
	}
}

// A class field capi_cluster cannot express fails the import instead of
// being silently dropped.
func TestLiveCluster_InputsRefusesUnknownClassField(t *testing.T) {
	live, _ := liveTalosClass(t, func(objs []*unstructured.Unstructured) {
		for _, o := range objs {
			if o.GetKind() == "ClusterClass" {
				_ = unstructured.SetNestedField(
					o.Object,
					"Random",
					"spec",
					"controlPlane",
					"namingStrategy",
					"template",
				)
			}
		}
	})
	if _, err := live.Inputs(); err == nil ||
		!strings.Contains(err.Error(), "spec.controlPlane.namingStrategy") {
		t.Fatalf("err = %v, want one naming spec.controlPlane.namingStrategy", err)
	}
}
