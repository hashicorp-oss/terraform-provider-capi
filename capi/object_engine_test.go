// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"math/big"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
)

func TestGoFromAttrAndBack(t *testing.T) {
	obj, _ := types.ObjectValue(map[string]attr.Type{
		"replicas": types.NumberType,
		"name":     types.StringType,
		"on":       types.BoolType,
		"list":     types.TupleType{ElemTypes: []attr.Type{types.StringType, types.NumberType}},
		"nested": types.ObjectType{
			AttrTypes: map[string]attr.Type{"x": types.StringType, "none": types.StringType},
		},
	}, map[string]attr.Value{
		"replicas": types.NumberValue(
			big.NewFloat(3),
		),
		"name": types.StringValue("md-0"),
		"on":   types.BoolValue(true),
		"list": mustTuple(t, types.StringValue("a"), types.NumberValue(big.NewFloat(1.5))),
		"nested": mustObj(
			t,
			map[string]attr.Value{"x": types.StringValue("y"), "none": types.StringNull()},
		),
	})
	got, err := goFromAttr(types.DynamicValue(obj))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"replicas": int64(3),
		"name":     "md-0",
		"on":       true,
		"list":     []any{"a", 1.5},
		"nested":   map[string]any{"x": "y"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("goFromAttr = %#v, want %#v", got, want)
	}

	back, err := attrFromGo(want)
	if err != nil {
		t.Fatal(err)
	}
	round, err := goFromAttr(back)
	if err != nil || !reflect.DeepEqual(round, want) {
		t.Errorf("round trip = %#v, %v", round, err)
	}

	if _, err := goFromAttr(types.StringUnknown()); err == nil {
		t.Error("unknown values cannot be rendered")
	}
	m, d := dynamicToMap(types.DynamicValue(types.StringValue("not an object")))
	if !d.HasError() || m != nil {
		t.Error("a scalar is not a spec")
	}
	if m, d := dynamicToMap(types.DynamicNull()); d.HasError() || m != nil {
		t.Error("null spec is nil")
	}
}

func mustTuple(t *testing.T, vals ...attr.Value) types.Tuple {
	t.Helper()
	elemTypes := make([]attr.Type, len(vals))
	for i, v := range vals {
		elemTypes[i] = v.Type(context.Background())
	}
	tv, d := types.TupleValue(elemTypes, vals)
	if d.HasError() {
		t.Fatal(d)
	}
	return tv
}

func mustObj(t *testing.T, attrs map[string]attr.Value) types.Object {
	t.Helper()
	attrTypes := map[string]attr.Type{}
	for k, v := range attrs {
		attrTypes[k] = v.Type(context.Background())
	}
	o, d := types.ObjectValue(attrTypes, attrs)
	if d.HasError() {
		t.Fatal(d)
	}
	return o
}

func TestSubsetDrift(t *testing.T) {
	desired := map[string]any{
		"replicas": int64(3),
		"template": map[string]any{"spec": map[string]any{"version": "v1.34.0"}},
		"tags":     []any{"a", "b"},
	}
	live := map[string]any{
		"replicas":    float64(3),
		"clusterName": "prod", // a controller-added field is not drift
		"template": map[string]any{
			"spec":     map[string]any{"version": "v1.34.0", "failureDomain": "x"},
			"metadata": map[string]any{},
		},
		"tags": []any{"a", "b"},
	}
	if !subsetEqual(desired, live) {
		t.Error("live carries every desired value")
	}
	live["replicas"] = int64(5)
	if subsetEqual(desired, live) {
		t.Error("a changed value is drift")
	}
	projected := projectSubset(desired, live)
	want := map[string]any{
		"replicas": int64(5),
		"template": map[string]any{"spec": map[string]any{"version": "v1.34.0"}},
		"tags":     []any{"a", "b"},
	}
	if !reflect.DeepEqual(projected, want) {
		t.Errorf("projected = %#v", projected)
	}
	delete(live, "tags")
	if subsetEqual(desired, live) {
		t.Error("a missing key is drift")
	}
	if _, ok := projectSubset(desired, live)["tags"]; ok {
		t.Error("a missing key is not projected")
	}
	if subsetEqual(
		map[string]any{"l": []any{map[string]any{"a": 1}}},
		map[string]any{"l": []any{map[string]any{"a": 1, "b": 2}}},
	) {
		t.Error("list items are compared whole")
	}
}

func TestParseObjectImportID(t *testing.T) {
	for id, want := range map[string][3]string{
		"IPPool:capi/pool":  {"IPPool", "capi", "pool"},
		"ClusterClass:prod": {"ClusterClass", "", "prod"},
	} {
		kind, ns, name, ok := parseObjectImportID(id)
		if !ok || kind != want[0] || ns != want[1] || name != want[2] {
			t.Errorf("%q = %q %q %q %v", id, kind, ns, name, ok)
		}
	}
	for _, bad := range []string{"", "nokind", "Kind:", "Kind:ns/"} {
		if _, _, _, ok := parseObjectImportID(bad); ok {
			t.Errorf("%q must be invalid", bad)
		}
	}
}

func TestManifestYAMLAndNewObject(t *testing.T) {
	obj := newObject(
		gvkFor("cluster.x-k8s.io/v1beta2", "MachineDeployment"),
		"capi",
		"md-0",
		map[string]string{"a": "b"},
		nil,
	)
	if obj.GetAPIVersion() != "cluster.x-k8s.io/v1beta2" || obj.GetKind() != "MachineDeployment" ||
		obj.GetLabels()["a"] != "b" ||
		obj.GetAnnotations() != nil {
		t.Errorf("object = %v", obj.Object)
	}
	if y := manifestYAML(obj); y == "" || y[:11] != "apiVersion:" {
		t.Errorf("manifest = %q", y)
	}
	status := &unstructured.Unstructured{
		Object: map[string]any{"status": map[string]any{"replicas": int64(2)}},
	}
	m, _, _ := unstructured.NestedMap(status.Object, "status")
	if d, diags := dynamicFromMap(m); diags.HasError() || d.IsNull() {
		t.Errorf("status dynamic = %v %v", d, diags)
	}
}

// An import of an object this provider never applied records the live spec,
// labels and annotations, so the first plan compares the configuration with
// the object as it is; kubectl's copy of the whole object is no content, and
// the manifest is what an apply rendered.
func TestImportedObjectModel_RecordsSpecLabelsAndAnnotations(t *testing.T) {
	ctx := context.Background()
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "tinkerbell.org/v1alpha2",
		"kind":       "Hardware",
		"metadata": map[string]any{
			"name": "nuc", "namespace": "tinkerbell", "uid": "u-1",
			"labels": map[string]any{"tinkerbell.org/role": "worker"},
			"annotations": map[string]any{
				"tinkerbell.org/talos-arch": "amd64",
				lastAppliedAnnotation:       `{"spec":{"instance":{"userdata":"SECRET"}}}`,
			},
		},
		"spec": map[string]any{
			"agentID":  "b8:ae:ed:76:79:61",
			"instance": map[string]any{"userdata": "machine: {}\n"},
		},
		"status": map[string]any{"state": "Provisioned"},
	}}
	data, diags := importedObjectModel(
		ctx,
		types.ObjectNull(clusterRefAttrTypes()),
		k8sschema.GroupVersionKind{Group: "tinkerbell.org", Version: "v1alpha2", Kind: "Hardware"},
		live,
		capi.DefaultFieldManager,
	)
	if diags.HasError() {
		t.Fatal(diags)
	}
	spec, d := dynamicToMap(data.Spec)
	if d.HasError() {
		t.Fatal(d)
	}
	if !reflect.DeepEqual(spec, live.Object["spec"]) {
		t.Errorf("spec = %v, want the live spec", spec)
	}
	labels, _ := stringMap(ctx, data.Labels)
	annotations, _ := stringMap(ctx, data.Annotations)
	if !reflect.DeepEqual(labels, map[string]string{"tinkerbell.org/role": "worker"}) {
		t.Errorf("labels = %v", labels)
	}
	if !reflect.DeepEqual(annotations, map[string]string{"tinkerbell.org/talos-arch": "amd64"}) {
		t.Errorf("annotations = %v, want the live ones less kubectl's last-applied", annotations)
	}
	if !data.Manifest.IsNull() || !data.Seed.IsNull() {
		t.Errorf("manifest %v seed %v: neither is the import's", data.Manifest, data.Seed)
	}
	if data.UID.ValueString() != "u-1" || data.ID.ValueString() != "Hardware:tinkerbell/nuc" {
		t.Errorf("uid %v id %v", data.UID, data.ID)
	}

	// An object with no spec, labels or annotations records none.
	bare := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"name":        "bare",
			"annotations": map[string]any{lastAppliedAnnotation: "{}"},
		},
	}}
	data, diags = importedObjectModel(
		ctx,
		types.ObjectNull(clusterRefAttrTypes()),
		k8sschema.GroupVersionKind{Group: "tinkerbell.org", Version: "v1alpha2", Kind: "Hardware"},
		bare,
		capi.DefaultFieldManager,
	)
	if diags.HasError() {
		t.Fatal(diags)
	}
	if !data.Spec.IsNull() || !data.Labels.IsNull() || !data.Annotations.IsNull() {
		t.Errorf("spec %v labels %v annotations %v, want all null",
			data.Spec, data.Labels, data.Annotations)
	}
}

// An import of an object this provider applied before records what its field
// manager owns and nothing else on the object: not what a controller wrote,
// not what the seed wrote, not another tool's labels.
func TestImportedObjectModel_RecordsOnlyWhatThisProviderApplied(t *testing.T) {
	ctx := context.Background()
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "tinkerbell.org/v1alpha2",
		"kind":       "Hardware",
		"metadata": map[string]any{
			"name": "nuc", "namespace": "tinkerbell", "uid": "u-1",
			"labels": map[string]any{
				"tinkerbell.org/role":               "worker",
				"v1alpha1.tinkerbell.org/ownerName": "talos-abc",
			},
			"annotations": map[string]any{"v1alpha1.tinkerbell.org/provisioned": "true"},
		},
		"spec": map[string]any{
			"agentID":           "b8:ae:ed:76:79:61",
			"instance":          map[string]any{"lookupID": "b8", "userdata": "machine: {}\n"},
			"networkInterfaces": map[string]any{"b8": map[string]any{}},
		},
	}}
	live.SetManagedFields([]metav1.ManagedFieldsEntry{
		{
			Manager:    capi.DefaultFieldManager,
			Operation:  metav1.ManagedFieldsOperationApply,
			APIVersion: "tinkerbell.org/v1alpha2",
			FieldsV1: metav1.NewFieldsV1(`{
				"f:metadata": {"f:labels": {"f:tinkerbell.org/role": {}}},
				"f:spec": {"f:agentID": {}, "f:instance": {"f:lookupID": {}}}
			}`),
		},
		{
			Manager:    capi.DefaultFieldManager + "/seed",
			Operation:  metav1.ManagedFieldsOperationApply,
			APIVersion: "tinkerbell.org/v1alpha2",
			FieldsV1:   metav1.NewFieldsV1(`{"f:spec": {"f:networkInterfaces": {}}}`),
		},
	})
	data, diags := importedObjectModel(
		ctx,
		types.ObjectNull(clusterRefAttrTypes()),
		k8sschema.GroupVersionKind{Group: "tinkerbell.org", Version: "v1alpha2", Kind: "Hardware"},
		live,
		capi.DefaultFieldManager,
	)
	if diags.HasError() {
		t.Fatal(diags)
	}
	spec, d := dynamicToMap(data.Spec)
	if d.HasError() {
		t.Fatal(d)
	}
	want := map[string]any{
		"agentID":  "b8:ae:ed:76:79:61",
		"instance": map[string]any{"lookupID": "b8"},
	}
	if !reflect.DeepEqual(spec, want) {
		t.Errorf("spec = %v, want only the applied fields %v", spec, want)
	}
	labels, _ := stringMap(ctx, data.Labels)
	if !reflect.DeepEqual(labels, map[string]string{"tinkerbell.org/role": "worker"}) {
		t.Errorf("labels = %v, want the applied one", labels)
	}
	if !data.Annotations.IsNull() {
		t.Errorf("annotations = %v: this provider applied none", data.Annotations)
	}
}

// What the import recorded and the configuration does not set is named by
// path: a key the configuration lacks whole, an object both set key by key;
// a value both set is a change, not a field left out.
func TestImportedContentLeftOut(t *testing.T) {
	ctx := context.Background()
	strs := func(m map[string]string) types.Map {
		if m == nil {
			return types.MapNull(types.StringType)
		}
		v, d := types.MapValueFrom(ctx, types.StringType, m)
		if d.HasError() {
			t.Fatal(d)
		}
		return v
	}
	state := &objectResourceModel{
		Spec: mustDynamic(t, map[string]any{
			"agentID":           "aa",
			"instance":          map[string]any{"lookupID": "aa", "userdata": "x"},
			"networkInterfaces": map[string]any{"aa": map[string]any{"netboot": map[string]any{}}},
			"storageDevices":    []any{map[string]any{"name": "/dev/sda"}},
		}),
		Labels:      strs(map[string]string{"role": "worker", "owner": "capt"}),
		Annotations: strs(map[string]string{"provisioned": "true"}),
	}
	config := &objectResourceModel{
		Spec: mustDynamic(t, map[string]any{
			"agentID":        "bb",
			"instance":       map[string]any{"lookupID": "aa"},
			"storageDevices": []any{},
		}),
		Labels:      strs(map[string]string{"role": "worker"}),
		Annotations: strs(nil),
	}
	want := []string{
		`annotations["provisioned"]`,
		`labels["owner"]`,
		"spec.instance.userdata",
		"spec.networkInterfaces",
	}
	if got := importedContentLeftOut(ctx, state, config); !reflect.DeepEqual(got, want) {
		t.Errorf("left out = %v, want %v", got, want)
	}

	// A field the seed sets is the configuration's too.
	seeded := *config
	seeded.Seed = types.ObjectValueMust(objectSeedAttrTypes(), map[string]attr.Value{
		"spec": mustDynamic(t, map[string]any{
			"networkInterfaces": map[string]any{"aa": map[string]any{}},
		}),
	})
	want = []string{`annotations["provisioned"]`, `labels["owner"]`, "spec.instance.userdata"}
	if got := importedContentLeftOut(ctx, state, &seeded); !reflect.DeepEqual(got, want) {
		t.Errorf("left out with a seed = %v, want %v", got, want)
	}

	// A configuration that sets everything the state holds leaves nothing out,
	// and one still unknown is not judged.
	if got := importedContentLeftOut(ctx, state, state); len(got) != 0 {
		t.Errorf("left out of the state itself = %v", got)
	}
	unknown := &objectResourceModel{
		Spec:        types.DynamicUnknown(),
		Labels:      types.MapUnknown(types.StringType),
		Annotations: types.MapUnknown(types.StringType),
	}
	if got := importedContentLeftOut(ctx, state, unknown); len(got) != 0 {
		t.Errorf("left out of an unknown configuration = %v", got)
	}
}

func TestSplitKindGroup(t *testing.T) {
	for in, want := range map[string][2]string{
		"Hardware.tinkerbell.org": {"Hardware", "tinkerbell.org"},
		"IPPool":                  {"IPPool", ""},
	} {
		k, g := splitKindGroup(in)
		if k != want[0] || g != want[1] {
			t.Errorf("splitKindGroup(%q) = %q, %q", in, k, g)
		}
	}
}

func TestDynamicToPatch_KeepsNullMembersForTheMerge(t *testing.T) {
	spec := mustDynamic(t, map[string]any{
		"controlPlaneConfig": map[string]any{"controlplane": nil, "keep": "yes"},
		"templateInline":     nil,
		"list":               []any{nil, "a"},
	})
	patch, diags := dynamicToPatch(spec)
	if diags.HasError() {
		t.Fatal(diags)
	}
	want := map[string]any{
		"controlPlaneConfig": map[string]any{"controlplane": nil, "keep": "yes"},
		"templateInline":     nil,
		"list":               []any{nil, "a"},
	}
	if !reflect.DeepEqual(patch, want) {
		t.Errorf("dynamicToPatch = %#v, want %#v", patch, want)
	}
	// The plain conversion still leaves null members out.
	plain, diags := dynamicToMap(spec)
	if diags.HasError() {
		t.Fatal(diags)
	}
	wantPlain := map[string]any{
		"controlPlaneConfig": map[string]any{"keep": "yes"},
		"list":               []any{nil, "a"},
	}
	if !reflect.DeepEqual(plain, wantPlain) {
		t.Errorf("dynamicToMap = %#v, want %#v", plain, wantPlain)
	}
	// The merge then deletes what the null members name.
	merged := capi.BuildSpec(map[string]any{
		"controlPlaneConfig": map[string]any{"controlplane": map[string]any{"generateType": "x"}},
		"templateInline":     "version: 0.1",
	}, patch)
	wantMerged := map[string]any{
		"controlPlaneConfig": map[string]any{"keep": "yes"},
		"list":               []any{nil, "a"},
	}
	if !reflect.DeepEqual(merged, wantMerged) {
		t.Errorf("BuildSpec over the patch = %#v, want %#v", merged, wantMerged)
	}
}
