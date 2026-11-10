// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestTakeOverAfterImport(t *testing.T) {
	ctx := context.Background()
	private := fakePrivate{}
	if report, d := takeOverAfterImport(ctx, private); d.HasError() || report != nil {
		t.Fatalf(
			"report = %v, diags = %v: an update that follows no import takes nothing",
			report,
			d,
		)
	}
	if d := markImported(ctx, private); d.HasError() {
		t.Fatal(d)
	}
	report, d := takeOverAfterImport(ctx, private)
	if d.HasError() || report == nil {
		t.Fatalf("report = %v, diags = %v: the first update after an import takes over", report, d)
	}
	if d := clearImportMarker(ctx, private); d.HasError() {
		t.Fatal(d)
	}
	if report, _ := takeOverAfterImport(ctx, private); report != nil {
		t.Error("the update after that takes nothing")
	}
}

func TestAddTakeOverWarning(t *testing.T) {
	ctx := context.Background()
	var diags diag.Diagnostics
	addTakeOverWarning(ctx, &diags, &capi.TakeOverReport{})
	addTakeOverWarnings(ctx, &diags, "", "")
	if diags.WarningsCount() != 0 {
		t.Errorf("warned with nothing taken: %v", diags)
	}

	addTakeOverWarnings(ctx, &diags, "Cluster tinkerbell/talos from terraform", "")
	if diags.WarningsCount() != 1 ||
		!strings.Contains(diags[0].Detail(), "Cluster tinkerbell/talos from terraform") {
		t.Errorf("diags = %v, want one warning naming the Cluster and the old manager", diags)
	}

	// Nothing taken, but a manager at another API version keeps its share:
	// the user is told, so the leftover fields are not a surprise later.
	diags = nil
	op := capi.NewOperation()
	skipped := "Cluster tinkerbell/talos: terraform at cluster.x-k8s.io/v1beta1 " +
		"(this provider applies at cluster.x-k8s.io/v1beta2)"
	addTakeOverWarnings(capi.WithOperation(ctx, op), &diags, "", skipped)
	if diags.WarningsCount() != 1 || !strings.Contains(diags[0].Detail(), skipped) ||
		!strings.Contains(diags[0].Summary(), "still owned") {
		t.Errorf("diags = %v, want one warning naming the skipped manager", diags)
	}
	if ev := op.Record().Events; len(ev) != 1 || ev[0].Reason != "FieldsNotTakenOver" {
		t.Errorf("events = %+v, want FieldsNotTakenOver", ev)
	}

	// Both at once: two warnings.
	diags = nil
	addTakeOverWarnings(ctx, &diags, "ConfigMap tinkerbell/pool from terraform", skipped)
	if diags.WarningsCount() != 2 {
		t.Errorf("diags = %v, want a warning for each", diags)
	}
}

// fakeObjectClient is an object client on client-go's fake dynamic client
// serving kinds (namespaced, their versions preferred for a lookup by group
// and kind), with server-side apply reduced to create or replace.
func fakeObjectClient(
	t *testing.T,
	kinds ...schema.GroupVersionKind,
) (*capi.ObjectClient, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	var versions []schema.GroupVersion
	for _, gvk := range kinds {
		versions = append(versions, gvk.GroupVersion())
	}
	mapper := meta.NewDefaultRESTMapper(versions)
	listKinds := map[schema.GroupVersionResource]string{}
	for _, gvk := range kinds {
		gvr := gvk.GroupVersion().WithResource(strings.ToLower(gvk.Kind) + "s")
		mapper.AddSpecific(
			gvk,
			gvr,
			gvk.GroupVersion().WithResource(strings.ToLower(gvk.Kind)),
			meta.RESTScopeNamespace,
		)
		listKinds[gvr] = gvk.Kind + "List"
	}
	fake := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	fake.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa, ok := action.(k8stesting.PatchAction)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType {
			return false, nil, nil
		}
		obj := &unstructured.Unstructured{}
		if err := json.Unmarshal(pa.GetPatch(), &obj.Object); err != nil {
			return true, nil, err
		}
		tracker := fake.Tracker()
		if _, err := tracker.Get(
			pa.GetResource(),
			pa.GetNamespace(),
			pa.GetName(),
		); apierrors.IsNotFound(
			err,
		) {
			return true, obj, tracker.Create(pa.GetResource(), obj, pa.GetNamespace())
		}
		return true, obj, tracker.Update(pa.GetResource(), obj, pa.GetNamespace())
	})
	return capi.NewObjectClientFor(
		&capi.Cluster{Name: "mgmt"},
		fake,
		mapper,
		nil,
		capi.DefaultFieldManager,
	), fake
}

// The first update after a node group's import re-applies the entry as the
// import read it, under the group's own manager and without forcing.
func TestAdoptNodeGroup_TopologyEntry(t *testing.T) {
	clusterGVK := schema.GroupVersionKind{
		Group:   "cluster.x-k8s.io",
		Version: "v1beta2",
		Kind:    "Cluster",
	}
	client, fake := fakeObjectClient(t, clusterGVK)
	in := nodeGroupInputs{
		Cluster:     "talos",
		Namespace:   "tinkerbell",
		Name:        "amd64",
		CoreVersion: "v1beta2",
		Class:       "amd64",
		Variables:   map[string]any{"workerStrategicPatches": []any{}},
	}

	if err := adoptNodeGroup(
		context.Background(),
		client.WithTakeOver(nil),
		nil,
		in,
		nil,
	); err != nil {
		t.Fatal(err)
	}
	var applies []k8stesting.PatchActionImpl
	for _, a := range fake.Actions() {
		if pa, ok := a.(k8stesting.PatchActionImpl); ok &&
			pa.GetPatchType() == k8stypes.ApplyPatchType {
			applies = append(applies, pa)
		}
	}
	if len(applies) != 1 {
		t.Fatalf("%d applies, want the one topology entry", len(applies))
	}
	pa := applies[0]
	if pa.GetName() != "talos" || pa.PatchOptions.FieldManager != nodeGroupFieldManager("amd64") {
		t.Errorf(
			"applied %s as %q, want the Cluster as the group's manager",
			pa.GetName(),
			pa.PatchOptions.FieldManager,
		)
	}
	if pa.PatchOptions.Force == nil || *pa.PatchOptions.Force {
		t.Error("re-applied with force: an imported entry that no longer matches must conflict")
	}
	if !strings.Contains(string(pa.GetPatch()), `"name":"amd64"`) {
		t.Errorf("patch %s does not carry the entry", pa.GetPatch())
	}
}
