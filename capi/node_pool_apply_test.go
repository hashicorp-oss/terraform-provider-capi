// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// poolApply is one server-side apply the fake received.
type poolApply struct {
	Manager string
	Object  *unstructured.Unstructured
}

// poolKinds are the kinds a talos pool reads and writes.
var poolKinds = []schema.GroupVersionKind{
	{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "Cluster"},
	{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "ClusterClass"},
	{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "MachineDeployment"},
	{
		Group:   "infrastructure.cluster.x-k8s.io",
		Version: "v1beta2",
		Kind:    "TinkerbellMachineTemplate",
	},
	{
		Group:   "infrastructure.cluster.x-k8s.io",
		Version: "v1beta2",
		Kind:    "TinkerbellClusterTemplate",
	},
	{Group: "bootstrap.cluster.x-k8s.io", Version: "v1beta1", Kind: "TalosConfigTemplate"},
	{Group: "controlplane.cluster.x-k8s.io", Version: "v1beta1", Kind: "TalosControlPlaneTemplate"},
	{Group: "tinkerbell.org", Version: "v1alpha2", Kind: "Hardware"},
	{Group: "tinkerbell.org", Version: "v1alpha2", Kind: "Task"},
	{Group: "", Version: "v1", Kind: "Secret"},
}

// mergeApplied merges an applied object into the stored one the way
// server-side apply merges this provider's objects: maps by key, lists of
// objects by name or class, anything else replaced.
func mergeApplied(stored, applied any) any {
	sm, ok1 := stored.(map[string]any)
	am, ok2 := applied.(map[string]any)
	if ok1 && ok2 {
		for k, v := range am {
			sm[k] = mergeApplied(sm[k], v)
		}
		return sm
	}
	sl, ok1 := stored.([]any)
	al, ok2 := applied.([]any)
	if ok1 && ok2 && listKey(al) != "" {
		key := listKey(al)
		for _, item := range al {
			im, _ := item.(map[string]any)
			found := false
			for i, s := range sl {
				if sm, ok := s.(map[string]any); ok && sm[key] == im[key] {
					sl[i] = mergeApplied(sm, im)
					found = true
				}
			}
			if !found {
				sl = append(sl, im)
			}
		}
		return sl
	}
	return applied
}

func listKey(items []any) string {
	for _, k := range []string{"name", "class"} {
		all := len(items) > 0
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok || m[k] == nil {
				all = false
			}
		}
		if all {
			return k
		}
	}
	return ""
}

// talosPoolClient is a fake management cluster holding the talos fixture,
// a realised MachineDeployment per topology entry, and the applies made.
func talosPoolClient(
	t *testing.T,
) (*capi.ObjectClient, *[]poolApply, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	var versions []schema.GroupVersion
	for _, gvk := range poolKinds {
		versions = append(versions, gvk.GroupVersion())
	}
	mapper := meta.NewDefaultRESTMapper(versions)
	listKinds := map[schema.GroupVersionResource]string{}
	resources := map[schema.GroupVersionKind]schema.GroupVersionResource{}
	for _, gvk := range poolKinds {
		gvr := gvk.GroupVersion().WithResource(strings.ToLower(gvk.Kind) + "s")
		mapper.AddSpecific(
			gvk,
			gvr,
			gvk.GroupVersion().WithResource(strings.ToLower(gvk.Kind)),
			meta.RESTScopeNamespace,
		)
		listKinds[gvr] = gvk.Kind + "List"
		resources[gvk] = gvr
	}
	fake := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	var applies []poolApply
	fake.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa, ok := action.(k8stesting.PatchActionImpl)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType {
			return false, nil, nil
		}
		obj := &unstructured.Unstructured{}
		if err := json.Unmarshal(pa.GetPatch(), &obj.Object); err != nil {
			return true, nil, err
		}
		applies = append(
			applies,
			poolApply{Manager: pa.PatchOptions.FieldManager, Object: obj.DeepCopy()},
		)
		tracker := fake.Tracker()
		entry := appliedEntry(t, pa.PatchOptions.FieldManager, obj)
		existing, err := tracker.Get(pa.GetResource(), pa.GetNamespace(), pa.GetName())
		if apierrors.IsNotFound(err) {
			obj.SetManagedFields([]meta_v1.ManagedFieldsEntry{entry})
			return true, obj, tracker.Create(pa.GetResource(), obj, pa.GetNamespace())
		}
		if err != nil {
			return true, nil, err
		}
		stored, _ := existing.(*unstructured.Unstructured)
		mergedObject, _ := mergeApplied(stored.DeepCopy().Object, obj.Object).(map[string]any)
		merged := &unstructured.Unstructured{Object: mergedObject}
		// An apply replaces its manager's applied set.
		managed := slices.DeleteFunc(
			stored.GetManagedFields(),
			func(e meta_v1.ManagedFieldsEntry) bool {
				return e.Manager == entry.Manager && e.Operation == entry.Operation
			},
		)
		merged.SetManagedFields(append(managed, entry))
		return true, merged, tracker.Update(pa.GetResource(), merged, pa.GetNamespace())
	})
	for _, o := range talosFixtureObjects(t) {
		if err := fake.Tracker().
			Create(resources[o.GroupVersionKind()], o, o.GetNamespace()); err != nil {
			t.Fatalf("seeding %s %s: %v", o.GetKind(), o.GetName(), err)
		}
	}
	client := capi.NewObjectClientFor(&capi.Cluster{Name: "mgmt"}, fake, mapper, nil, capi.DefaultFieldManager).
		WithKindResolver(&countingResolver{catalog: fixtureCatalog(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml")})
	return client, &applies, fake
}

// talosFixtureObjects are the live talos objects and a MachineDeployment
// realised for each of its topology entries.
func talosFixtureObjects(t *testing.T) []*unstructured.Unstructured {
	t.Helper()
	data, err := os.ReadFile(
		filepath.Join("..", "internal", "capi", "testdata", "live", "talos", "class.yaml"),
	)
	if err != nil {
		t.Fatal(err)
	}
	objs, err := capi.DecodeDocuments(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{"amd64", "amd64-amd", "amd64-intel"} {
		md := &unstructured.Unstructured{Object: map[string]any{}}
		md.SetAPIVersion("cluster.x-k8s.io/v1beta2")
		md.SetKind("MachineDeployment")
		md.SetNamespace("tinkerbell")
		md.SetName("talos-" + entry + "-abcde")
		md.SetLabels(map[string]string{clusterNameLabel: "talos", topologyDeploymentLabel: entry})
		objs = append(objs, md)
	}
	return objs
}

func amd64PoolInputs() nodePoolInputs {
	return nodePoolInputs{
		Cluster:   "talos",
		Namespace: "tinkerbell",
		Name:      "amd64",
		Spec: capi.PoolSpec{
			Class:           "amd64",
			Variant:         "amd64",
			AllowDiscovered: true,
			HealthCheck:     capi.DefaultPoolHealthCheck(),
			Deletion:        capi.DefaultDeletion(),
		},
		AutoscalingMin: new(int64(1)),
		AutoscalingMax: new(int64(1)),
		Strategy:       "RollingUpdate",
		MaxSurge:       new(int64(0)),
		MaxUnavailable: new(int64(1)),
	}
}

func poolAppliesOf(applies []poolApply, kind string) []poolApply {
	var out []poolApply
	for _, a := range applies {
		if a.Object.GetKind() == kind {
			out = append(out, a)
		}
	}
	return out
}

func entryField(item any, field string) any {
	m, _ := item.(map[string]any)
	return m[field]
}

func entriesOf(obj *unstructured.Unstructured, fields ...string) []any {
	items, _, _ := unstructured.NestedSlice(obj.Object, fields...)
	return items
}

func TestNodePoolApply_OwnsOnlyItsEntries(t *testing.T) {
	client, applies, _ := talosPoolClient(t)
	name, err := (&nodePoolResource{}).apply(
		context.Background(),
		client,
		amd64PoolInputs(),
		&templateRecord{},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if name != "talos-amd64-abcde" {
		t.Errorf("object name = %q", name)
	}
	manager := "terraform-provider-capi/node-pool/amd64"
	for _, a := range *applies {
		if a.Manager != manager {
			t.Errorf(
				"%s %s applied by %q, want the pool's manager",
				a.Object.GetKind(),
				a.Object.GetName(),
				a.Manager,
			)
		}
	}
	class := poolAppliesOf(*applies, "ClusterClass")
	if len(class) != 1 {
		t.Fatalf("ClusterClass applies = %d", len(class))
	}
	entries := entriesOf(class[0].Object, "spec", "workers", "machineDeployments")
	if len(entries) != 1 || entryField(entries[0], "class") != "amd64" {
		t.Errorf("class apply carries %v, want the amd64 entry alone", entries)
	}
	if _, ok, _ := unstructured.NestedFieldNoCopy(class[0].Object.Object, "spec", "variables"); ok {
		t.Error("the class apply sets the class's variables")
	}
	cluster := poolAppliesOf(*applies, "Cluster")
	if len(cluster) != 1 {
		t.Fatalf("Cluster applies = %d", len(cluster))
	}
	entries = entriesOf(cluster[0].Object, "spec", "topology", "workers", "machineDeployments")
	if len(entries) != 1 || entryField(entries[0], "name") != "amd64" {
		t.Errorf("topology apply carries %v, want the amd64 entry alone", entries)
	}
	if topo, _, _ := unstructured.NestedMap(
		cluster[0].Object.Object,
		"spec",
		"topology",
	); len(
		topo,
	) != 1 {
		t.Errorf("topology apply sets %v, want workers alone", topo)
	}
}

func TestNodePoolApply_KeepsTheLiveTemplateNames(t *testing.T) {
	client, applies, _ := talosPoolClient(t)
	if _, err := (&nodePoolResource{}).apply(
		context.Background(),
		client,
		amd64PoolInputs(),
		&templateRecord{},
		nil,
	); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, kind := range []string{"TinkerbellMachineTemplate", "TalosConfigTemplate"} {
		for _, a := range poolAppliesOf(*applies, kind) {
			names = append(names, a.Object.GetName())
		}
	}
	want := []string{"talos-workers-amd64-aa8364a9", "talos-workers-amd64-881530ab"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("templates = %v, want %v", names, want)
	}
}

func TestNodePoolApply_OverridesReachTheTopologyEntry(t *testing.T) {
	client, applies, _ := talosPoolClient(t)
	in := amd64PoolInputs()
	in.Variables = capi.PoolOverrides{
		TalosImage:    &capi.TalosImage{Extensions: []string{"siderolabs/iscsi-tools"}},
		ConfigPatches: []string{"machine: {}"},
	}
	if _, err := (&nodePoolResource{}).apply(
		context.Background(),
		client,
		in,
		&templateRecord{},
		nil,
	); err != nil {
		t.Fatal(err)
	}
	want, err := capi.TinkerbellTalosStack{}.PoolVariables(in.Variables)
	if err != nil {
		t.Fatal(err)
	}
	cluster := poolAppliesOf(*applies, "Cluster")[0]
	entry, _ := entriesOf(cluster.Object, "spec", "topology", "workers", "machineDeployments")[0].(map[string]any)
	got, _, _ := unstructured.NestedSlice(entry, "variables", "overrides")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("overrides =\n%v\nwant\n%v", got, want)
	}
}

func TestNodePoolApply_ReleasesTheClusterManager(t *testing.T) {
	entry := `"k:{\"class\":\"amd64\"}":{".":{},"f:class":{}}`
	clusterOwn := `{"f:spec":{"f:variables":{},"f:workers":{"f:machineDeployments":{` + entry + `}}}}`
	poolOwn := `{"f:spec":{"f:workers":{"f:machineDeployments":{` + entry + `}}}}`
	client, _, fake := talosPoolClient(t)
	gvr := schema.GroupVersionResource{
		Group:    "cluster.x-k8s.io",
		Version:  "v1beta2",
		Resource: "clusterclasss",
	}
	stored, err := fake.Tracker().Get(gvr, "tinkerbell", "talos")
	if err != nil {
		t.Fatal(err)
	}
	class, _ := stored.(*unstructured.Unstructured)
	class.SetManagedFields([]meta_v1.ManagedFieldsEntry{
		{
			Manager:    capi.DefaultFieldManager,
			Operation:  meta_v1.ManagedFieldsOperationApply,
			APIVersion: "cluster.x-k8s.io/v1beta2",
			FieldsType: "FieldsV1",
			FieldsV1:   meta_v1.NewFieldsV1(clusterOwn),
		},
		{
			Manager:    "terraform-provider-capi/node-pool/amd64",
			Operation:  meta_v1.ManagedFieldsOperationApply,
			APIVersion: "cluster.x-k8s.io/v1beta2",
			FieldsType: "FieldsV1",
			FieldsV1:   meta_v1.NewFieldsV1(poolOwn),
		},
	})
	if err := fake.Tracker().Update(gvr, class, "tinkerbell"); err != nil {
		t.Fatal(err)
	}
	if _, err := (&nodePoolResource{}).apply(
		context.Background(),
		client,
		amd64PoolInputs(),
		&templateRecord{},
		nil,
	); err != nil {
		t.Fatal(err)
	}
	after, err := fake.Tracker().Get(gvr, "tinkerbell", "talos")
	if err != nil {
		t.Fatal(err)
	}
	afterClass, _ := after.(*unstructured.Unstructured)
	for _, e := range afterClass.GetManagedFields() {
		if e.Manager == capi.DefaultFieldManager &&
			strings.Contains(string(e.FieldsV1.GetRawBytes()), `\"class\":\"amd64\"`) {
			t.Errorf(
				"%s still owns the amd64 entry: %s",
				capi.DefaultFieldManager,
				e.FieldsV1.GetRawBytes(),
			)
		}
	}
}

// A new Hardware with a pinned address needs the node network the cluster
// records; without it the apply says so rather than leave the seed out.
func TestNodePoolApply_PinnedAddressNeedsTheNodeNetwork(t *testing.T) {
	client, _, _ := talosPoolClient(t)
	in := amd64PoolInputs()
	in.Machines = []capi.StackMachine{
		{
			Name:    "talos-x",
			MAC:     "aa:bb:cc:dd:ee:ff",
			IP:      "10.1.40.50",
			Role:    "worker",
			Variant: "amd64",
		},
	}
	_, err := (&nodePoolResource{}).apply(context.Background(), client, in, &templateRecord{}, nil)
	if err == nil || !strings.Contains(err.Error(), capi.NodeNetworkAnnotation) {
		t.Errorf("err = %v, want one naming %s", err, capi.NodeNetworkAnnotation)
	}
}

func TestNodePoolApply_MachinesUnderThePoolManager(t *testing.T) {
	client, applies, _ := talosPoolClient(t)
	in := amd64PoolInputs()
	in.Machines = []capi.StackMachine{{
		Name: "talos-x", MAC: "aa:bb:cc:dd:ee:ff", Role: "worker", Variant: "amd64",
		BMC: &capi.StackBMC{Host: "10.0.0.9", Username: "admin", Password: "p"},
	}}
	if _, err := (&nodePoolResource{}).apply(
		context.Background(),
		client,
		in,
		&templateRecord{},
		nil,
	); err != nil {
		t.Fatal(err)
	}
	if n := len(poolAppliesOf(*applies, "Hardware")); n != 1 {
		t.Errorf("Hardware applies = %d", n)
	}
	// The Secret, then its password under the pool's credentials manager.
	secrets := poolAppliesOf(*applies, "Secret")
	if len(secrets) != 2 {
		t.Fatalf("Secret applies = %d, want the Secret and its password", len(secrets))
	}
	if _, has, _ := unstructured.NestedString(secrets[0].Object.Object, "data", "password"); has {
		t.Errorf("the pool manager (%s) applies the password", secrets[0].Manager)
	}
	if want := capi.CredentialsFieldManager(secrets[0].Manager); secrets[1].Manager != want {
		t.Errorf("password applied by %q, want %q", secrets[1].Manager, want)
	}
}

func machinesMap(t *testing.T, versions map[string]int64, password string) types.Map {
	t.Helper()
	elems := map[string]attr.Value{}
	for name, v := range versions {
		bmc := types.ObjectValueMust(stackBMCAttrTypes(), map[string]attr.Value{
			"host": types.StringValue("10.0.0.9"), "port": types.Int64Null(),
			"protocol": types.StringNull(), "insecure_tls": types.BoolNull(),
			"boot_mode": types.StringNull(), "username": types.StringValue("admin"),
			"password_wo": types.StringValue(password), "credentials_version": types.Int64Value(v),
		})
		elems[name] = types.ObjectValueMust(stackMachineAttrTypes(), map[string]attr.Value{
			"mac":         types.StringValue("aa:bb:cc:dd:ee:ff"),
			"ip":          types.StringNull(),
			"ipxe_binary": types.StringNull(),
			"disk":        types.StringNull(),
			"arch":        types.StringNull(),
			"variant":     types.StringNull(),
			"bmc":         bmc,
		})
	}
	return types.MapValueMust(types.ObjectType{AttrTypes: stackMachineAttrTypes()}, elems)
}

// A write-only password is sent on create, for a new machine, and when its
// credentials_version changes; never otherwise.
func TestBMCPasswordsToSend(t *testing.T) {
	ctx := context.Background()
	config := machinesMap(t, map[string]int64{"a": 1, "b": 2, "c": 1}, "p")
	got, d := bmcPasswordsToSend(ctx, config, nil)
	if d.HasError() || len(got) != 3 {
		t.Errorf("create sends %v (%v), want all three", got, d)
	}
	prior := machinesMap(t, map[string]int64{"a": 1, "b": 1}, "")
	got, d = bmcPasswordsToSend(ctx, config, &prior)
	want := map[string]string{"b": "p", "c": "p"}
	if d.HasError() || !reflect.DeepEqual(got, want) {
		t.Errorf("update sends %v (%v), want %v", got, d, want)
	}
}

// appliedEntry is the managedFields entry an apply of obj by manager
// records: every field it sets, list items keyed by name or class (the
// list-map keys of the CAPI lists a pool applies), other items by value.
func appliedEntry(
	t *testing.T,
	manager string,
	obj *unstructured.Unstructured,
) meta_v1.ManagedFieldsEntry {
	t.Helper()
	set := appliedFieldSet(obj.Object)
	delete(set, "f:apiVersion")
	delete(set, "f:kind")
	if md, ok := set["f:metadata"].(map[string]any); ok {
		delete(md, "f:name")
		delete(md, "f:namespace")
		if len(md) == 0 {
			delete(set, "f:metadata")
		}
	}
	raw, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	return meta_v1.ManagedFieldsEntry{
		Manager:    manager,
		Operation:  meta_v1.ManagedFieldsOperationApply,
		APIVersion: obj.GetAPIVersion(),
		FieldsType: "FieldsV1",
		FieldsV1:   meta_v1.NewFieldsV1(string(raw)),
	}
}

func appliedFieldSet(v any) map[string]any {
	out := map[string]any{}
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			out["f:"+k] = appliedFieldSet(c)
		}
	case []any:
		for _, item := range t {
			m, isMap := item.(map[string]any)
			var key string
			switch {
			case isMap && m["name"] != nil:
				key = fmt.Sprintf(`k:{"name":%q}`, m["name"])
			case isMap && m["class"] != nil:
				key = fmt.Sprintf(`k:{"class":%q}`, m["class"])
			default:
				b, _ := json.Marshal(item)
				key = "v:" + string(b)
			}
			sub := appliedFieldSet(item)
			sub["."] = map[string]any{}
			out[key] = sub
		}
	}
	return out
}

// A pool's apply removes the placeholder its class makes redundant (left by
// the cluster's create or by the last pool's delete), with the templates
// only the placeholder used.
func TestNodePoolApply_RemovesThePlaceholder(t *testing.T) {
	client, _, fake := talosPoolClient(t)
	editClassEntries(t, fake, func(entries []any) []any {
		return append(entries, map[string]any{
			"class": capi.PlaceholderWorkerClass,
			"infrastructure": map[string]any{"templateRef": map[string]any{
				"apiVersion": "infrastructure.cluster.x-k8s.io/v1beta2",
				"kind":       "TinkerbellMachineTemplate",
				"name":       "talos-capi-placeholder-aaaa",
			}},
			"bootstrap": map[string]any{"templateRef": map[string]any{
				"apiVersion": "bootstrap.cluster.x-k8s.io/v1beta1",
				"kind":       "TalosConfigTemplate",
				"name":       "talos-capi-placeholder-bbbb",
			}},
		})
	})
	placeholderTemplates := map[schema.GroupVersionResource]string{
		{Group: "infrastructure.cluster.x-k8s.io", Version: "v1beta2", Resource: "tinkerbellmachinetemplates"}: "talos-capi-placeholder-aaaa",
		{Group: "bootstrap.cluster.x-k8s.io", Version: "v1beta1", Resource: "talosconfigtemplates"}:            "talos-capi-placeholder-bbbb",
	}
	for gvr, name := range placeholderTemplates {
		tmpl := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
		tmpl.SetAPIVersion(gvr.GroupVersion().String())
		tmpl.SetKind(map[string]string{
			"tinkerbellmachinetemplates": "TinkerbellMachineTemplate",
			"talosconfigtemplates":       "TalosConfigTemplate",
		}[gvr.Resource])
		tmpl.SetNamespace("tinkerbell")
		tmpl.SetName(name)
		if err := fake.Tracker().Create(gvr, tmpl, "tinkerbell"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := (&nodePoolResource{}).apply(
		context.Background(), client, amd64PoolInputs(), &templateRecord{}, nil,
	); err != nil {
		t.Fatal(err)
	}
	stored, err := fake.Tracker().Get(gvrClusterClass, "tinkerbell", "talos")
	if err != nil {
		t.Fatal(err)
	}
	class, _ := stored.(*unstructured.Unstructured)
	for _, e := range entriesOf(class, "spec", "workers", "machineDeployments") {
		if entryField(e, "class") == capi.PlaceholderWorkerClass {
			t.Error("the placeholder stays beside the pool's worker class")
		}
	}
	for gvr, name := range placeholderTemplates {
		if _, err := fake.Tracker().Get(gvr, "tinkerbell", name); !apierrors.IsNotFound(err) {
			t.Errorf("%s %s: err = %v, want it deleted", gvr.Resource, name, err)
		}
	}
}
