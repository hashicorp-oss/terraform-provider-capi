// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func talosStackFromFixture(t *testing.T) (Stack, StackCluster, *unstructured.Unstructured) {
	t.Helper()
	cluster := liveTalosObject(t, "Cluster", "talos")
	class := liveTalosObject(t, "ClusterClass", "talos")
	cpMT := liveTalosObject(t, "TinkerbellMachineTemplate", "talos-control-plane-6ec32ec0")
	s, c, err := StackFromLive(cluster, class, cpMT, talosLiveCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	return s, c, class
}

// fixtureRecord is the record of a fixture class entry's live templates.
func fixtureRecord(
	t *testing.T,
	class *unstructured.Unstructured,
	name string,
) map[string]RecordedTemplate {
	t.Helper()
	rec, err := RecordedFromClassEntry(class, name, liveTalosObjects(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(rec) != 2 {
		t.Fatalf("record = %v, want both templates", rec)
	}
	return rec
}

func amd64Pool() PoolSpec {
	return PoolSpec{
		Class:           "amd64",
		Variant:         "amd64",
		AllowDiscovered: true,
		HealthCheck:     DefaultPoolHealthCheck(),
		Deletion:        DefaultDeletion(),
	}
}

// A pool that renders what the live class carries keeps its live template
// names, which another generator chose (talos-workers-<class>-<hash>).
func TestRenderPoolClass_KeepsTheLiveTemplateNames(t *testing.T) {
	s, c, class := talosStackFromFixture(t)
	pc, err := RenderPoolClass(
		context.Background(),
		talosLiveCatalog(t),
		s,
		c,
		amd64Pool(),
		fixtureRecord(t, class, "amd64"),
		PoolTemplateOverrides{},
	)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tmpl := range pc.Templates {
		names = append(names, tmpl.GetKind()+"/"+tmpl.GetName())
	}
	want := []string{
		"TinkerbellMachineTemplate/talos-workers-amd64-aa8364a9",
		"TalosConfigTemplate/talos-workers-amd64-881530ab",
	}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("templates = %v, want %v", names, want)
	}
	live := liveTalosObject(t, "TinkerbellMachineTemplate", "talos-workers-amd64-aa8364a9")
	if !reflect.DeepEqual(pc.Templates[0].Object["spec"], live.Object["spec"]) {
		t.Errorf("machine template spec differs from the live one:\n%v\n%v",
			pc.Templates[0].Object["spec"], live.Object["spec"])
	}
	mds, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	var liveEntry any
	for _, md := range mds {
		if m, ok := md.(map[string]any); ok && m["class"] == "amd64" {
			liveEntry = m
		}
	}
	if !reflect.DeepEqual(pc.Entry, liveEntry) {
		t.Errorf("entry =\n%v\nwant the live one\n%v", pc.Entry, liveEntry)
	}
	ref, _, _ := unstructured.NestedString(pc.Entry, "infrastructure", "templateRef", "name")
	if ref != "talos-workers-amd64-aa8364a9" {
		t.Errorf("entry infrastructure ref = %q", ref)
	}
}

// overrides merge last into the pool's machine template: only the key they
// set changes, and so does the template's hash name.
func TestRenderPoolClass_OverridesMergeLast(t *testing.T) {
	s, c, class := talosStackFromFixture(t)
	pc, err := RenderPoolClass(
		context.Background(),
		talosLiveCatalog(t),
		s,
		c,
		amd64Pool(),
		fixtureRecord(t, class, "amd64"),
		PoolTemplateOverrides{Machine: map[string]any{"spec": map[string]any{
			"template": map[string]any{"spec": map[string]any{
				"bootOptions": map[string]any{"bootMode": "iso"},
			}},
		}}},
	)
	if err != nil {
		t.Fatal(err)
	}
	mt := pc.Templates[0]
	if mt.GetName() == "talos-workers-amd64-aa8364a9" {
		t.Error("the overridden template kept the live name")
	}
	got, _, _ := unstructured.NestedString(
		mt.Object,
		"spec",
		"template",
		"spec",
		"bootOptions",
		"bootMode",
	)
	if got != "iso" {
		t.Errorf("bootMode = %q, want iso", got)
	}
	live := liveTalosObject(
		t,
		"TinkerbellMachineTemplate",
		"talos-workers-amd64-aa8364a9",
	).DeepCopy()
	_ = unstructured.SetNestedField(
		live.Object,
		"iso",
		"spec",
		"template",
		"spec",
		"bootOptions",
		"bootMode",
	)
	if !reflect.DeepEqual(mt.Object["spec"], live.Object["spec"]) {
		t.Errorf("the override changed more than bootMode:\n%v", mt.Object["spec"])
	}
}

func TestRenderPoolClass_RefusesOverrideMetadata(t *testing.T) {
	s, c, _ := talosStackFromFixture(t)
	_, err := RenderPoolClass(context.Background(), talosLiveCatalog(t), s, c, amd64Pool(), nil,
		PoolTemplateOverrides{Config: map[string]any{"metadata": map[string]any{}}})
	if err == nil {
		t.Error("an override of the template's metadata renders")
	}
}
