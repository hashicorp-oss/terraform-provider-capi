// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func fieldsEntry(
	t *testing.T,
	manager string,
	op meta_v1.ManagedFieldsOperationType,
	apiVersion, fields string,
) meta_v1.ManagedFieldsEntry {
	t.Helper()
	if !json.Valid([]byte(fields)) {
		t.Fatalf("invalid field set for %s: %s", manager, fields)
	}
	return meta_v1.ManagedFieldsEntry{
		Manager:    manager,
		Operation:  op,
		APIVersion: apiVersion,
		FieldsType: "FieldsV1",
		FieldsV1:   meta_v1.NewFieldsV1(fields),
	}
}

func entryFields(t *testing.T, entries []meta_v1.ManagedFieldsEntry, manager string) any {
	t.Helper()
	for _, e := range entries {
		if e.Manager != manager {
			continue
		}
		var fields any
		if err := json.Unmarshal(e.FieldsV1.GetRawBytes(), &fields); err != nil {
			t.Fatalf("decoding %s's fields: %v", manager, err)
		}
		return fields
	}
	return nil
}

func decodeJSON(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("decoding %s: %v", s, err)
	}
	return v
}

const (
	clusterV1beta2 = "cluster.x-k8s.io/v1beta2"
	ours           = `{"f:spec":{"f:topology":{"f:version":{},"f:variables":{"k:{\"name\":\"a\"}":{".":{},"f:name":{},"f:value":{}}}}}}`
)

func TestTakeOverEntries_StripsWhatThisManagerOwns(t *testing.T) {
	entries := []meta_v1.ManagedFieldsEntry{
		fieldsEntry(
			t,
			DefaultFieldManager,
			meta_v1.ManagedFieldsOperationApply,
			clusterV1beta2,
			ours,
		),
		// The old tool: the same version and variable (with a child this
		// manager does not set), a worker entry and a label of its own.
		fieldsEntry(t, "terraform", meta_v1.ManagedFieldsOperationApply, clusterV1beta2,
			`{"f:metadata":{"f:labels":{"f:team":{}}},"f:spec":{"f:topology":{"f:version":{},`+
				`"f:variables":{"k:{\"name\":\"a\"}":{".":{},"f:name":{},"f:value":{},"f:extra":{}}},`+
				`"f:workers":{"f:machineDeployments":{"k:{\"name\":\"md\"}":{".":{},"f:name":{}}}}}}}`),
	}

	got, taken, skipped, changed, err := takeOverEntries(entries, DefaultFieldManager)
	if err != nil {
		t.Fatal(err)
	}
	if !changed || !reflect.DeepEqual(taken, []string{"terraform"}) || len(skipped) != 0 {
		t.Fatalf(
			"changed = %v, taken = %v, skipped = %v; want true, [terraform], none",
			changed,
			taken,
			skipped,
		)
	}
	want := decodeJSON(t,
		`{"f:metadata":{"f:labels":{"f:team":{}}},"f:spec":{"f:topology":{`+
			`"f:workers":{"f:machineDeployments":{"k:{\"name\":\"md\"}":{".":{},"f:name":{}}}}}}}`)
	if got := entryFields(t, got, "terraform"); !reflect.DeepEqual(got, want) {
		t.Errorf(
			"terraform keeps %v, want %v: the version and the whole variable item go, the rest stays",
			got,
			want,
		)
	}
	if got := entryFields(
		t,
		got,
		DefaultFieldManager,
	); !reflect.DeepEqual(
		got,
		decodeJSON(t, ours),
	) {
		t.Errorf("this manager's own entry changed: %v", got)
	}
}

func TestTakeOverEntries_LeavesOtherOwnersAlone(t *testing.T) {
	overlap := `{"f:spec":{"f:topology":{"f:version":{}}}}`
	entries := []meta_v1.ManagedFieldsEntry{
		fieldsEntry(
			t,
			DefaultFieldManager,
			meta_v1.ManagedFieldsOperationApply,
			clusterV1beta2,
			ours,
		),
		// A controller writing with plain updates.
		fieldsEntry(t, "manager", meta_v1.ManagedFieldsOperationUpdate, clusterV1beta2, overlap),
		// Another API version: its field paths are not comparable here.
		fieldsEntry(
			t,
			"terraform",
			meta_v1.ManagedFieldsOperationApply,
			"cluster.x-k8s.io/v1beta1",
			overlap,
		),
		// This provider's own node-group manager.
		fieldsEntry(
			t,
			DefaultFieldManager+"/machine-deployment/md",
			meta_v1.ManagedFieldsOperationApply,
			clusterV1beta2,
			overlap,
		),
		// capi_object's seed manager: fields written once at create, which
		// a takeover must never strip.
		fieldsEntry(
			t,
			DefaultFieldManager+"/seed",
			meta_v1.ManagedFieldsOperationApply,
			clusterV1beta2,
			overlap,
		),
	}
	status := fieldsEntry(t, "other", meta_v1.ManagedFieldsOperationApply, clusterV1beta2, overlap)
	status.Subresource = "status"
	entries = append(entries, status)

	got, taken, skipped, changed, err := takeOverEntries(entries, DefaultFieldManager)
	if err != nil {
		t.Fatal(err)
	}
	if changed || len(taken) != 0 || !reflect.DeepEqual(got, entries) {
		t.Errorf("changed = %v, taken = %v: update managers, another version, the status "+
			"subresource and this provider's own managers keep their fields", changed, taken)
	}
	// Only the applying manager at another version is reported: it keeps
	// a share this provider cannot compare, which the user should know.
	want := []skippedManager{{
		Manager:    "terraform",
		APIVersion: "cluster.x-k8s.io/v1beta1",
		AppliedAt:  clusterV1beta2,
	}}
	if !reflect.DeepEqual(skipped, want) {
		t.Errorf("skipped = %+v, want %+v", skipped, want)
	}
}

func TestTakeOverEntries_DropsAManagerLeftWithNothing(t *testing.T) {
	entries := []meta_v1.ManagedFieldsEntry{
		fieldsEntry(
			t,
			DefaultFieldManager,
			meta_v1.ManagedFieldsOperationApply,
			clusterV1beta2,
			ours,
		),
		fieldsEntry(t, "terraform", meta_v1.ManagedFieldsOperationApply, clusterV1beta2,
			`{"f:spec":{"f:topology":{"f:version":{}}}}`),
	}
	got, taken, _, changed, err := takeOverEntries(entries, DefaultFieldManager)
	if err != nil {
		t.Fatal(err)
	}
	if !changed || !reflect.DeepEqual(taken, []string{"terraform"}) || len(got) != 1 ||
		got[0].Manager != DefaultFieldManager {
		t.Errorf(
			"got %d entries, taken %v: a manager left owning nothing is dropped",
			len(got),
			taken,
		)
	}
}

func TestTakeOverEntries_NothingBeforeThisManagerApplied(t *testing.T) {
	entries := []meta_v1.ManagedFieldsEntry{
		fieldsEntry(t, "terraform", meta_v1.ManagedFieldsOperationApply, clusterV1beta2, ours),
	}
	_, taken, skipped, changed, err := takeOverEntries(entries, DefaultFieldManager)
	if err != nil || changed || len(taken) != 0 || len(skipped) != 0 {
		t.Errorf("changed = %v, taken = %v, err = %v; want no change", changed, taken, err)
	}
}

var gvkTestCluster = schema.GroupVersionKind{
	Group:   "cluster.x-k8s.io",
	Version: "v1beta2",
	Kind:    "Cluster",
}

func coOwnedCluster(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	obj := testObject(gvkTestCluster, "talos", map[string]any{
		"topology": map[string]any{"version": "v1.37.0"},
	})
	obj.SetResourceVersion("7")
	obj.SetManagedFields([]meta_v1.ManagedFieldsEntry{
		fieldsEntry(t, "test-manager", meta_v1.ManagedFieldsOperationApply, clusterV1beta2,
			`{"f:spec":{"f:topology":{"f:version":{}}}}`),
		fieldsEntry(t, "terraform", meta_v1.ManagedFieldsOperationApply, clusterV1beta2,
			`{"f:spec":{"f:topology":{"f:version":{},"f:classRef":{}}}}`),
	})
	return obj
}

// storedFields is what the old tool, "terraform", owns on the stored Cluster.
func storedFields(t *testing.T, client *ObjectClient) any {
	t.Helper()
	live, err := client.Get(context.Background(), gvkTestCluster, "capi", "talos")
	if err != nil {
		t.Fatal(err)
	}
	return entryFields(t, live.GetManagedFields(), "terraform")
}

func TestObjectClient_TakeOver(t *testing.T) {
	client, _ := newFakeObjectClient(t, coOwnedCluster(t))

	taken, err := client.TakeOver(context.Background(), gvkTestCluster, "capi", "talos")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(taken, []string{"terraform"}) {
		t.Errorf("taken = %v, want [terraform]", taken)
	}
	want := decodeJSON(t, `{"f:spec":{"f:topology":{"f:classRef":{}}}}`)
	if got := storedFields(t, client); !reflect.DeepEqual(got, want) {
		t.Errorf("terraform keeps %v, want %v", got, want)
	}
}

func TestObjectClient_ApplyTakesOverInTakeOverMode(t *testing.T) {
	client, _ := newFakeObjectClient(t, coOwnedCluster(t))
	report := &TakeOverReport{}

	obj := testObject(gvkTestCluster, "talos", map[string]any{
		"topology": map[string]any{"version": "v1.37.0"},
	})
	if _, err := client.WithTakeOver(report).Apply(context.Background(), obj, false); err != nil {
		t.Fatal(err)
	}
	want := decodeJSON(t, `{"f:spec":{"f:topology":{"f:classRef":{}}}}`)
	if got := storedFields(t, client); !reflect.DeepEqual(got, want) {
		t.Errorf("terraform keeps %v, want %v", got, want)
	}
	if got, want := report.Taken(), []TakenFields{
		{Kind: "Cluster", Namespace: "capi", Name: "talos", Managers: []string{"terraform"}},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("report = %+v, want %+v", got, want)
	}

	// Without take-over mode an apply leaves the other manager's share.
	client2, _ := newFakeObjectClient(t, coOwnedCluster(t))
	if _, err := client2.Apply(context.Background(), obj, false); err != nil {
		t.Fatal(err)
	}
	if got := storedFields(t, client2); reflect.DeepEqual(got, want) {
		t.Error("a plain apply took fields over")
	}
}

// conflictOnce makes the first managedFields (JSON) patch on clusters answer
// 409, as a controller writing in between would; applies and later patches
// pass through.
func conflictOnce(fake *dynamicfake.FakeDynamicClient) {
	conflicted := false
	fake.PrependReactor(
		"patch",
		"clusters",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			pa, ok := action.(k8stesting.PatchAction)
			if !ok || pa.GetPatchType() != k8stypes.JSONPatchType || conflicted {
				return false, nil, nil
			}
			conflicted = true
			return true, nil, apierrors.NewConflict(
				schema.GroupResource{Group: "cluster.x-k8s.io", Resource: "clusters"},
				pa.GetName(),
				errors.New("the object has been modified"),
			)
		},
	)
}

// A conflict on the managedFields patch re-reads the object and retries;
// a failed re-read is an error naming the object, not a panic.
func TestObjectClient_TakeOver_RetriesAfterAConflict(t *testing.T) {
	client, fake := newFakeObjectClient(t, coOwnedCluster(t))
	conflictOnce(fake)
	taken, err := client.TakeOver(context.Background(), gvkTestCluster, "capi", "talos")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(taken, []string{"terraform"}) {
		t.Errorf("taken = %v, want [terraform] after the retry", taken)
	}

	client, fake = newFakeObjectClient(t, coOwnedCluster(t))
	conflictOnce(fake)
	reads := 0
	fake.PrependReactor(
		"get",
		"clusters",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			// The first read succeeds; the re-read after the conflict fails.
			if reads++; reads == 1 {
				return false, nil, nil
			}
			return true, nil, apierrors.NewServiceUnavailable("etcd leader changed")
		},
	)
	_, err = client.TakeOver(context.Background(), gvkTestCluster, "capi", "talos")
	if err == nil || !strings.Contains(err.Error(), "re-reading Cluster capi/talos") ||
		!strings.Contains(err.Error(), "etcd leader changed") {
		t.Errorf("err = %v, want the failed re-read naming the Cluster", err)
	}
}

// An old manager recorded at another API version keeps its fields and is
// reported as skipped, even when nothing was taken.
func TestObjectClient_ApplyReportsManagersAtAnotherVersion(t *testing.T) {
	obj := testObject(gvkTestCluster, "talos", map[string]any{
		"topology": map[string]any{"version": "v1.37.0"},
	})
	obj.SetResourceVersion("7")
	obj.SetManagedFields([]meta_v1.ManagedFieldsEntry{
		fieldsEntry(t, "test-manager", meta_v1.ManagedFieldsOperationApply, clusterV1beta2,
			`{"f:spec":{"f:topology":{"f:version":{}}}}`),
		fieldsEntry(t, "terraform", meta_v1.ManagedFieldsOperationApply, "cluster.x-k8s.io/v1beta1",
			`{"f:spec":{"f:topology":{"f:version":{}}}}`),
	})
	client, _ := newFakeObjectClient(t, obj)
	report := &TakeOverReport{}
	if _, err := client.WithTakeOver(report).Apply(context.Background(), obj, false); err != nil {
		t.Fatal(err)
	}
	if got := report.Taken(); len(got) != 0 {
		t.Errorf("taken = %+v, want nothing: the versions differ", got)
	}
	want := []SkippedFields{{
		Kind:       "Cluster",
		Namespace:  "capi",
		Name:       "talos",
		Manager:    "terraform",
		APIVersion: "cluster.x-k8s.io/v1beta1",
		AppliedAt:  clusterV1beta2,
	}}
	if got := report.Skipped(); !reflect.DeepEqual(got, want) {
		t.Errorf("skipped = %+v, want %+v", got, want)
	}
	if got, want := report.SkippedSummary(), "Cluster capi/talos: terraform at "+
		"cluster.x-k8s.io/v1beta1 (this provider applies at cluster.x-k8s.io/v1beta2)"; got != want {
		t.Errorf("SkippedSummary() = %q, want %q", got, want)
	}
	if got := storedFields(t, client); got == nil {
		t.Error("the old manager's entry at the other version was stripped")
	}
}

// coOwned gives an object this provider's entry and the old tool's, both
// owning its data (a ConfigMap) or its topology version (a Cluster).
func coOwned(
	t *testing.T,
	obj *unstructured.Unstructured,
	apiVersion, fields string,
) *unstructured.Unstructured {
	t.Helper()
	obj.SetResourceVersion("3")
	obj.SetManagedFields([]meta_v1.ManagedFieldsEntry{
		fieldsEntry(
			t,
			DefaultFieldManager,
			meta_v1.ManagedFieldsOperationApply,
			apiVersion,
			fields,
		),
		fieldsEntry(t, "terraform", meta_v1.ManagedFieldsOperationApply, apiVersion, fields),
	})
	return obj
}

func takeOverManager(t *testing.T, client *ObjectClient, generated string) *Manager {
	t.Helper()
	return NewManager(
		WithApplier(&MockApplier{}),
		WithWaiter(&MockWaiter{}),
		WithInstaller(&MockInstaller{}),
		WithManifestGenerator(&MockManifestGenerator{
			GenerateFunc: func(context.Context, *Cluster, GenerateOptions) ([]byte, error) {
				return []byte(generated), nil
			},
		}),
		WithObjectClients(func(*Cluster) (*ObjectClient, error) { return client, nil }),
	)
}

const generatedCluster = "apiVersion: cluster.x-k8s.io/v1beta2\nkind: Cluster\nmetadata:\n" +
	"  name: talos\n  namespace: capi\nspec:\n  topology:\n    version: v1.37.0\n"

func TestManager_CreateCluster_TakesOverWhatItApplies(t *testing.T) {
	cluster := coOwned(t, testObject(gvkTestCluster, "talos", nil), clusterV1beta2,
		`{"f:spec":{"f:topology":{"f:version":{}}}}`)
	cm := coOwned(t, configMap("capi", "pool"), "v1", `{"f:data":{"f:a":{}}}`)
	client, _ := newFakeObjectClient(t, cluster, cm)
	mgr := takeOverManager(t, client, generatedCluster)
	report := &TakeOverReport{}

	_, err := mgr.CreateCluster(context.Background(), CreateClusterOptions{
		Name:                 "talos",
		Namespace:            "capi",
		ManagementKubeconfig: "/tmp/mgmt",
		SkipInit:             true,
		Infrastructure:       InfrastructureSpec{Provider: "docker"},
		ControlPlane:         ControlPlaneSpec{Provider: "kubeadm"},
		Providers:            dockerProviders(),
		ManagementManifests:  [][]byte{configMapDoc("capi", "pool")},
		TakeOver:             report,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []TakenFields{
		{Kind: "ConfigMap", Namespace: "capi", Name: "pool", Managers: []string{"terraform"}},
		{Kind: "Cluster", Namespace: "capi", Name: "talos", Managers: []string{"terraform"}},
	}
	if got := report.Taken(); !reflect.DeepEqual(got, want) {
		t.Errorf(
			"taken = %+v, want %+v: the management manifests and the cluster objects",
			got,
			want,
		)
	}
	if got := storedFields(t, client); got != nil {
		t.Errorf("the old tool still owns %v on the Cluster", got)
	}
}

func TestManager_CreateCluster_TakesNothingByDefault(t *testing.T) {
	cluster := coOwned(t, testObject(gvkTestCluster, "talos", nil), clusterV1beta2,
		`{"f:spec":{"f:topology":{"f:version":{}}}}`)
	client, _ := newFakeObjectClient(t, cluster)
	mgr := takeOverManager(t, client, generatedCluster)

	if _, err := mgr.CreateCluster(context.Background(), CreateClusterOptions{
		Name:                 "talos",
		Namespace:            "capi",
		ManagementKubeconfig: "/tmp/mgmt",
		SkipInit:             true,
		Infrastructure:       InfrastructureSpec{Provider: "docker"},
		ControlPlane:         ControlPlaneSpec{Provider: "kubeadm"},
		Providers:            dockerProviders(),
	}); err != nil {
		t.Fatal(err)
	}
	if got := storedFields(t, client); got == nil {
		t.Error("an update that is not the first after an import took fields over")
	}
}

func TestManager_AdoptCluster_ReappliesTheImportedObjects(t *testing.T) {
	cluster := coOwned(t, testObject(gvkTestCluster, "talos", map[string]any{
		"topology": map[string]any{"version": "v1.37.0"},
	}), clusterV1beta2, `{"f:spec":{"f:topology":{"f:version":{}}}}`)
	client, fake := newFakeObjectClient(t, cluster)
	mgr := takeOverManager(t, client, generatedCluster)
	report := &TakeOverReport{}

	if err := mgr.AdoptCluster(context.Background(), CreateClusterOptions{
		Name:                 "talos",
		Namespace:            "capi",
		ManagementKubeconfig: "/tmp/mgmt",
		TakeOver:             report,
	}); err != nil {
		t.Fatal(err)
	}
	var applied []string
	for _, a := range fake.Actions() {
		if p, ok := a.(k8stesting.PatchAction); ok && p.GetPatchType() == k8stypes.ApplyPatchType {
			applied = append(applied, p.GetName())
		}
	}
	if !reflect.DeepEqual(applied, []string{"talos"}) {
		t.Errorf("applied %v, want the rendered Cluster", applied)
	}
	if got := report.Taken(); len(got) != 1 || got[0].Name != "talos" {
		t.Errorf("taken = %+v, want the Cluster", got)
	}
	if got := storedFields(t, client); got != nil {
		t.Errorf("the old tool still owns %v", got)
	}
}

// applyConflicts makes every unforced server-side apply conflict with the
// managers the causes name, and counts the forced ones that go through.
func applyConflicts(fake *dynamicfake.FakeDynamicClient, forced *int, causes ...string) {
	fake.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa, ok := action.(k8stesting.PatchActionImpl)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType {
			return false, nil, nil
		}
		if pa.PatchOptions.Force != nil && *pa.PatchOptions.Force {
			*forced++
			return false, nil, nil
		}
		var list []meta_v1.StatusCause
		for _, c := range causes {
			list = append(list, meta_v1.StatusCause{
				Type:    meta_v1.CauseTypeFieldManagerConflict,
				Message: "conflict with " + c,
				Field:   ".spec.resources",
			})
		}
		return true, nil, apierrors.NewApplyConflict(list, "Apply failed")
	})
}

// The first apply after an import changes a field the old tool applied: the
// conflict is with that tool's apply alone, so the apply takes the field.
// A controller's update, a subresource or one of this provider's own
// managers still conflicts, and so does any apply outside take-over mode.
func TestObjectClient_ApplyInTakeOverModeForcesPastOtherAppliers(t *testing.T) {
	ctx := context.Background()
	obj := coOwnedCluster(t)

	client, fake := newFakeObjectClient(t, coOwnedCluster(t))
	forced := 0
	applyConflicts(fake, &forced, `"terraform"`, `"kubectl"`)
	if _, err := client.WithTakeOver(&TakeOverReport{}).Apply(ctx, obj, false); err != nil {
		t.Fatalf("a conflict with other tools' applies is taken over: %v", err)
	}
	if forced != 1 {
		t.Errorf("forced applies = %d, want 1", forced)
	}
	if _, err := client.Apply(ctx, obj, false); !apierrors.IsConflict(err) {
		t.Errorf("outside take-over mode the conflict stays: %v", err)
	}

	for name, causes := range map[string][]string{
		"a controller's update": {`"terraform"`, `"capt-controller" using v1beta2`},
		"a subresource":         {`"terraform" with subresource "status"`},
		"this provider's own":   {`"` + DefaultFieldManager + `/seed"`},
	} {
		client, fake := newFakeObjectClient(t, coOwnedCluster(t))
		forced := 0
		applyConflicts(fake, &forced, causes...)
		_, err := client.WithTakeOver(&TakeOverReport{}).Apply(ctx, obj, false)
		if !apierrors.IsConflict(err) || forced != 0 {
			t.Errorf("%s: err = %v, forced = %d; want the conflict and no forced apply",
				name, err, forced)
		}
	}
}

// A controller that keeps writing the object makes the managedFields patch
// conflict several times in a row; the take-over outlasts it.
func TestObjectClient_TakeOver_OutlastsRepeatedConflicts(t *testing.T) {
	client, fake := newFakeObjectClient(t, coOwnedCluster(t))
	conflicts := 0
	fake.PrependReactor(
		"patch",
		"clusters",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			pa, ok := action.(k8stesting.PatchAction)
			if !ok || pa.GetPatchType() != k8stypes.JSONPatchType || conflicts >= 5 {
				return false, nil, nil
			}
			conflicts++
			return true, nil, apierrors.NewConflict(
				schema.GroupResource{Group: "cluster.x-k8s.io", Resource: "clusters"},
				"talos",
				errors.New("the object has been modified"),
			)
		},
	)
	taken, err := client.TakeOver(context.Background(), gvkTestCluster, "capi", "talos")
	if err != nil {
		t.Fatal(err)
	}
	if conflicts != 5 || !reflect.DeepEqual(taken, []string{"terraform"}) {
		t.Errorf("conflicts = %d, taken = %v; want 5 and [terraform]", conflicts, taken)
	}
}

// Tinkerbell v0.29's upgrade rewrites every stored object at v1alpha2 with
// an update under "tinkerbell-storage-migration", which then owns every
// field it rewrote. That ownership holds no value anyone means to keep: an
// apply that conflicts with it alone takes the fields, after an import or
// not. A controller's update beside it still conflicts.
func TestObjectClient_ApplyForcesPastAStorageMigration(t *testing.T) {
	ctx := context.Background()
	obj := coOwnedCluster(t)
	migration := `"tinkerbell-storage-migration" using tinkerbell.org/v1alpha2`
	stamped := migration + ` at 2026-12-14T18:45:54Z`

	for name, client := range map[string]func(*ObjectClient) *ObjectClient{
		"an apply":             func(c *ObjectClient) *ObjectClient { return c },
		"an apply taking over": func(c *ObjectClient) *ObjectClient { return c.WithTakeOver(&TakeOverReport{}) },
	} {
		for _, causes := range [][]string{{migration}, {stamped}} {
			c, fake := newFakeObjectClient(t, coOwnedCluster(t))
			forced := 0
			applyConflicts(fake, &forced, causes...)
			if _, err := client(c).Apply(ctx, obj, false); err != nil || forced != 1 {
				t.Errorf(
					"%s, %v: err = %v, forced = %d; want the fields taken",
					name,
					causes,
					err,
					forced,
				)
			}
		}
	}

	for name, causes := range map[string][]string{
		"beside a controller's update": {migration, `"capt-controller" using v1beta2`},
		"beside another tool's apply":  {migration, `"kubectl"`},
		"on a subresource":             {`"tinkerbell-storage-migration" with subresource "status"`},
	} {
		c, fake := newFakeObjectClient(t, coOwnedCluster(t))
		forced := 0
		applyConflicts(fake, &forced, causes...)
		if _, err := c.Apply(ctx, obj, false); !apierrors.IsConflict(err) || forced != 0 {
			t.Errorf("%s: err = %v, forced = %d; want the conflict", name, err, forced)
		}
	}
}
