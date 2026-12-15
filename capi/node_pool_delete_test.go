// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

var (
	gvrMD = schema.GroupVersionResource{
		Group:    "cluster.x-k8s.io",
		Version:  "v1beta2",
		Resource: "machinedeployments",
	}
	gvrHardware = schema.GroupVersionResource{
		Group:    "tinkerbell.org",
		Version:  "v1alpha2",
		Resource: "hardwares",
	}
	gvrSecret = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
)

// removeOnEmptyApply makes an apply of an empty worker list by the amd64
// pool's manager remove the pool's entry, as server-side apply does for the list
// item that manager alone owns; the topology controller then deletes the
// realised MachineDeployment.
func removeOnEmptyApply(fake *dynamicfake.FakeDynamicClient) {
	const pool = "amd64"
	fake.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa, ok := action.(k8stesting.PatchActionImpl)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType {
			return false, nil, nil
		}
		obj := &unstructured.Unstructured{}
		if err := json.Unmarshal(pa.GetPatch(), &obj.Object); err != nil {
			return true, nil, err
		}
		var fields []string
		key := "name"
		switch obj.GetKind() {
		case "Cluster":
			fields = []string{"spec", "topology", "workers", "machineDeployments"}
		case "ClusterClass":
			fields, key = []string{"spec", "workers", "machineDeployments"}, "class"
		default:
			return false, nil, nil
		}
		if items, ok, _ := unstructured.NestedSlice(obj.Object, fields...); !ok || len(items) > 0 {
			return false, nil, nil
		}
		stored, err := fake.Tracker().Get(pa.GetResource(), pa.GetNamespace(), pa.GetName())
		if err != nil {
			return true, nil, err
		}
		u, _ := stored.(*unstructured.Unstructured)
		items, _, _ := unstructured.NestedSlice(u.Object, fields...)
		items = slices.DeleteFunc(items, func(item any) bool {
			m, _ := item.(map[string]any)
			return m[key] == pool
		})
		_ = unstructured.SetNestedSlice(u.Object, items, fields...)
		if obj.GetKind() == "Cluster" {
			_ = fake.Tracker().Delete(gvrMD, "tinkerbell", "talos-"+pool+"-abcde")
		}
		return true, u, fake.Tracker().Update(pa.GetResource(), u, pa.GetNamespace())
	})
}

// poolHardware seeds a Hardware and its BMC Secret applied by managers.
func poolHardware(
	t *testing.T,
	fake *dynamicfake.FakeDynamicClient,
	name string,
	managers ...string,
) {
	t.Helper()
	var entries []meta_v1.ManagedFieldsEntry
	for _, m := range managers {
		entries = append(entries, meta_v1.ManagedFieldsEntry{
			Manager: m, Operation: meta_v1.ManagedFieldsOperationApply,
			APIVersion: "tinkerbell.org/v1alpha2", FieldsType: "FieldsV1",
			FieldsV1: meta_v1.NewFieldsV1(`{"f:spec":{"f:agentID":{}}}`),
		})
	}
	hw := &unstructured.Unstructured{
		Object: map[string]any{"spec": map[string]any{"agentID": "aa"}},
	}
	hw.SetAPIVersion("tinkerbell.org/v1alpha2")
	hw.SetKind("Hardware")
	hw.SetNamespace("tinkerbell")
	hw.SetName(name)
	hw.SetResourceVersion("1")
	hw.SetManagedFields(entries)
	if err := fake.Tracker().Create(gvrHardware, hw, "tinkerbell"); err != nil {
		t.Fatal(err)
	}
	secret := &unstructured.Unstructured{Object: map[string]any{}}
	secret.SetAPIVersion("v1")
	secret.SetKind("Secret")
	secret.SetNamespace("tinkerbell")
	secret.SetName(capi.StackBMCSecretName(name))
	secret.SetResourceVersion("1")
	secret.SetManagedFields(slices.Clone(entries))
	if err := fake.Tracker().Create(gvrSecret, secret, "tinkerbell"); err != nil {
		t.Fatal(err)
	}
}

// steps names the fake's actions that matter to the delete order.
func steps(fake *dynamicfake.FakeDynamicClient) []string {
	var out []string
	for _, a := range fake.Actions() {
		switch act := a.(type) {
		case k8stesting.PatchActionImpl:
			if act.GetPatchType() == k8stypes.ApplyPatchType {
				out = append(out, "apply "+act.GetResource().Resource)
			}
		case k8stesting.DeleteActionImpl:
			out = append(out, "delete "+act.GetResource().Resource+" "+act.GetName())
		case k8stesting.GetActionImpl:
			if act.GetResource().Resource == "machinedeployments" {
				out = append(out, "wait machinedeployments")
			}
		}
	}
	return out
}

func indexOf(t *testing.T, list []string, prefix string) int {
	t.Helper()
	for i, s := range list {
		if strings.HasPrefix(s, prefix) {
			return i
		}
	}
	t.Fatalf("no %q in %v", prefix, list)
	return -1
}

func TestNodePoolDelete_Order(t *testing.T) {
	client, _, fake := talosPoolClient(t)
	removeOnEmptyApply(fake)
	poolHardware(t, fake, "talos-x", nodePoolFieldManager("amd64"))
	in := amd64PoolInputs()
	in.Machines = []capi.StackMachine{{Name: "talos-x", MAC: "aa:bb:cc:dd:ee:ff"}}
	fake.ClearActions()
	if err := (&nodePoolResource{}).delete(
		context.Background(),
		client,
		in,
		"talos-amd64-abcde",
		&templateRecord{},
	); err != nil {
		t.Fatal(err)
	}
	got := steps(fake)
	order := []string{
		"apply clusters",
		"wait machinedeployments",
		"apply clusterclasss",
		"delete tinkerbellmachinetemplates talos-workers-amd64-aa8364a9",
		"delete talosconfigtemplates talos-workers-amd64-881530ab",
		"delete hardwares talos-x",
		"delete secrets talos-x-auth",
	}
	last := -1
	for _, step := range order {
		i := indexOf(t, got, step)
		if i < last {
			t.Errorf("%q comes before an earlier step: %v", step, got)
		}
		last = i
	}
}

// Review Focus 1: a Hardware another pool also applies is released, never
// deleted, by a pool's delete and by an update that drops the machine.
func TestNodePool_DeleteSkipsHardwareAnotherPoolOwns(t *testing.T) {
	client, _, fake := talosPoolClient(t)
	removeOnEmptyApply(fake)
	poolHardware(t, fake, "talos-x", nodePoolFieldManager("amd64"), nodePoolFieldManager("b"))
	in := amd64PoolInputs()
	in.Machines = []capi.StackMachine{{Name: "talos-x", MAC: "aa:bb:cc:dd:ee:ff"}}
	if err := (&nodePoolResource{}).delete(
		context.Background(),
		client,
		in,
		"talos-amd64-abcde",
		&templateRecord{},
	); err != nil {
		t.Fatal(err)
	}
	stored, err := fake.Tracker().Get(gvrHardware, "tinkerbell", "talos-x")
	if err != nil {
		t.Fatalf("pool a deleted the Hardware pool b applies: %v", err)
	}
	hw, _ := stored.(*unstructured.Unstructured)
	for _, e := range hw.GetManagedFields() {
		if e.Manager == nodePoolFieldManager("amd64") {
			t.Error("pool a's fields were not released")
		}
	}

	// An update that drops the machine does the same.
	client, _, fake = talosPoolClient(t)
	poolHardware(t, fake, "talos-y", nodePoolFieldManager("amd64"), nodePoolFieldManager("b"))
	poolHardware(t, fake, "talos-z", nodePoolFieldManager("amd64"))
	in = amd64PoolInputs()
	in.Dropped = []string{"talos-y", "talos-z"}
	if _, err := (&nodePoolResource{}).apply(
		context.Background(),
		client,
		in,
		&templateRecord{},
		nil,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := fake.Tracker().Get(gvrHardware, "tinkerbell", "talos-y"); err != nil {
		t.Errorf("the update deleted the Hardware pool b applies: %v", err)
	}
	if _, err := fake.Tracker().Get(gvrHardware, "tinkerbell", "talos-z"); err == nil {
		t.Error("the update kept the Hardware it alone applied")
	}
}

// A destroy that cannot reach the cluster is an error, never a silent drop
// of state.
func TestNodePoolDelete_UnreachableClusterErrors(t *testing.T) {
	prev := openObjectClient
	t.Cleanup(func() { openObjectClient = prev })
	openObjectClient = func(context.Context, types.Object) (*capi.ObjectClient, func(), diag.Diagnostics) {
		var d diag.Diagnostics
		d.AddError("Connecting to the cluster", "connection refused")
		return nil, func() {}, d
	}
	s := schemaOf(t, NewNodePoolResource())
	m := nullNodePoolModel()
	m.Name = types.StringValue("amd64")
	m.Class = types.StringValue("amd64")
	m.Cluster = clusterRefValue(t, "talos", "tinkerbell", "x")
	diags := deleteViaServer(t, "capi_node_pool", s, modelRaw(t, s, &m))
	if len(diags) == 0 || !strings.Contains(fmt.Sprint(diags[0].Detail), "connection refused") {
		t.Errorf("diagnostics = %v, want the connection error", diags)
	}
}

// An update that drops a machine CAPT still has claimed (a Machine runs on
// it) leaves its Hardware and BMC Secret and fails, naming the claim; the
// topology entry, which carries the lower replica count, is applied first,
// so the next apply removes the machine once the scale-down frees it.
func TestNodePool_UpdateKeepsClaimedHardware(t *testing.T) {
	client, applies, fake := talosPoolClient(t)
	poolHardware(t, fake, "talos-z", nodePoolFieldManager("amd64"))
	stored, err := fake.Tracker().Get(gvrHardware, "tinkerbell", "talos-z")
	if err != nil {
		t.Fatal(err)
	}
	hw, _ := stored.(*unstructured.Unstructured)
	hw.SetLabels(map[string]string{"v1alpha1.tinkerbell.org/ownerName": "talos-amd64-x9"})
	if err := fake.Tracker().Update(gvrHardware, hw, "tinkerbell"); err != nil {
		t.Fatal(err)
	}
	in := amd64PoolInputs()
	in.Dropped = []string{"talos-z"}
	_, err = (&nodePoolResource{}).apply(context.Background(), client, in, &templateRecord{}, nil)
	if err == nil || !strings.Contains(err.Error(), "talos-amd64-x9") {
		t.Fatalf("err = %v, want the claim named", err)
	}
	if _, err := fake.Tracker().Get(gvrHardware, "tinkerbell", "talos-z"); err != nil {
		t.Errorf("the claimed Hardware was deleted: %v", err)
	}
	if _, err := fake.Tracker().Get(gvrSecret, "tinkerbell", "talos-z-auth"); err != nil {
		t.Errorf("the claimed machine's BMC Secret was deleted: %v", err)
	}
	if len(poolAppliesOf(*applies, "Cluster")) == 0 {
		t.Error("the topology entry was not applied before the machines were removed")
	}
}

var gvrClusterClass = schema.GroupVersionResource{
	Group:    "cluster.x-k8s.io",
	Version:  "v1beta2",
	Resource: "clusterclasss",
}

// editClassEntries rewrites the worker class entries of the fixture's
// ClusterClass talos.
func editClassEntries(
	t *testing.T,
	fake *dynamicfake.FakeDynamicClient,
	edit func([]any) []any,
) {
	t.Helper()
	stored, err := fake.Tracker().Get(gvrClusterClass, "tinkerbell", "talos")
	if err != nil {
		t.Fatal(err)
	}
	class, _ := stored.(*unstructured.Unstructured)
	entries, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	if err := unstructured.SetNestedSlice(
		class.Object, edit(entries), "spec", "workers", "machineDeployments",
	); err != nil {
		t.Fatal(err)
	}
	if err := fake.Tracker().Update(gvrClusterClass, class, "tinkerbell"); err != nil {
		t.Fatal(err)
	}
}

// The last pool's delete leaves the placeholder in its place, in the same
// apply: the ClusterClass webhook refuses the stack's "*" worker patches on
// a class with no worker class.
func TestNodePoolDelete_LastPoolLeavesThePlaceholder(t *testing.T) {
	client, applies, fake := talosPoolClient(t)
	removeOnEmptyApply(fake)
	editClassEntries(t, fake, func(entries []any) []any {
		return slices.DeleteFunc(entries, func(e any) bool {
			m, _ := e.(map[string]any)
			return m["class"] != "amd64"
		})
	})
	// Server-side apply drops the entry the pool's manager, its only owner,
	// stops applying; the recording reactor then merges what it applied.
	fake.PrependReactor(
		"patch",
		"clusterclasss",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			pa, ok := action.(k8stesting.PatchActionImpl)
			if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType {
				return false, nil, nil
			}
			editClassEntries(t, fake, func(entries []any) []any {
				return slices.DeleteFunc(entries, func(e any) bool {
					m, _ := e.(map[string]any)
					return m["class"] == "amd64"
				})
			})
			return false, nil, nil
		},
	)
	if err := (&nodePoolResource{}).delete(
		context.Background(), client, amd64PoolInputs(), "talos-amd64-abcde", &templateRecord{},
	); err != nil {
		t.Fatal(err)
	}
	class := poolAppliesOf(*applies, "ClusterClass")
	if len(class) != 1 {
		t.Fatalf("ClusterClass applies = %d", len(class))
	}
	entries := entriesOf(class[0].Object, "spec", "workers", "machineDeployments")
	if len(entries) != 1 || entryField(entries[0], "class") != capi.PlaceholderWorkerClass {
		t.Fatalf("the last pool's class apply carries %v, want the placeholder alone", entries)
	}
	for _, kind := range []string{"TinkerbellMachineTemplate", "TalosConfigTemplate"} {
		templates := poolAppliesOf(*applies, kind)
		if len(templates) != 1 ||
			!strings.HasPrefix(templates[0].Object.GetName(), "talos-capi-placeholder-") {
			t.Errorf("%s applies = %d, want the placeholder's", kind, len(templates))
		}
	}
}

// A delete that leaves another worker class adds no placeholder.
func TestNodePoolDelete_OtherClassesNeedNoPlaceholder(t *testing.T) {
	client, applies, fake := talosPoolClient(t)
	removeOnEmptyApply(fake)
	if err := (&nodePoolResource{}).delete(
		context.Background(), client, amd64PoolInputs(), "talos-amd64-abcde", &templateRecord{},
	); err != nil {
		t.Fatal(err)
	}
	for _, a := range poolAppliesOf(*applies, "ClusterClass") {
		if entries := entriesOf(
			a.Object,
			"spec",
			"workers",
			"machineDeployments",
		); len(
			entries,
		) != 0 {
			t.Errorf("class apply carries %v, want no entry", entries)
		}
	}
	for _, kind := range []string{"TinkerbellMachineTemplate", "TalosConfigTemplate"} {
		if n := len(poolAppliesOf(*applies, kind)); n != 0 {
			t.Errorf("%s applies = %d, want none", kind, n)
		}
	}
}
