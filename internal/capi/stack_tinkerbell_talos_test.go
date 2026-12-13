// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// liveTalosFixture is the live talos Cluster, its ClusterClass and templates
// (testdata/live/talos/class.yaml, proof S1), read the way an import reads
// them, plus the raw objects.
func liveTalosFixture(t *testing.T) (*LiveCluster, []*unstructured.Unstructured) {
	t.Helper()
	objs := liveTalosObjects(t)
	client, _ := newFakeObjectClient(t, runtimeObjects(objs)...)
	live, err := readLiveCluster(
		context.Background(),
		client,
		talosLiveCatalog(t),
		"tinkerbell",
		"talos",
	)
	if err != nil {
		t.Fatal(err)
	}
	return live, liveTalosObjects(t)
}

func liveTalosObjects(t *testing.T) []*unstructured.Unstructured {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "live", "talos", "class.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	objs, err := DecodeDocuments(data)
	if err != nil {
		t.Fatal(err)
	}
	return objs
}

// talosLiveCatalog is the kind catalog of the providers talos runs; the
// fixtures' contract labels and served versions match the live CRDs.
func talosLiveCatalog(t *testing.T) *KindCatalog {
	t.Helper()
	return NewKindCatalog(loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"))
}

func TestLiveTalosFixture_Imports(t *testing.T) {
	live, _ := liveTalosFixture(t)
	in, err := live.Inputs()
	if err != nil {
		t.Fatal(err)
	}
	if in.ClassSpec == nil {
		t.Fatal("the fixture imported without a class")
	}
	if got := len(in.ClassSpec.Variables); got != 5 {
		t.Errorf("class variables = %d, want 5", got)
	}
	classes := make([]string, 0, len(in.ClassSpec.Workers))
	for name := range in.ClassSpec.Workers {
		classes = append(classes, name)
	}
	slices.Sort(classes)
	if want := []string{"amd64", "amd64_amd", "amd64_intel"}; !slices.Equal(classes, want) {
		t.Errorf("worker classes = %v, want %v", classes, want)
	}
	// The cluster template, the control plane's template and machine
	// template, and a machine and a config template per worker class.
	if got := len(in.Recorded); got != 9 {
		t.Errorf("recorded templates = %d, want 9: %v", got, in.Recorded)
	}
}

func TestLiveTalosFixture_CarriesNoValues(t *testing.T) {
	for _, o := range liveTalosObjects(t) {
		data, err := json.Marshal(o.Object)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "-----BEGIN") {
			t.Errorf("%s %s carries PEM", o.GetKind(), o.GetName())
		}
		if o.GetKind() != "Cluster" {
			continue
		}
		vars, _, _ := unstructured.NestedSlice(o.Object, "spec", "topology", "variables")
		mds, _, _ := unstructured.NestedSlice(
			o.Object,
			"spec",
			"topology",
			"workers",
			"machineDeployments",
		)
		for _, md := range mds {
			entry, _ := md.(map[string]any)
			overrides, _, _ := unstructured.NestedSlice(entry, "variables", "overrides")
			vars = append(vars, overrides...)
		}
		if len(vars) == 0 {
			t.Error("the Cluster carries no topology variables: the check proves nothing")
		}
		for _, v := range vars {
			variable, _ := v.(map[string]any)
			if variable["value"] != "redacted" {
				t.Errorf("topology variable %v has a value", variable["name"])
			}
		}
	}
}

// normalizeWorkerSelectors returns a copy of a ClusterClass with every patch
// definition's selector.matchResources.machineDeploymentClass.names set to
// ["*"], and nothing else changed: how the live class, which names its
// worker classes, compares with the stack's, which selects them all.
func normalizeWorkerSelectors(class *unstructured.Unstructured) *unstructured.Unstructured {
	out := class.DeepCopy()
	patches, _, _ := unstructured.NestedSlice(out.Object, "spec", "patches")
	for _, p := range patches {
		patch, _ := p.(map[string]any)
		defs, _, _ := unstructured.NestedSlice(patch, "definitions")
		for _, d := range defs {
			def, _ := d.(map[string]any)
			if _, found, _ := unstructured.NestedSlice(
				def, "selector", "matchResources", "machineDeploymentClass", "names",
			); found {
				_ = unstructured.SetNestedSlice(def,
					[]any{"*"}, "selector", "matchResources", "machineDeploymentClass", "names")
			}
		}
		_ = unstructured.SetNestedSlice(patch, defs, "definitions")
	}
	_ = unstructured.SetNestedSlice(out.Object, patches, "spec", "patches")
	return out
}

func testClassWithPatch(path string, names ...any) *unstructured.Unstructured {
	worker := map[string]any{
		"selector": map[string]any{
			"kind": "TalosConfigTemplate",
			"matchResources": map[string]any{
				"machineDeploymentClass": map[string]any{"names": names},
			},
		},
		"jsonPatches": []any{map[string]any{"op": "add", "path": path}},
	}
	controlPlane := map[string]any{
		"selector": map[string]any{
			"kind":           "TalosControlPlaneTemplate",
			"matchResources": map[string]any{"controlPlane": true},
		},
		"jsonPatches": []any{map[string]any{"op": "add", "path": "/spec/template/spec/a"}},
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"kind": "ClusterClass",
		"spec": map[string]any{"patches": []any{map[string]any{
			"name":        "p",
			"definitions": []any{controlPlane, worker},
		}}},
	}}
}

func TestNormalizeWorkerSelectors_OnlyNames(t *testing.T) {
	live := testClassWithPatch("/spec/template/spec/b", "a", "b")
	got := normalizeWorkerSelectors(live)
	want := testClassWithPatch("/spec/template/spec/b", "*")
	if !reflect.DeepEqual(got.Object, want.Object) {
		t.Errorf("normalised =\n%v\nwant\n%v", got.Object, want.Object)
	}
	if names, _, _ := unstructured.NestedSlice(live.Object, "spec", "patches"); len(names) != 1 {
		t.Fatal("the input lost its patch")
	}
	// A difference other than the names survives the normalisation.
	other := normalizeWorkerSelectors(testClassWithPatch("/spec/template/spec/c", "a", "b"))
	if reflect.DeepEqual(other.Object, want.Object) {
		t.Error("a different jsonPatches path compared equal after normalisation")
	}
}

func talosStack() TinkerbellTalosStack {
	return TinkerbellTalosStack{
		Talos: TalosSettings{
			Version:       "v1.13.0",
			Image:         TalosImage{Extensions: []string{"siderolabs/intel-ucode"}},
			ConfigPatches: []string{"machine: {}\n"},
		},
		Addresses: AddressPool{
			APIGroup: "unifi.ipam.cluster.x-k8s.io",
			Kind:     "IPPool",
			Name:     "talos-nodes",
		},
		ControlPlane: TinkerbellTalosControlPlane{
			Replicas:        3,
			RolloutStrategy: "RollingUpdate",
			HealthCheck:     DefaultControlPlaneHealthCheck(),
			Deletion:        DefaultDeletion(),
		},
	}
}

// talosPools are the live worker classes, as their templates select boards.
func talosPools() []PoolSpec {
	pools := []PoolSpec{
		{Class: "amd64", Variant: "amd64", AllowDiscovered: true},
		{Class: "amd64_amd", Variant: "amd64_amd"},
		{Class: "amd64_intel", Variant: "amd64_intel"},
	}
	for i := range pools {
		pools[i].HealthCheck = DefaultPoolHealthCheck()
		pools[i].Deletion = DefaultDeletion()
	}
	return pools
}

// The stack's worker patches select every worker class, so a pool never
// touches the class's patches.
func TestTinkerbellTalosStack_WorkerPatchesSelectEveryClass(t *testing.T) {
	opts, err := talosStack().Options(
		StackCluster{Name: "talos", Namespace: "tinkerbell", KubernetesVersion: "v1.37.0"},
		talosLiveCatalog(t),
	)
	if err != nil {
		t.Fatal(err)
	}
	workers := map[string]bool{}
	for _, p := range opts.Class.Patches {
		patch, _ := p.(map[string]any)
		defs, _ := patch["definitions"].([]any)
		for _, d := range defs {
			def, _ := d.(map[string]any)
			names, found, _ := unstructured.NestedSlice(
				def, "selector", "matchResources", "machineDeploymentClass", "names",
			)
			if found {
				if !reflect.DeepEqual(names, []any{"*"}) {
					t.Errorf("patch %v selects worker classes %v, want [*]", patch["name"], names)
				}
				name, _ := patch["name"].(string)
				workers[name] = true
			}
		}
	}
	want := map[string]bool{
		"talosVersion": true, "imageFactory": true, "workerStrategicPatches": true, "ipPool": true,
	}
	if !reflect.DeepEqual(workers, want) {
		t.Errorf("patches with a worker definition = %v, want %v", workers, want)
	}
}

// unmatchedWorkerSelectors is the ClusterClass webhook's selector rule
// (validateSelectors, cluster-api v1.14.0
// core/webhooks/admission/patch_validation.go) for worker classes: every
// machineDeploymentClass name, "*" included, must match a worker class whose
// bootstrap or infrastructure templateRef has the selector's apiVersion and
// kind. It returns "<patch>: <name>" for each name that matches none.
func unmatchedWorkerSelectors(cc *unstructured.Unstructured) []string {
	workers, _, _ := unstructured.NestedSlice(cc.Object, "spec", "workers", "machineDeployments")
	patches, _, _ := unstructured.NestedSlice(cc.Object, "spec", "patches")
	var unmatched []string
	for _, p := range patches {
		patch, _ := p.(map[string]any)
		defs, _ := patch["definitions"].([]any)
		for _, d := range defs {
			def, _ := d.(map[string]any)
			apiVersion, _, _ := unstructured.NestedString(def, "selector", "apiVersion")
			kind, _, _ := unstructured.NestedString(def, "selector", "kind")
			names, _, _ := unstructured.NestedStringSlice(
				def, "selector", "matchResources", "machineDeploymentClass", "names",
			)
			for _, name := range names {
				if !workerSelectorMatches(workers, name, apiVersion, kind) {
					unmatched = append(unmatched, fmt.Sprintf("%v: %s", patch["name"], name))
				}
			}
		}
	}
	return unmatched
}

func workerSelectorMatches(workers []any, name, apiVersion, kind string) bool {
	for _, w := range workers {
		md, _ := w.(map[string]any)
		class, _ := md["class"].(string)
		named := class == name || name == "*" ||
			(strings.HasPrefix(name, "*") && strings.HasSuffix(class, strings.TrimPrefix(name, "*"))) ||
			(strings.HasSuffix(name, "*") && strings.HasPrefix(class, strings.TrimSuffix(name, "*")))
		if !named {
			continue
		}
		for _, role := range []string{"bootstrap", "infrastructure"} {
			v, _, _ := unstructured.NestedString(md, role, "templateRef", "apiVersion")
			k, _, _ := unstructured.NestedString(md, role, "templateRef", "kind")
			if v == apiVersion && k == kind {
				return true
			}
		}
	}
	return false
}

// renderedClass renders opts and returns its ClusterClass.
func renderedClass(t *testing.T, opts GenerateOptions) *unstructured.Unstructured {
	t.Helper()
	out, err := NewManifestGenerator(staticKindResolver{talosLiveCatalog(t)}).
		Render(context.Background(), &Cluster{Name: "mgmt"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	objs, err := DecodeDocuments(out.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range objs {
		if o.GetKind() == "ClusterClass" {
			return o
		}
	}
	t.Fatal("no ClusterClass rendered")
	return nil
}

// Proofs §2 (S2 step a): the webhook refuses the stack's "*" worker patches
// while the class has no worker class. The placeholder worker class (design
// §5.2) keeps them matched, so Options alone renders a class the webhook
// accepts, and without it the patches are refused.
func TestTinkerbellTalosStack_WorkerSelectorsNeedAWorkerClass(t *testing.T) {
	stack := talosStack()
	c := StackCluster{Name: "talos", Namespace: "tinkerbell", KubernetesVersion: "v1.37.0"}
	opts, err := stack.Options(c, talosLiveCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := unmatchedWorkerSelectors(renderedClass(t, opts)); len(got) != 0 {
		t.Errorf("with the placeholder, selectors the webhook refuses = %v, want none", got)
	}
	opts.Class.Workers = map[string]WorkerClassSpec{}
	want := []string{"talosVersion: *", "imageFactory: *", "workerStrategicPatches: *", "ipPool: *"}
	if got := unmatchedWorkerSelectors(renderedClass(t, opts)); !slices.Equal(got, want) {
		t.Errorf("with no worker class, selectors the webhook refuses = %v, want %v", got, want)
	}
}

// Options renders the placeholder worker class and nothing else: a pool's
// worker class is the pool's. The placeholder selects boards no machine
// carries (role worker, variant capi-placeholder), and no topology entry uses
// it, so it never has a machine.
func TestTinkerbellTalosStack_RendersThePlaceholder(t *testing.T) {
	c := StackCluster{Name: "talos", Namespace: "tinkerbell", KubernetesVersion: "v1.37.0"}
	opts, err := talosStack().Options(c, talosLiveCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Class.Workers) != 1 {
		t.Fatalf(
			"worker classes = %v, want only %s",
			slices.Collect(maps.Keys(opts.Class.Workers)),
			PlaceholderWorkerClass,
		)
	}
	w, ok := opts.Class.Workers[PlaceholderWorkerClass]
	if !ok {
		t.Fatalf("no %s worker class", PlaceholderWorkerClass)
	}
	labels, _, _ := unstructured.NestedSlice(w.MachineSpec, "hardwareAffinity", "required")
	first, ok := labels[0].(map[string]any)
	if !ok {
		t.Fatalf("hardwareAffinity.required[0] = %T", labels[0])
	}
	match, _, _ := unstructured.NestedStringMap(first, "labelSelector", "matchLabels")
	want := map[string]string{
		tinkerbellRoleLabel:    "worker",
		tinkerbellVariantLabel: PlaceholderWorkerClass,
	}
	if !reflect.DeepEqual(match, want) {
		t.Errorf("placeholder selects %v, want %v", match, want)
	}
	if len(labels) != 1 {
		t.Errorf("placeholder accepts discovered boards: %v", labels)
	}
}

// A pool's talos image and patches reach its templates as overrides of the
// class variables on its topology entry; unset fields are left to the class.
func TestTinkerbellTalosStack_PoolVariables(t *testing.T) {
	img := TalosImage{Extensions: []string{"siderolabs/amd-ucode"}}
	got, err := talosStack().PoolVariables(PoolOverrides{TalosImage: &img, ConfigPatches: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []any{
		map[string]any{"name": talosVariableImage, "value": img.render()},
		map[string]any{"name": talosVariableWorkerPatches, "value": []any{"a"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PoolVariables = %#v, want %#v", got, want)
	}
	none, err := talosStack().PoolVariables(PoolOverrides{})
	if err != nil || len(none) != 0 {
		t.Errorf("empty overrides = %v, %v; want none", none, err)
	}
}

func TestTinkerbellTalosStack_RendersLiveClass(t *testing.T) {
	live, objs := liveTalosFixture(t)
	in, err := live.Inputs()
	if err != nil {
		t.Fatal(err)
	}
	stack := talosStack()
	c := StackCluster{
		Name:              "talos",
		Namespace:         "tinkerbell",
		KubernetesVersion: in.KubernetesVersion,
		Network:           in.Network,
	}
	opts, err := stack.Options(c, talosLiveCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range talosPools() {
		if opts.Class.Workers[p.Class], err = stack.WorkerClass(c, p); err != nil {
			t.Fatal(err)
		}
	}
	opts.Recorded = in.Recorded
	gen := NewManifestGenerator(staticKindResolver{talosLiveCatalog(t)})
	out, err := gen.Render(context.Background(), &Cluster{Name: "mgmt"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := DecodeDocuments(out.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*unstructured.Unstructured{}
	for _, o := range rendered {
		byName[o.GetKind()+"/"+o.GetName()] = o
	}
	compared := map[string]bool{}
	for _, liveObj := range objs {
		key := liveObj.GetKind() + "/" + liveObj.GetName()
		if liveObj.GetKind() == "Cluster" {
			continue
		}
		if liveObj.GetKind() == "ClusterClass" {
			liveObj = normalizeWorkerSelectors(liveObj)
		}
		got, ok := byName[key]
		if !ok {
			t.Errorf("%s: not rendered under its live name (a rename rolls its machines)", key)
			continue
		}
		if got.GetKind() == "ClusterClass" {
			got = withoutWorkerClass(t, got, PlaceholderWorkerClass)
		}
		compared[key] = true
		liveSpec, _, _ := unstructured.NestedMap(liveObj.Object, "spec")
		gotSpec, _, _ := unstructured.NestedMap(got.Object, "spec")
		if canonicalJSON(t, liveSpec) != canonicalJSON(t, gotSpec) {
			t.Errorf(
				"%s: spec differs in %v\nlive:     %s\nrendered: %s",
				key,
				differingKeys(liveSpec, gotSpec),
				canonicalJSON(t, liveSpec),
				canonicalJSON(t, gotSpec),
			)
		}
	}
	// Beyond the live objects, only the placeholder's two templates: the one
	// change importing talos plans (design §10).
	var extra []string
	for key, o := range byName {
		if o.GetKind() != "Cluster" && !compared[key] {
			extra = append(extra, key)
		}
	}
	slices.Sort(extra)
	placeholder := []string{
		"TalosConfigTemplate/talos-" + PlaceholderWorkerClass + "-",
		"TinkerbellMachineTemplate/talos-" + PlaceholderWorkerClass + "-",
	}
	if len(extra) != 2 || !strings.HasPrefix(extra[0], placeholder[0]) ||
		!strings.HasPrefix(extra[1], placeholder[1]) {
		t.Errorf(
			"rendered beyond the live objects: %v, want only the placeholder's templates %v",
			extra,
			placeholder,
		)
	}
}

// withoutWorkerClass is class with the named worker class entry removed; it
// fails the test when there is none.
func withoutWorkerClass(
	t *testing.T,
	class *unstructured.Unstructured,
	name string,
) *unstructured.Unstructured {
	t.Helper()
	out := class.DeepCopy()
	mds, _, _ := unstructured.NestedSlice(out.Object, "spec", "workers", "machineDeployments")
	kept := mds[:0]
	found := false
	for _, md := range mds {
		if entry, _ := md.(map[string]any); entry["class"] == name {
			found = true
			continue
		}
		kept = append(kept, md)
	}
	if !found {
		t.Fatalf("ClusterClass %s has no worker class %s", class.GetName(), name)
	}
	_ = unstructured.SetNestedSlice(out.Object, kept, "spec", "workers", "machineDeployments")
	return out
}

// canonicalJSON is v as encoding/json writes it (map keys sorted), through
// one round trip so integer and float encodings of a number agree.
func canonicalJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var round any
	if err := json.Unmarshal(data, &round); err != nil {
		t.Fatal(err)
	}
	data, err = json.Marshal(round)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
