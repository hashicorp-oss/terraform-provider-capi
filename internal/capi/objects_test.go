// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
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

// testKinds are the kinds the fake cluster serves, with their resources.
var testKinds = map[schema.GroupVersionKind]string{
	{Group: "infrastructure.cluster.x-k8s.io", Version: "v1beta1", Kind: "TinkerbellMachineTemplate"}: "tinkerbellmachinetemplates",
	{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "MachineDeployment"}:                        "machinedeployments",
	{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "MachineSet"}:                               "machinesets",
	{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "ClusterClass"}:                             "clusterclasses",
	{Group: "controlplane.cluster.x-k8s.io", Version: "v1beta1", Kind: "TalosControlPlane"}:           "taloscontrolplanes",
	{Group: "", Version: "v1", Kind: "Secret"}:                                                        "secrets",
	{Group: "", Version: "v1", Kind: "ConfigMap"}:                                                     "configmaps",
	{Group: "infrastructure.cluster.x-k8s.io", Version: "v1beta2", Kind: "TinkerbellClusterTemplate"}: "tinkerbellclustertemplates",
	{Group: "infrastructure.cluster.x-k8s.io", Version: "v1beta2", Kind: "TinkerbellMachineTemplate"}: "tinkerbellmachinetemplates",
	{Group: "controlplane.cluster.x-k8s.io", Version: "v1beta1", Kind: "TalosControlPlaneTemplate"}:   "taloscontrolplanetemplates",
	{Group: "bootstrap.cluster.x-k8s.io", Version: "v1beta1", Kind: "TalosConfigTemplate"}:            "talosconfigtemplates",
	{Group: "tinkerbell.org", Version: "v1alpha1", Kind: "Hardware"}:                                  "hardwares",
	{Group: "tinkerbell.org", Version: "v1alpha2", Kind: "Hardware"}:                                  "hardwares",
	{Group: "tinkerbell.org", Version: "v1alpha2", Kind: "Task"}:                                      "tasks",
	{Group: "bmc.tinkerbell.org", Version: "v1alpha1", Kind: "Machine"}:                               "machines",
	{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "Cluster"}:                                  "clusters",
	{Group: "infrastructure.cluster.x-k8s.io", Version: "v1beta2", Kind: "DockerCluster"}:             "dockerclusters",
	{Group: "infrastructure.cluster.x-k8s.io", Version: "v1beta2", Kind: "DockerMachineTemplate"}:     "dockermachinetemplates",
	{Group: "controlplane.cluster.x-k8s.io", Version: "v1beta2", Kind: "KubeadmControlPlane"}:         "kubeadmcontrolplanes",
	{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}:                  "customresourcedefinitions",
	{Group: "", Version: "v1", Kind: "Namespace"}:                                                     "namespaces",
}

// newFakeObjectClient builds an ObjectClient on client-go's fake dynamic
// client, with server-side apply emulated by a reactor: create when absent,
// else replace spec and merge metadata.
func newFakeObjectClient(
	t *testing.T,
	objs ...runtime.Object,
) (*ObjectClient, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	scheme := runtime.NewScheme()
	var versions []schema.GroupVersion
	seen := map[schema.GroupVersion]bool{}
	for gvk := range testKinds {
		if gv := gvk.GroupVersion(); !seen[gv] {
			seen[gv] = true
			versions = append(versions, gv)
		}
	}
	mapper := meta.NewDefaultRESTMapper(versions)
	listKinds := map[schema.GroupVersionResource]string{}
	for gvk, resource := range testKinds {
		gvr := gvk.GroupVersion().WithResource(resource)
		mapper.AddSpecific(
			gvk,
			gvr,
			gvk.GroupVersion().WithResource(strings.TrimSuffix(resource, "s")),
			meta.RESTScopeNamespace,
		)
		listKinds[gvr] = gvk.Kind + "List"
	}
	fake := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds, objs...)
	fake.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa, ok := action.(k8stesting.PatchAction)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType {
			return false, nil, nil
		}
		var applied unstructured.Unstructured
		if err := json.Unmarshal(pa.GetPatch(), &applied.Object); err != nil {
			return true, nil, err
		}
		existing, err := fake.Tracker().Get(pa.GetResource(), pa.GetNamespace(), pa.GetName())
		if apierrors.IsNotFound(err) {
			applied.SetUID(k8stypes.UID("uid-" + applied.GetName()))
			return true, &applied, fake.Tracker().
				Create(pa.GetResource(), &applied, pa.GetNamespace())
		}
		if err != nil {
			return true, nil, err
		}
		live, ok := existing.(*unstructured.Unstructured)
		if !ok {
			return true, nil, errors.New("unexpected tracker object")
		}
		merged := live.DeepCopy()
		merged.Object["spec"] = applied.Object["spec"]
		labels := merged.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		for k, v := range applied.GetLabels() {
			labels[k] = v
		}
		merged.SetLabels(labels)
		return true, merged, fake.Tracker().Update(pa.GetResource(), merged, pa.GetNamespace())
	})
	cluster := &Cluster{Name: "mgmt", KubeconfigPath: "/nonexistent"}
	return NewObjectClientFor(cluster, fake, mapper, nil, "test-manager"), fake
}

func testObject(
	gvk schema.GroupVersionKind,
	name string,
	spec map[string]any,
) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{}}
	obj.SetAPIVersion(gvk.GroupVersion().String())
	obj.SetKind(gvk.Kind)
	obj.SetNamespace("capi")
	obj.SetName(name)
	if spec != nil {
		obj.Object["spec"] = spec
	}
	return obj
}

var (
	gvkMachineTemplate = schema.GroupVersionKind{
		Group:   "infrastructure.cluster.x-k8s.io",
		Version: "v1beta1",
		Kind:    "TinkerbellMachineTemplate",
	}
	gvkMD = schema.GroupVersionKind{
		Group:   "cluster.x-k8s.io",
		Version: "v1beta2",
		Kind:    "MachineDeployment",
	}
	gvkTCP = schema.GroupVersionKind{
		Group:   "controlplane.cluster.x-k8s.io",
		Version: "v1beta1",
		Kind:    "TalosControlPlane",
	}
)

func TestObjectClient_ApplyGetListDelete(t *testing.T) {
	ctx := context.Background()
	client, _ := newFakeObjectClient(t)
	obj := testObject(
		gvkMachineTemplate,
		"worker-abc",
		map[string]any{"template": map[string]any{"spec": map[string]any{"a": int64(1)}}},
	)
	obj.SetLabels(map[string]string{"capi.terraform.io/template": "worker"})
	obj.Object["status"] = map[string]any{"ignored": true}

	live, err := client.Apply(ctx, obj, false)
	if err != nil {
		t.Fatal(err)
	}
	if live.GetUID() == "" || live.Object["status"] != nil {
		t.Errorf("apply must strip status and return the live object: %v", live.Object)
	}
	got, err := client.Get(ctx, gvkMachineTemplate, "capi", "worker-abc")
	if err != nil || got.GetName() != "worker-abc" {
		t.Fatalf("get: %v %v", got, err)
	}
	list, err := client.List(ctx, gvkMachineTemplate, "capi", "capi.terraform.io/template=worker")
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	if _, err := client.Get(
		ctx,
		gvkMachineTemplate,
		"capi",
		"nope",
	); !errors.Is(
		err,
		ErrObjectNotFound,
	) {
		t.Errorf("missing object: %v", err)
	}
	unknown := schema.GroupVersionKind{Group: "x.io", Version: "v1", Kind: "Nope"}
	if _, err := client.Get(ctx, unknown, "capi", "a"); !errors.Is(err, ErrObjectNotFound) {
		t.Errorf("missing kind is not found: %v", err)
	}
	if list, err := client.List(ctx, unknown, "capi", ""); err != nil || len(list) != 0 {
		t.Errorf("missing kind lists nothing: %v %v", list, err)
	}
	if err := client.Delete(ctx, gvkMachineTemplate, "capi", "worker-abc"); err != nil {
		t.Fatal(err)
	}
	if err := client.Delete(ctx, gvkMachineTemplate, "capi", "worker-abc"); err != nil {
		t.Errorf("deleting twice is fine: %v", err)
	}
	if err := client.WaitForDeletion(
		ctx,
		gvkMachineTemplate,
		"capi",
		"worker-abc",
		WaitOptions{Timeout: time.Second, PollInterval: time.Millisecond},
	); err != nil {
		t.Errorf("gone: %v", err)
	}

	// An object that stays: a timeout marked as such, naming its finalizers.
	stuck := testObject(gvkMachineTemplate, "stuck", nil)
	stuck.SetFinalizers([]string{"capi.terraform.io/test"})
	if _, err := client.Apply(ctx, stuck, false); err != nil {
		t.Fatal(err)
	}
	err = client.WaitForDeletion(
		ctx,
		gvkMachineTemplate,
		"capi",
		"stuck",
		WaitOptions{Timeout: 20 * time.Millisecond, PollInterval: time.Millisecond},
	)
	if !errors.Is(err, ErrClusterNotDeleted) || !errors.Is(err, ErrWaitTimeout) ||
		!strings.Contains(err.Error(), "capi.terraform.io/test") {
		t.Errorf("err = %v, want a timeout naming the finalizer", err)
	}
}

func TestObjectClient_WaitForConditions(t *testing.T) {
	ctx := context.Background()
	md := testObject(gvkMD, "md-0", map[string]any{"replicas": int64(1)})
	md.Object["status"] = map[string]any{
		"conditions": []any{
			map[string]any{
				"type":    "Available",
				"status":  "False",
				"reason":  "ScalingUp",
				"message": "0 of 1 replicas",
			},
		},
	}
	client, fake := newFakeObjectClient(t, md)
	opts := WaitOptions{Timeout: 50 * time.Millisecond, PollInterval: 5 * time.Millisecond}
	err := client.WaitForConditions(ctx, gvkMD, "capi", "md-0", []string{"Available"}, opts)
	if err == nil || !strings.Contains(err.Error(), "ScalingUp") ||
		!strings.Contains(err.Error(), "0 of 1 replicas") {
		t.Fatalf("timeout must carry the condition's reason and message: %v", err)
	}
	ready := md.DeepCopy()
	ready.Object["status"] = map[string]any{
		"conditions": []any{map[string]any{"type": "Available", "status": "True"}},
	}
	if err := fake.Tracker().
		Update(gvkMD.GroupVersion().WithResource("machinedeployments"), ready, "capi"); err != nil {
		t.Fatal(err)
	}
	if err := client.WaitForConditions(
		ctx,
		gvkMD,
		"capi",
		"md-0",
		[]string{"Available"},
		opts,
	); err != nil {
		t.Errorf("ready: %v", err)
	}
	if err := client.WaitForConditions(ctx, gvkMD, "capi", "md-0", nil, opts); err != nil {
		t.Errorf("no conditions, no wait: %v", err)
	}
}

func TestTemplateReferences(t *testing.T) {
	ctx := context.Background()
	md := testObject(
		gvkMD,
		"md-0",
		map[string]any{"template": map[string]any{"spec": map[string]any{
			"infrastructureRef": map[string]any{
				"apiGroup": "infrastructure.cluster.x-k8s.io",
				"kind":     "TinkerbellMachineTemplate",
				"name":     "worker-old",
			},
			"bootstrap": map[string]any{
				"configRef": map[string]any{"kind": "TalosConfigTemplate", "name": "worker-cfg"},
			},
		}}},
	)
	tcp := testObject(
		gvkTCP,
		"cp",
		map[string]any{
			"machineTemplate": map[string]any{
				"infrastructureRef": map[string]any{
					"kind": "TinkerbellMachineTemplate",
					"name": "cp-abc",
				},
			},
		},
	)
	client, _ := newFakeObjectClient(t, md, tcp)
	catalog := NewKindCatalog(
		loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"),
	)

	idx, err := TemplateReferences(ctx, client, catalog, "capi")
	if err != nil {
		t.Fatal(err)
	}
	if got := idx.Referrers(
		"TinkerbellMachineTemplate",
		"worker-old",
	); len(got) != 1 ||
		got[0] != "MachineDeployment/md-0" {
		t.Errorf("worker-old referrers = %v", got)
	}
	if got := idx.Referrers("TalosConfigTemplate", "worker-cfg"); len(got) != 1 {
		t.Errorf("bootstrap config ref = %v", got)
	}
	if got := idx.Referrers(
		"TinkerbellMachineTemplate",
		"cp-abc",
	); len(got) != 1 ||
		got[0] != "TalosControlPlane/cp" {
		t.Errorf("control plane referrers = %v (control-plane kinds come from the catalog)", got)
	}
	if got := idx.Referrers("TinkerbellMachineTemplate", "worker-new"); len(got) != 0 {
		t.Errorf("unreferenced = %v", got)
	}
}

func TestKindCatalog_ProvidersAndByKind(t *testing.T) {
	catalog := NewKindCatalog(
		loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"),
	)
	cps := catalog.Providers(ProviderTypeControlPlane)
	if len(cps) != 1 || cps[0].Name != "talos" {
		t.Errorf("control-plane providers = %v", cps)
	}
	gvk, err := catalog.ByKind("TinkerbellMachineTemplate")
	if err != nil || gvk.Group != "infrastructure.cluster.x-k8s.io" {
		t.Errorf("ByKind = %v %v", gvk, err)
	}
	if _, err := catalog.ByKind("Nope"); !errors.Is(err, ErrKindNotFound) {
		t.Errorf("unknown kind: %v", err)
	}
	for label, want := range map[string]ProviderKey{
		"cluster-api":               {Type: ProviderTypeCore, Name: "cluster-api"},
		"control-plane-talos":       {Type: ProviderTypeControlPlane, Name: "talos"},
		"infrastructure-tinkerbell": {Type: ProviderTypeInfrastructure, Name: "tinkerbell"},
		"ipam-in-cluster":           {Type: ProviderTypeIPAM, Name: "in-cluster"},
	} {
		if got, ok := providerKeyFromLabel(label); !ok || got != want {
			t.Errorf("%s = %v %v", label, got, ok)
		}
	}
	if _, ok := providerKeyFromLabel("something-else"); ok {
		t.Error("unknown label")
	}
}

func TestCollectRetiredTemplates(t *testing.T) {
	ctx := context.Background()
	md := testObject(
		gvkMD,
		"md-0",
		map[string]any{"template": map[string]any{"spec": map[string]any{
			"infrastructureRef": map[string]any{
				"apiGroup": "infrastructure.cluster.x-k8s.io",
				"kind":     "TinkerbellMachineTemplate",
				"name":     "worker-old",
			},
		}}},
	)
	client, fake := newFakeObjectClient(t, md)
	catalog := NewKindCatalog(
		loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"),
	)
	retired := []RecordedTemplate{
		{
			Name:       "worker-old",
			APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1",
			Kind:       "TinkerbellMachineTemplate",
		},
		{
			Name:       "worker-older",
			APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1",
			Kind:       "TinkerbellMachineTemplate",
		},
	}
	kept, err := CollectRetiredTemplates(ctx, client, catalog, "capi", retired)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || kept[0].Name != "worker-old" {
		t.Errorf("kept = %+v, want the referenced worker-old", kept)
	}
	var deleted []string
	for _, a := range fake.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok {
			deleted = append(deleted, d.GetName())
		}
	}
	if len(deleted) != 1 || deleted[0] != "worker-older" {
		t.Errorf("deleted = %v, want worker-older", deleted)
	}
}

// A delete that fails keeps its template in the returned list and the
// collection goes on: the templates after it are still visited, deleted when
// unreferenced, and every kept one is returned, since callers persist the
// list and would otherwise forget them.
func TestCollectRetiredTemplates_KeepsIteratingPastADeleteError(t *testing.T) {
	ctx := context.Background()
	md := testObject(
		gvkMD,
		"md-0",
		map[string]any{"template": map[string]any{"spec": map[string]any{
			"infrastructureRef": map[string]any{
				"apiGroup": "infrastructure.cluster.x-k8s.io",
				"kind":     "TinkerbellMachineTemplate",
				"name":     "worker-referenced",
			},
		}}},
	)
	client, fake := newFakeObjectClient(t, md)
	fake.PrependReactor(
		"delete",
		"tinkerbellmachinetemplates",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			if d, ok := action.(k8stesting.DeleteAction); !ok || d.GetName() != "worker-failing" {
				return false, nil, nil
			}
			return true, nil, apierrors.NewTooManyRequests("slow down", 1)
		},
	)
	catalog := NewKindCatalog(
		loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"),
	)
	template := func(name string) RecordedTemplate {
		return RecordedTemplate{
			Name:       name,
			APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1",
			Kind:       "TinkerbellMachineTemplate",
		}
	}
	retired := []RecordedTemplate{
		template("worker-failing"),
		template("worker-referenced"),
		template("worker-unreferenced"),
	}
	kept, err := CollectRetiredTemplates(ctx, client, catalog, "capi", retired)
	if err == nil || !strings.Contains(err.Error(), "worker-failing") ||
		!apierrors.IsTooManyRequests(err) {
		t.Fatalf("err = %v, want the failed delete", err)
	}
	if len(kept) != 2 || kept[0].Name != "worker-failing" || kept[1].Name != "worker-referenced" {
		t.Errorf("kept = %+v, want the failed and the referenced template, in order", kept)
	}
	var deleted []string
	for _, a := range fake.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok {
			deleted = append(deleted, d.GetName())
		}
	}
	if len(deleted) != 2 || deleted[1] != "worker-unreferenced" {
		t.Errorf("deletes = %v, want the later unreferenced template still deleted", deleted)
	}
}

func TestDeleteGeneratedClass(t *testing.T) {
	ctx := context.Background()
	cc := testObject(
		schema.GroupVersionKind{
			Group:   "cluster.x-k8s.io",
			Version: "v1beta2",
			Kind:    "ClusterClass",
		},
		"talos",
		map[string]any{},
	)
	tmpl := testObject(
		schema.GroupVersionKind{
			Group:   "infrastructure.cluster.x-k8s.io",
			Version: "v1beta2",
			Kind:    "TinkerbellMachineTemplate",
		},
		"talos-general-live",
		map[string]any{},
	)
	client, fake := newFakeObjectClient(t, cc, tmpl)
	catalog := NewKindCatalog(
		loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"),
	)
	err := DeleteGeneratedClass(ctx, client, catalog, "capi", "talos", []RecordedTemplate{
		{
			Name:       "talos-general-live",
			APIVersion: "infrastructure.cluster.x-k8s.io/v1beta2",
			Kind:       "TinkerbellMachineTemplate",
		},
		{
			Name:       "already-gone",
			APIVersion: "infrastructure.cluster.x-k8s.io/v1beta2",
			Kind:       "TinkerbellMachineTemplate",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var deleted []string
	for _, a := range fake.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok {
			deleted = append(deleted, d.GetResource().Resource+"/"+d.GetName())
		}
	}
	if len(deleted) != 3 || deleted[0] != "clusterclasses/talos" ||
		deleted[1] != "tinkerbellmachinetemplates/talos-general-live" {
		t.Errorf("deleted = %v, want the class, then its templates", deleted)
	}
}

// crdObjects converts CRD fixtures to the unstructured objects the fake
// dynamic client serves.
func crdObjects(t *testing.T, crds []apiextv1.CustomResourceDefinition) []runtime.Object {
	t.Helper()
	out := make([]runtime.Object, 0, len(crds))
	for i := range crds {
		crds[i].APIVersion, crds[i].Kind = "apiextensions.k8s.io/v1", "CustomResourceDefinition"
		raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&crds[i])
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, &unstructured.Unstructured{Object: raw})
	}
	return out
}

// Catalog reads the provider CRDs through the client's own dynamic client
// (no second kubeconfig parse or clientset), only those carrying the
// provider label.
func TestObjectClient_Catalog(t *testing.T) {
	crds := loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml")
	other := apiextv1.CustomResourceDefinition{}
	other.Name = "hardware.tinkerbell.org"
	other.Spec.Group = "tinkerbell.org"
	other.Spec.Names = apiextv1.CustomResourceDefinitionNames{Kind: "Hardware", Plural: "hardware"}
	other.Spec.Versions = []apiextv1.CustomResourceDefinitionVersion{
		{Name: "v1alpha1", Served: true, Storage: true},
	}
	client, _ := newFakeObjectClient(t, crdObjects(t, append(crds, other))...)

	catalog, err := client.Catalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v, err := catalog.CoreVersion(); err != nil || v != "v1beta2" {
		t.Errorf("CoreVersion = %q, %v", v, err)
	}
	gvk, err := catalog.Resolve(ProviderKey{ProviderTypeInfrastructure, "tinkerbell"}, "Cluster")
	if err != nil || gvk.Kind != "TinkerbellCluster" || gvk.Version != "v1beta2" {
		t.Errorf("Resolve = %v, %v", gvk, err)
	}
	if _, err := catalog.ByKind("Hardware"); !errors.Is(err, ErrKindNotFound) {
		t.Errorf("a CRD without the provider label is not in the catalog: %v", err)
	}
}

// failingMapper answers every mapping with err.
type failingMapper struct {
	meta.RESTMapper
	err error
}

func (m failingMapper) RESTMapping(schema.GroupKind, ...string) (*meta.RESTMapping, error) {
	return nil, m.err
}

// A discovery reset cures a kind the cache does not know, not a transport
// error: the mapper is reset and retried only on NoMatch.
func TestObjectClient_ResetsTheMapperOnlyWhenNothingMatches(t *testing.T) {
	ctx := context.Background()
	resets := 0
	noMatch := &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "x.io", Kind: "Nope"}}
	client := NewObjectClientFor(
		&Cluster{Name: "mgmt"},
		dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()),
		failingMapper{err: noMatch},
		func() { resets++ },
		"test",
	)
	if _, err := client.Get(
		ctx,
		schema.GroupVersionKind{Group: "x.io", Version: "v1", Kind: "Nope"},
		"capi",
		"a",
	); !errors.Is(
		err,
		ErrObjectNotFound,
	) {
		t.Errorf("an unknown kind after a reset is not found: %v", err)
	}
	if resets != 1 {
		t.Errorf("%d resets, want one for NoMatch", resets)
	}

	resets = 0
	transport := errors.New("dial tcp 10.0.0.10:6443: i/o timeout")
	client = NewObjectClientFor(
		&Cluster{Name: "mgmt"},
		dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()),
		failingMapper{err: transport},
		func() { resets++ },
		"test",
	)
	if _, err := client.Get(ctx, gvkMD, "capi", "a"); !errors.Is(err, transport) {
		t.Errorf("a transport error is returned as it is: %v", err)
	}
	if resets != 0 {
		t.Errorf("%d resets, want none for a transport error", resets)
	}
}

func namespaceObject(name, uid string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]any{"name": name, "uid": uid},
	}}
}

// getCore reads a core kind by its fixed resource, without the mapper.
func TestObjectClient_GetCore(t *testing.T) {
	ctx := context.Background()
	client, fake := newFakeObjectClient(t, namespaceObject("kube-system", "uid-ks"))
	// A mapper that fails everything: a read that consulted it would fail.
	noMapper := NewObjectClientFor(
		client.cluster,
		fake,
		failingMapper{err: errors.New("discovery is not consulted")},
		nil,
		"test",
	)
	ns, err := noMapper.getCore(ctx, namespacesGVR, "", "kube-system")
	if err != nil || string(ns.GetUID()) != "uid-ks" {
		t.Fatalf("getCore = %v, %v", ns, err)
	}
	if _, err := noMapper.getCore(
		ctx,
		namespacesGVR,
		"",
		"nope",
	); !errors.Is(
		err,
		ErrObjectNotFound,
	) {
		t.Errorf("missing: %v", err)
	}
}

func TestObjectClient_PreferredGVK(t *testing.T) {
	client, _ := newFakeObjectClient(t)
	gvk, err := client.PreferredGVK(schema.GroupKind{Group: "tinkerbell.org", Kind: "Hardware"})
	if err != nil {
		t.Fatal(err)
	}
	if gvk.Group != "tinkerbell.org" || gvk.Kind != "Hardware" || gvk.Version == "" {
		t.Errorf("gvk = %v", gvk)
	}
	if _, err := client.PreferredGVK(
		schema.GroupKind{Group: "nope.example", Kind: "Thing"},
	); err == nil {
		t.Error("an unserved kind must be an error")
	}
}

// A server-side-apply conflict names the field managers the API server
// reports and the way out, without naming an attribute only some resources
// have.
func TestObjectClient_ApplyConflictNamesTheManagers(t *testing.T) {
	ctx := context.Background()
	client, fake := newFakeObjectClient(t)
	fake.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa, ok := action.(k8stesting.PatchAction)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType {
			return false, nil, nil
		}
		return true, nil, apierrors.NewApplyConflict([]meta_v1.StatusCause{
			{
				Type:    meta_v1.CauseTypeFieldManagerConflict,
				Message: `conflict with "capt-controller" using v1alpha1`,
				Field:   ".spec.interfaces",
			},
			{
				Type:    meta_v1.CauseTypeFieldManagerConflict,
				Message: `conflict with "capt-controller" using v1alpha1`,
				Field:   ".metadata.labels.x",
			},
			{
				Type:    meta_v1.CauseTypeFieldManagerConflict,
				Message: `conflict with "kubectl"`,
				Field:   ".spec.disks",
			},
		}, "Apply failed with 3 conflicts")
	})
	obj := testObject(gvkMachineTemplate, "worker-abc", map[string]any{"a": int64(1)})
	_, err := client.Apply(ctx, obj, false)
	if err == nil {
		t.Fatal("want the conflict")
	}
	msg := err.Error()
	for _, want := range []string{
		"applying TinkerbellMachineTemplate capi/worker-abc",
		`owned by another field manager ("capt-controller" using v1alpha1, "kubectl")`,
		"take it over or set the resource's force option where it has one",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "force_conflicts") {
		t.Errorf("error %q names an attribute only capi_object has", msg)
	}
	if !apierrors.IsConflict(err) {
		t.Error("the API error must stay in the chain")
	}

	// A conflict without causes still says what to do.
	if got := conflictManagers(errors.New("plain")); got != "" {
		t.Errorf("conflictManagers(plain) = %q", got)
	}
}
