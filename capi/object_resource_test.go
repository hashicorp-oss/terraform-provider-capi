// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

var gvkHardware = k8sschema.GroupVersionKind{
	Group:   "tinkerbell.org",
	Version: "v1alpha2",
	Kind:    "Hardware",
}

const seedMAC = "aa:bb:cc:dd:ee:01"

// mergingObjectClient is fakeObjectClient with a server-side apply that
// merges the applied object into the live one (objects key by key, anything
// else replaced) and never removes a field, so a field another manager
// applied survives an apply that leaves it out, as it does on a real API
// server. It serves kinds, gvkHardware when none are given.
func mergingObjectClient(
	t *testing.T,
	kinds ...k8sschema.GroupVersionKind,
) (*capi.ObjectClient, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	if len(kinds) == 0 {
		kinds = []k8sschema.GroupVersionKind{gvkHardware}
	}
	client, fake := fakeObjectClient(t, kinds...)
	fake.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa, ok := action.(k8stesting.PatchAction)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType {
			return false, nil, nil
		}
		applied := &unstructured.Unstructured{}
		if err := json.Unmarshal(pa.GetPatch(), &applied.Object); err != nil {
			return true, nil, err
		}
		tracker := fake.Tracker()
		existing, err := tracker.Get(pa.GetResource(), pa.GetNamespace(), pa.GetName())
		if apierrors.IsNotFound(err) {
			applied.SetUID(k8stypes.UID("uid-" + applied.GetName()))
			return true, applied, tracker.Create(pa.GetResource(), applied, pa.GetNamespace())
		}
		if err != nil {
			return true, nil, err
		}
		stored, ok := existing.(*unstructured.Unstructured)
		if !ok {
			return true, nil, fmt.Errorf("unexpected tracker object %T", existing)
		}
		live := stored.DeepCopy()
		mergeInto(live.Object, applied.Object)
		return true, live, tracker.Update(pa.GetResource(), live, pa.GetNamespace())
	})
	return client, fake
}

func mergeInto(dst, src map[string]any) {
	for k, v := range src {
		dm, dMap := dst[k].(map[string]any)
		sm, sMap := v.(map[string]any)
		if dMap && sMap {
			mergeInto(dm, sm)
			continue
		}
		dst[k] = v
	}
}

// stubObjectClient serves capi_object's connections from client.
func stubObjectClient(t *testing.T, client *capi.ObjectClient) {
	t.Helper()
	prevResource, prevImport := objectResourceClient, objectImportClient
	objectResourceClient = func(context.Context, types.Object) (*capi.ObjectClient, func(), diag.Diagnostics) {
		return client, func() {}, nil
	}
	objectImportClient = func(context.Context, connectionModel, string) (*capi.ObjectClient, func(), diag.Diagnostics) {
		return client, func() {}, nil
	}
	t.Cleanup(func() { objectResourceClient, objectImportClient = prevResource, prevImport })
}

// appliesOf lists the server-side applies the fake received, in order.
func appliesOf(fake *dynamicfake.FakeDynamicClient) []k8stesting.PatchActionImpl {
	var out []k8stesting.PatchActionImpl
	for _, a := range fake.Actions() {
		if pa, ok := a.(k8stesting.PatchActionImpl); ok &&
			pa.GetPatchType() == k8stypes.ApplyPatchType {
			out = append(out, pa)
		}
	}
	return out
}

func objectSchema(t *testing.T) resource.SchemaResponse {
	t.Helper()
	resp := resource.SchemaResponse{}
	NewObjectResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return resp
}

// hardwareSeed is a Tinkerbell Hardware's network seed: what cluster-bootstrap
// wrote once at create and the controllers own afterwards.
func hardwareSeed() map[string]any {
	return map[string]any{
		"networkInterfaces": map[string]any{
			seedMAC: map[string]any{
				"dhcp": map[string]any{"ipv4": map[string]any{"leaseTimeSeconds": int64(86400)}},
				"ipam": map[string]any{"ipv4": map[string]any{
					"address":     "10.1.40.11",
					"gateway":     "10.1.40.1",
					"prefix":      int64(24),
					"hostname":    "nuc",
					"nameservers": []any{"10.1.40.1", "1.1.1.1"},
				}},
				"netboot": map[string]any{"disabled": false},
			},
		},
	}
}

// hardwareModel is a capi_object Hardware as planned: spec and seed set,
// the computed attributes unknown.
func hardwareModel(t *testing.T, spec, seed map[string]any) objectResourceModel {
	t.Helper()
	specValue, d := dynamicFromMap(spec)
	if d.HasError() {
		t.Fatal(d)
	}
	seedValue := types.ObjectNull(objectSeedAttrTypes())
	if seed != nil {
		seedSpecValue, d := dynamicFromMap(seed)
		if d.HasError() {
			t.Fatal(d)
		}
		seedValue, d = types.ObjectValue(
			objectSeedAttrTypes(),
			map[string]attr.Value{"spec": seedSpecValue},
		)
		if d.HasError() {
			t.Fatal(d)
		}
	}
	return objectResourceModel{
		ID:             types.StringUnknown(),
		Cluster:        clusterRefValue(t, "prod", "tinkerbell", nullConnection()),
		APIVersion:     types.StringValue(gvkHardware.GroupVersion().String()),
		Kind:           types.StringValue(gvkHardware.Kind),
		ProviderType:   types.StringNull(),
		ProviderName:   types.StringNull(),
		Name:           types.StringValue("nuc"),
		Namespace:      types.StringValue("tinkerbell"),
		Labels:         types.MapNull(types.StringType),
		Annotations:    types.MapNull(types.StringType),
		Spec:           specValue,
		Seed:           seedValue,
		ForceConflicts: types.BoolValue(false),
		Wait:           types.ObjectNull(objectWaitAttrTypes()),
		Manifest:       types.StringUnknown(),
		UID:            types.StringUnknown(),
		Status:         types.DynamicUnknown(),
		LastOperation:  types.ObjectUnknown(lastOperationAttrTypes()),
		Timeouts:       timeoutsNullValue(),
	}
}

func rawOf(t *testing.T, s resource.SchemaResponse, m *objectResourceModel) tftypes.Value {
	t.Helper()
	ctx := context.Background()
	st := tfsdk.State{
		Schema: s.Schema,
		Raw:    tftypes.NewValue(s.Schema.Type().TerraformType(ctx), nil),
	}
	if d := st.Set(ctx, m); d.HasError() {
		t.Fatal(d)
	}
	return st.Raw
}

// createHardware runs capi_object's Create for a Hardware with the seed and
// returns the state it stored.
func createHardware(
	t *testing.T,
	s resource.SchemaResponse,
	spec, seed map[string]any,
) objectResourceModel {
	t.Helper()
	ctx := context.Background()
	planned := hardwareModel(t, spec, seed)
	resp := &resource.CreateResponse{State: tfsdk.State{
		Schema: s.Schema,
		Raw:    tftypes.NewValue(s.Schema.Type().TerraformType(ctx), nil),
	}}
	NewObjectResource().Create(ctx, resource.CreateRequest{
		Plan: tfsdk.Plan{Schema: s.Schema, Raw: rawOf(t, s, &planned)},
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	var created objectResourceModel
	if d := resp.State.Get(ctx, &created); d.HasError() {
		t.Fatal(d)
	}
	return created
}

func liveHardware(t *testing.T, client *capi.ObjectClient) *unstructured.Unstructured {
	t.Helper()
	live, err := client.Get(context.Background(), gvkHardware, "tinkerbell", "nuc")
	if err != nil {
		t.Fatal(err)
	}
	return live
}

func interfaceField(t *testing.T, live *unstructured.Unstructured, fields ...string) any {
	t.Helper()
	v, found, err := unstructured.NestedFieldNoCopy(
		live.Object,
		append([]string{"spec", "networkInterfaces", seedMAC}, fields...)...,
	)
	if err != nil || !found {
		t.Fatalf(
			"spec.networkInterfaces[%s].%s: found %v, %v",
			seedMAC,
			strings.Join(fields, "."),
			found,
			err,
		)
	}
	return v
}

// Create applies the object, then the seed under its own field manager,
// without forcing and with nothing but the seed's spec.
func TestObjectResource_CreateSeedsTheObject(t *testing.T) {
	client, fake := mergingObjectClient(t)
	stubObjectClient(t, client)
	s := objectSchema(t)
	created := createHardware(t, s, map[string]any{"agentID": seedMAC}, hardwareSeed())

	live := liveHardware(t, client)
	if got, _, _ := unstructured.NestedString(live.Object, "spec", "agentID"); got != seedMAC {
		t.Errorf("spec.agentID = %q, want the configured spec applied", got)
	}
	if got := interfaceField(t, live, "ipam", "ipv4", "address"); got != "10.1.40.11" {
		t.Errorf("ipam address = %v, want the seed applied", got)
	}
	if got, ok := toFloat(interfaceField(t, live, "dhcp", "ipv4", "leaseTimeSeconds")); !ok ||
		got != 86400 {
		t.Errorf("leaseTimeSeconds = %v", got)
	}

	applies := appliesOf(fake)
	if len(applies) != 2 {
		t.Fatalf("%d applies, want the object then the seed", len(applies))
	}
	if m := applies[0].GetPatchOptions().FieldManager; m != capi.DefaultFieldManager {
		t.Errorf("object applied by %q", m)
	}
	seedApply := applies[1]
	if m := seedApply.GetPatchOptions().FieldManager; m != capi.DefaultFieldManager+"/seed" {
		t.Errorf("seed applied by %q, want %s/seed", m, capi.DefaultFieldManager)
	}
	if f := seedApply.GetPatchOptions().Force; f == nil || *f {
		t.Errorf("seed applied with force %v, want false", f)
	}
	var body map[string]any
	if err := json.Unmarshal(seedApply.GetPatch(), &body); err != nil {
		t.Fatal(err)
	}
	spec, _ := body["spec"].(map[string]any)
	if _, ok := spec["agentID"]; ok || len(spec) != 1 {
		t.Errorf("seed apply spec = %v, want networkInterfaces only", spec)
	}
	if md, _ := body["metadata"].(map[string]any); md["labels"] != nil || md["annotations"] != nil {
		t.Errorf("seed apply metadata = %v, want no labels or annotations", md)
	}

	if created.Seed.IsNull() {
		t.Error("state lost the configured seed")
	}
	if created.UID.ValueString() != "uid-nuc" {
		t.Errorf("uid = %v", created.UID)
	}
}

// After create the seed is the controllers': an update applies spec only, so
// a controller's change to a seeded field stays, and Read shows it as no
// drift.
func TestObjectResource_SeedIsNeverReappliedOrCompared(t *testing.T) {
	ctx := context.Background()
	client, fake := mergingObjectClient(t)
	stubObjectClient(t, client)
	s := objectSchema(t)
	prior := createHardware(t, s, map[string]any{"agentID": seedMAC}, hardwareSeed())

	// Tinkerbell turns netboot off after provisioning; CAPT rewrites the
	// address from the IPAM claim.
	live := liveHardware(t, client)
	iface := []string{"spec", "networkInterfaces", seedMAC}
	for value, fields := range map[any][]string{
		true:         {"netboot", "disabled"},
		"10.1.40.57": {"ipam", "ipv4", "address"},
	} {
		if err := unstructured.SetNestedField(
			live.Object,
			value,
			append(slices.Clone(iface), fields...)...,
		); err != nil {
			t.Fatal(err)
		}
	}
	gvr := gvkHardware.GroupVersion().WithResource("hardwares")
	if err := fake.Tracker().Update(gvr, live, "tinkerbell"); err != nil {
		t.Fatal(err)
	}

	// Read: the seeded fields are not in spec, so nothing drifts.
	readResp := &resource.ReadResponse{
		State: tfsdk.State{Schema: s.Schema, Raw: rawOf(t, s, &prior)},
	}
	NewObjectResource().Read(ctx, resource.ReadRequest{
		State: tfsdk.State{Schema: s.Schema, Raw: rawOf(t, s, &prior)},
	}, readResp)
	if readResp.Diagnostics.HasError() {
		t.Fatal(readResp.Diagnostics)
	}
	var read objectResourceModel
	if d := readResp.State.Get(ctx, &read); d.HasError() {
		t.Fatal(d)
	}
	if !read.Spec.Equal(prior.Spec) {
		t.Errorf("read spec = %v, want %v: seeded fields are not drift", read.Spec, prior.Spec)
	}
	if !read.Seed.Equal(prior.Seed) {
		t.Errorf("read seed = %v, want the state's %v", read.Seed, prior.Seed)
	}

	// Update with a spec change and a seed change: only spec is applied.
	changedSeed := hardwareSeed()
	if err := unstructured.SetNestedField(
		changedSeed,
		int64(43200),
		"networkInterfaces", seedMAC, "dhcp", "ipv4", "leaseTimeSeconds",
	); err != nil {
		t.Fatal(err)
	}
	planned := hardwareModel(t, map[string]any{
		"agentID": seedMAC,
		"auto":    map[string]any{"enrollmentEnabled": true},
	}, changedSeed)
	planned.ID, planned.UID = prior.ID, prior.UID
	before := len(appliesOf(fake))
	plannedRaw := rawOf(t, s, &planned)
	updateResp := &resource.UpdateResponse{State: tfsdk.State{Schema: s.Schema, Raw: plannedRaw}}
	NewObjectResource().Update(ctx, resource.UpdateRequest{
		Plan:  tfsdk.Plan{Schema: s.Schema, Raw: plannedRaw},
		State: tfsdk.State{Schema: s.Schema, Raw: rawOf(t, s, &prior)},
	}, updateResp)
	if updateResp.Diagnostics.HasError() {
		t.Fatal(updateResp.Diagnostics)
	}
	for _, a := range appliesOf(fake)[before:] {
		if m := a.GetPatchOptions().FieldManager; m != capi.DefaultFieldManager {
			t.Errorf("update applied under %q: the seed is written at create only", m)
		}
	}
	live = liveHardware(t, client)
	if got := interfaceField(t, live, "netboot", "disabled"); got != true {
		t.Errorf("netboot.disabled = %v, want the controller's true kept", got)
	}
	if got := interfaceField(t, live, "ipam", "ipv4", "address"); got != "10.1.40.57" {
		t.Errorf("ipam address = %v, want the controller's 10.1.40.57 kept", got)
	}
	if got, _ := toFloat(
		interfaceField(t, live, "dhcp", "ipv4", "leaseTimeSeconds"),
	); got != 86400 {
		t.Errorf("leaseTimeSeconds = %v, want 86400: a changed seed is not applied", got)
	}
	if got, _, _ := unstructured.NestedBool(
		live.Object,
		"spec",
		"auto",
		"enrollmentEnabled",
	); !got {
		t.Error("the spec change was not applied")
	}
	var updated objectResourceModel
	if d := updateResp.State.Get(ctx, &updated); d.HasError() {
		t.Fatal(d)
	}
	if !updated.Seed.Equal(planned.Seed) {
		t.Errorf("state seed = %v, want the configured %v", updated.Seed, planned.Seed)
	}
}

// Read compares the labels and annotations the configuration names against
// the live object: a changed or removed one is drift, one a controller adds
// is not.
func TestObjectResource_ReadRefreshesLabelsAndAnnotations(t *testing.T) {
	ctx := context.Background()
	client, fake := mergingObjectClient(t)
	stubObjectClient(t, client)
	s := objectSchema(t)
	planned := hardwareModel(t, map[string]any{"agentID": seedMAC}, nil)
	planned.Labels = types.MapValueMust(types.StringType, map[string]attr.Value{
		"type": types.StringValue("cp"),
	})
	planned.Annotations = types.MapValueMust(types.StringType, map[string]attr.Value{
		"note": types.StringValue("a"),
	})
	createResp := &resource.CreateResponse{State: tfsdk.State{
		Schema: s.Schema,
		Raw:    tftypes.NewValue(s.Schema.Type().TerraformType(ctx), nil),
	}}
	NewObjectResource().Create(ctx, resource.CreateRequest{
		Plan: tfsdk.Plan{Schema: s.Schema, Raw: rawOf(t, s, &planned)},
	}, createResp)
	if createResp.Diagnostics.HasError() {
		t.Fatal(createResp.Diagnostics)
	}
	var prior objectResourceModel
	if d := createResp.State.Get(ctx, &prior); d.HasError() {
		t.Fatal(d)
	}
	if !prior.Labels.Equal(planned.Labels) || !prior.Annotations.Equal(planned.Annotations) {
		t.Fatalf("created labels = %v, annotations = %v", prior.Labels, prior.Annotations)
	}

	read := func() objectResourceModel {
		t.Helper()
		readResp := &resource.ReadResponse{
			State: tfsdk.State{Schema: s.Schema, Raw: rawOf(t, s, &prior)},
		}
		NewObjectResource().Read(ctx, resource.ReadRequest{
			State: tfsdk.State{Schema: s.Schema, Raw: rawOf(t, s, &prior)},
		}, readResp)
		if readResp.Diagnostics.HasError() {
			t.Fatal(readResp.Diagnostics)
		}
		var out objectResourceModel
		if d := readResp.State.Get(ctx, &out); d.HasError() {
			t.Fatal(d)
		}
		return out
	}

	// A controller adds a label of its own: no drift.
	live := liveHardware(t, client)
	labels := live.GetLabels()
	labels[capi.HardwareOwnerNameLabel] = "prod-workers-abc"
	live.SetLabels(labels)
	gvr := gvkHardware.GroupVersion().WithResource("hardwares")
	if err := fake.Tracker().Update(gvr, live, "tinkerbell"); err != nil {
		t.Fatal(err)
	}
	got := read()
	if !got.Labels.Equal(prior.Labels) || !got.Annotations.Equal(prior.Annotations) {
		t.Errorf("read labels = %v, annotations = %v: a controller's label is not drift",
			got.Labels, got.Annotations)
	}

	// kubectl relabels the object and strips the annotation: both drift.
	live = liveHardware(t, client)
	labels = live.GetLabels()
	labels["type"] = "worker"
	live.SetLabels(labels)
	live.SetAnnotations(nil)
	if err := fake.Tracker().Update(gvr, live, "tinkerbell"); err != nil {
		t.Fatal(err)
	}
	got = read()
	wantLabels := types.MapValueMust(types.StringType, map[string]attr.Value{
		"type": types.StringValue("worker"),
	})
	if !got.Labels.Equal(wantLabels) {
		t.Errorf("read labels = %v, want %v", got.Labels, wantLabels)
	}
	if got.Annotations.IsNull() || len(got.Annotations.Elements()) != 0 {
		t.Errorf("read annotations = %v, want the configured key gone", got.Annotations)
	}
}

// An import binds the live object, seeded fields and all, and records no
// seed: the object was created by something else.
func TestObjectResource_ImportLeavesSeedNull(t *testing.T) {
	ctx := context.Background()
	t.Setenv("KUBE_CONFIG_PATH", importKubeconfig)
	client, _ := mergingObjectClient(t)
	stubObjectClient(t, client)
	live := newObject(gvkHardware, "tinkerbell", "nuc", nil, nil)
	live.Object["spec"] = hardwareSeed()
	if _, err := client.Apply(ctx, live, false); err != nil {
		t.Fatal(err)
	}

	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.ImportResourceState(ctx, &tfprotov6.ImportResourceStateRequest{
		TypeName: "capi_object",
		ID:       "Hardware.tinkerbell.org:tinkerbell/nuc",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("import: %s: %s", d.Summary, d.Detail)
		}
	}
	if len(resp.ImportedResources) != 1 {
		t.Fatalf("imported = %+v", resp.ImportedResources)
	}
	s := objectSchema(t)
	state, err := resp.ImportedResources[0].State.Unmarshal(s.Schema.Type().TerraformType(ctx))
	if err != nil {
		t.Fatal(err)
	}
	var attrs map[string]tftypes.Value
	if err := state.As(&attrs); err != nil {
		t.Fatal(err)
	}
	if !attrs["seed"].IsNull() || !attrs["spec"].IsNull() {
		t.Errorf("seed = %v, spec = %v: an import copies neither", attrs["seed"], attrs["spec"])
	}
	if !attrs["labels"].IsNull() || !attrs["annotations"].IsNull() {
		t.Errorf(
			"labels = %v, annotations = %v: an import names no keys to compare",
			attrs["labels"],
			attrs["annotations"],
		)
	}
}

// States written before seed existed (version 0 through the upgrader, and
// version 1 as stored) read with seed null.
func TestObjectResource_UpgradeStateLeavesSeedNull(t *testing.T) {
	ctx := context.Background()
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	s := objectSchema(t)
	for version, raw := range map[int64]string{
		0: `{"cluster":"prod","id":"Hardware:tinkerbell/nuc","api_version":"tinkerbell.org/v1alpha2",` +
			`"kind":"Hardware","name":"nuc","namespace":"tinkerbell","force_conflicts":false,"uid":"u-1"}`,
		1: `{"cluster":{"name":"prod","namespace":"tinkerbell","connection":null},` +
			`"id":"Hardware:tinkerbell/nuc","api_version":"tinkerbell.org/v1alpha2",` +
			`"kind":"Hardware","name":"nuc","namespace":"tinkerbell","force_conflicts":false,"uid":"u-1"}`,
	} {
		resp, err := server.UpgradeResourceState(ctx, &tfprotov6.UpgradeResourceStateRequest{
			TypeName: "capi_object",
			Version:  version,
			RawState: &tfprotov6.RawState{JSON: []byte(raw)},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range resp.Diagnostics {
			if d.Severity == tfprotov6.DiagnosticSeverityError {
				t.Fatalf("version %d: %s: %s", version, d.Summary, d.Detail)
			}
		}
		state, err := resp.UpgradedState.Unmarshal(s.Schema.Type().TerraformType(ctx))
		if err != nil {
			t.Fatal(err)
		}
		var attrs map[string]tftypes.Value
		if err := state.As(&attrs); err != nil {
			t.Fatal(err)
		}
		if !attrs["seed"].IsNull() {
			t.Errorf("version %d: seed = %v, want null", version, attrs["seed"])
		}
	}
}

// A field in both spec and seed.spec would be co-owned by two managers, and
// the next change to it in spec would conflict: refused at validate.
func TestObjectResource_ValidateConfigRefusesOverlap(t *testing.T) {
	ctx := context.Background()
	s := objectSchema(t)
	validate := func(spec map[string]any) diag.Diagnostics {
		m := hardwareModel(t, spec, hardwareSeed())
		m.ID, m.Manifest, m.UID, m.Status = types.StringNull(), types.StringNull(),
			types.StringNull(), types.DynamicNull()
		m.LastOperation = lastOperationNull()
		resp := &resource.ValidateConfigResponse{}
		(&objectResource{}).ValidateConfig(
			ctx,
			resource.ValidateConfigRequest{
				Config: tfsdk.Config{Schema: s.Schema, Raw: rawOf(t, s, &m)},
			},
			resp,
		)
		return resp.Diagnostics
	}

	if d := validate(map[string]any{
		"agentID": seedMAC,
		"networkInterfaces": map[string]any{
			"aa:bb:cc:dd:ee:02": map[string]any{"netboot": map[string]any{"disabled": true}},
		},
	}); d.HasError() {
		t.Errorf("disjoint fields refused: %v", d)
	}
	d := validate(map[string]any{
		"networkInterfaces": map[string]any{
			seedMAC: map[string]any{"netboot": map[string]any{"disabled": true}},
		},
	})
	if !d.HasError() ||
		!strings.Contains(d[0].Detail(), "spec.networkInterfaces."+seedMAC+".netboot.disabled") {
		t.Errorf("diags = %v, want the overlapping field named", d)
	}
}

func TestOverlappingFields(t *testing.T) {
	a := map[string]any{
		"x": map[string]any{"y": 1, "z": map[string]any{"w": "a"}},
		"l": []any{1},
		"o": "only a",
	}
	b := map[string]any{
		"x": map[string]any{"y": 2, "z": map[string]any{"v": "b"}},
		"l": []any{2},
		"p": "only b",
	}
	if got, want := overlappingFields(
		a,
		b,
		"spec",
	), []string{
		"spec.l",
		"spec.x.y",
	}; !reflect.DeepEqual(
		got,
		want,
	) {
		t.Errorf("overlappingFields = %v, want %v", got, want)
	}
}
