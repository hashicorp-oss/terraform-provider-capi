// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

// The destructive paths of the dependent resources, driven through the
// provider server on the merging-SSA fake: what a green CI shipped with no
// coverage before (clusterctl is never involved).

// deleteViaServer runs a resource's Delete through the provider server from
// the given state and returns the response's diagnostics.
func deleteViaServer(
	t *testing.T,
	typeName string,
	s schema.Schema,
	state tftypes.Value,
) []*tfprotov6.Diagnostic {
	t.Helper()
	ctx := context.Background()
	typ := s.Type().TerraformType(ctx)
	dv := func(v tftypes.Value) *tfprotov6.DynamicValue {
		d, err := tfprotov6.NewDynamicValue(typ, v)
		if err != nil {
			t.Fatal(err)
		}
		return &d
	}
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName:     typeName,
		PriorState:   dv(state),
		PlannedState: dv(tftypes.NewValue(typ, nil)),
		Config:       dv(tftypes.NewValue(typ, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp.Diagnostics
}

// timeoutsWithDelete is a timeouts value with only delete set.
func timeoutsWithDelete(d string) timeouts.Value {
	return timeouts.Value{
		Object: types.ObjectValueMust(
			map[string]attr.Type{
				"create": types.StringType,
				"delete": types.StringType,
				"update": types.StringType,
			},
			map[string]attr.Value{
				"create": types.StringNull(),
				"delete": types.StringValue(d),
				"update": types.StringNull(),
			},
		),
	}
}

var (
	gvkClusterV1beta2 = k8sschema.GroupVersionKind{
		Group:   "cluster.x-k8s.io",
		Version: "v1beta2",
		Kind:    "Cluster",
	}
	gvkConfigMap = k8sschema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}
	gvkSecret    = k8sschema.GroupVersionKind{Version: "v1", Kind: "Secret"}
)

// --- capi_cluster_resource_set ---

func resourceSetCatalog() *capi.KindCatalog {
	const addons = "addons.cluster.x-k8s.io"
	return capi.NewKindCatalog([]apiextv1.CustomResourceDefinition{
		testCRD(
			"clusters.cluster.x-k8s.io",
			"cluster.x-k8s.io",
			"Cluster",
			"clusters",
			"cluster-api",
			"v1beta2",
		),
		testCRD(
			"clusterresourcesets."+addons,
			addons,
			"ClusterResourceSet",
			"clusterresourcesets",
			"cluster-api",
			"v1beta2",
		),
		testCRD(
			"clusterresourcesetbindings."+addons,
			addons,
			"ClusterResourceSetBinding",
			"clusterresourcesetbindings",
			"cluster-api",
			"v1beta2",
		),
	})
}

// labelledCluster is a Cluster the set's selector (env=test) matches.
func labelledCluster(namespace, name string) *unstructured.Unstructured {
	return newObject(gvkClusterV1beta2, namespace, name, map[string]string{"env": "test"}, nil)
}

// Destroying a set with prune deletes, on every matched cluster that has a
// kubeconfig, the objects it applied in reverse order, warns for a cluster
// without one, then deletes the set and the ConfigMaps and Secrets holding
// its manifests.
func TestClusterResourceSetResource_DeletePrunesTheWorkloads(t *testing.T) {
	ctx := context.Background()
	gvkSet := gvkFor("addons.cluster.x-k8s.io/v1beta2", "ClusterResourceSet")
	set := newObject(gvkSet, "capi", "addons", nil, nil)
	holder := newObject(
		gvkConfigMap,
		"capi",
		"addons-0",
		map[string]string{resourceSetLabel: "addons"},
		nil,
	)
	client, fake := fakeObjectClient(t, gvkClusterV1beta2, gvkSet, gvkConfigMap, gvkSecret)
	for _, obj := range []*unstructured.Unstructured{
		labelledCluster("capi", "prod"), labelledCluster("capi", "nokube"), set, holder,
	} {
		if err := fake.Tracker().Add(obj); err != nil {
			t.Fatal(err)
		}
	}
	workload, workloadFake := fakeObjectClient(t, gvkConfigMap, gvkSecret)
	for _, obj := range []*unstructured.Unstructured{
		newObject(gvkConfigMap, "x", "a", nil, nil), newObject(gvkSecret, "x", "b", nil, nil),
	} {
		if err := workloadFake.Tracker().Add(obj); err != nil {
			t.Fatal(err)
		}
	}
	client = client.WithKindResolver(&countingResolver{catalog: resourceSetCatalog()}).
		WithWorkloadClients(func(_ context.Context, _, cluster, _ string) (*capi.ObjectClient, func(), error) {
			if cluster == "nokube" {
				return nil, func() {}, capi.ErrNoKubeconfig
			}
			return workload, func() {}, nil
		})
	stubObjectClient(t, client)

	s := schemaOf(t, NewClusterResourceSetResource())
	m := storedResourceSet(t)
	m.Prune = types.BoolValue(true)
	m.ClusterSelector = types.MapValueMust(types.StringType, map[string]attr.Value{
		"env": types.StringValue("test"),
	})
	m.Objects = types.ListValueMust(
		types.ObjectType{AttrTypes: appliedObjectAttrTypes()},
		[]attr.Value{
			types.ObjectValueMust(appliedObjectAttrTypes(), map[string]attr.Value{
				"api_version": types.StringValue("v1"), "kind": types.StringValue("ConfigMap"),
				"namespace": types.StringValue("x"), "name": types.StringValue("a"),
			}),
			types.ObjectValueMust(appliedObjectAttrTypes(), map[string]attr.Value{
				"api_version": types.StringValue("v1"), "kind": types.StringValue("Secret"),
				"namespace": types.StringValue("x"), "name": types.StringValue("b"),
			}),
		},
	)
	diags := deleteViaServer(t, "capi_cluster_resource_set", s, modelRaw(t, s, &m))
	if errs := diagnosticsOf(diags, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatalf("errors = %v", errs)
	}
	warnings := diagnosticsOf(diags, tfprotov6.DiagnosticSeverityWarning)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "nokube") {
		t.Errorf("warnings = %v, want one for the cluster without a kubeconfig", warnings)
	}
	var deleted []string
	for _, a := range workloadFake.Actions() {
		if da, ok := a.(k8stesting.DeleteAction); ok {
			deleted = append(deleted, da.GetResource().Resource+"/"+da.GetName())
		}
	}
	if strings.Join(deleted, ",") != "secrets/b,configmaps/a" {
		t.Errorf(
			"pruned %v, want the objects in reverse order on the one reachable cluster",
			deleted,
		)
	}
	for _, gone := range []struct {
		gvk       k8sschema.GroupVersionKind
		namespace string
		name      string
	}{{gvkSet, "capi", "addons"}, {gvkConfigMap, "capi", "addons-0"}} {
		if _, err := client.Get(
			ctx,
			gone.gvk,
			gone.namespace,
			gone.name,
		); !errors.Is(
			err,
			capi.ErrObjectNotFound,
		) {
			t.Errorf("%s %s/%s still there: %v", gone.gvk.Kind, gone.namespace, gone.name, err)
		}
	}
}

// --- capi_helm_chart_proxy ---

// Destroying a proxy whose releases belong to clusters that no longer exist
// cannot finish on its own (CAAPH uninstalls through those clusters);
// without force_delete it is an error naming the clusters, with it the
// orphaned releases' finalizers are stripped and the proxy goes.
func TestHelmChartProxyResource_ForceDeleteStripsOrphanedReleases(t *testing.T) {
	ctx := context.Background()
	gvkProxy := gvkFor("addons.cluster.x-k8s.io/v1alpha1", "HelmChartProxy")
	gvkRelease := gvkFor("addons.cluster.x-k8s.io/v1alpha1", "HelmReleaseProxy")
	build := func(t *testing.T) (*capi.ObjectClient, func() []string) {
		t.Helper()
		client, fake := fakeObjectClient(t, gvkProxy, gvkRelease, gvkClusterV1beta2)
		release := releaseObject("gone", "deployed", 1, 1, 1, true, "")
		release.SetFinalizers([]string{"helmreleaseproxy.addons.cluster.x-k8s.io"})
		for _, obj := range []*unstructured.Unstructured{helmProxyObject(1, 1, []string{"gone"}, nil), release} {
			if _, err := client.Apply(ctx, obj, false); err != nil {
				t.Fatal(err)
			}
		}
		// CAAPH keeps the proxy until its releases are gone: the fake
		// refuses the delete until a release's finalizers were patched.
		released := false
		fake.PrependReactor(
			"patch",
			"helmreleaseproxys",
			func(k8stesting.Action) (bool, runtime.Object, error) {
				released = true
				return false, nil, nil
			},
		)
		fake.PrependReactor(
			"delete",
			"helmchartproxys",
			func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, nil
			},
		)
		fake.PrependReactor(
			"get",
			"helmchartproxys",
			func(a k8stesting.Action) (bool, runtime.Object, error) {
				get, ok := a.(k8stesting.GetAction)
				if !ok || !released {
					return false, nil, nil
				}
				return true, nil, apierrors.NewNotFound(
					k8sschema.GroupResource{Group: gvkProxy.Group, Resource: "helmchartproxys"},
					get.GetName(),
				)
			},
		)
		client = client.WithKindResolver(&countingResolver{catalog: caaphCatalog()})
		return client, func() []string {
			obj, err := client.Get(ctx, gvkRelease, "capi", "cilium-gone")
			if err != nil {
				t.Fatal(err)
			}
			return obj.GetFinalizers()
		}
	}
	s := schemaOf(t, NewHelmChartProxyResource())

	client, finalizers := build(t)
	stubHelmChartProxyClient(t, client)
	m := storedHelmChartProxy(t)
	m.Timeouts = timeoutsWithDelete("2s")
	diags := deleteViaServer(t, "capi_helm_chart_proxy", s, modelRaw(t, s, &m))
	errs := diagnosticsOf(diags, tfprotov6.DiagnosticSeverityError)
	if len(errs) != 1 || !strings.Contains(errs[0], "gone") ||
		!strings.Contains(errs[0], "force_delete") {
		t.Errorf("errors = %v, want one naming the orphaned cluster and force_delete", errs)
	}
	if len(finalizers()) != 1 {
		t.Error("without force_delete the release keeps its finalizer")
	}

	client, finalizers = build(t)
	stubHelmChartProxyClient(t, client)
	m.ForceDelete = types.BoolValue(true)
	diags = deleteViaServer(t, "capi_helm_chart_proxy", s, modelRaw(t, s, &m))
	if errs := diagnosticsOf(diags, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatalf("errors = %v", errs)
	}
	if len(finalizers()) != 0 {
		t.Errorf("finalizers = %v, want them stripped from the orphaned release", finalizers())
	}
}

// --- capi_machine_deployment ---

// Destroying a topology entry removes it from the Cluster and waits for the
// topology controller to delete the realised MachineDeployment: one that
// stays is an error after the delete timeout, one already gone is done.
func TestMachineDeploymentResource_DeleteWaitsForTheRealisedMachineDeployment(t *testing.T) {
	ctx := context.Background()
	gvkMD := gvkFor("cluster.x-k8s.io/v1beta2", "MachineDeployment")
	cluster := clusterObject("v1beta2", map[string]any{
		"class":   "talos",
		"version": "v1.34.0",
		"workers": map[string]any{"machineDeployments": []any{
			map[string]any{"class": "general", "name": "workers"},
		}},
	}, nil)
	client, fake := fakeObjectClient(t, gvkClusterV1beta2, gvkMD)
	realised := newObject(gvkMD, "capi", "prod-workers-abc", nil, nil)
	for _, obj := range []*unstructured.Unstructured{cluster, realised} {
		if err := fake.Tracker().Add(obj); err != nil {
			t.Fatal(err)
		}
	}
	client = client.WithKindResolver(&countingResolver{catalog: fixtureCatalog(t, "core.yaml")})
	stubNodeGroupClients(t, client)

	s := schemaOf(t, NewMachineDeploymentResource())
	m := directNodeGroupModel(t)
	m.ID = types.StringValue("capi/workers")
	m.Infrastructure = types.ObjectNull(nodeGroupSpecAttrTypes())
	m.Bootstrap = types.ObjectNull(nodeGroupSpecAttrTypes())
	m.Class = mustObject(t, ctx, nodeGroupClassAttrTypes(), nodeGroupClassModel{
		Name:      types.StringValue("general"),
		Variables: types.DynamicNull(),
	})
	m.ObjectName = types.StringValue("prod-workers-abc")
	m.LastOperation = recordedOperation(t)
	m.Timeouts = timeoutsWithDelete("2s")

	diags := deleteViaServer(t, "capi_machine_deployment", s, modelRaw(t, s, &m))
	errs := diagnosticsOf(diags, tfprotov6.DiagnosticSeverityError)
	if len(errs) != 1 || !strings.HasPrefix(errs[0], "Waiting for machine deployment deletion") {
		t.Errorf("errors = %v, want the deletion wait to time out", errs)
	}
	live, err := client.Get(ctx, gvkClusterV1beta2, "capi", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if mds, _, _ := unstructured.NestedSlice(
		live.Object,
		"spec",
		"topology",
		"workers",
		"machineDeployments",
	); len(
		mds,
	) != 0 {
		t.Errorf("topology entries = %v, want the group's removed", mds)
	}

	// The controller removed the realised MachineDeployment: done.
	if err := fake.Tracker().
		Delete(gvkMD.GroupVersion().WithResource("machinedeployments"), "capi", "prod-workers-abc"); err != nil {
		t.Fatal(err)
	}
	diags = deleteViaServer(t, "capi_machine_deployment", s, modelRaw(t, s, &m))
	if errs := diagnosticsOf(diags, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Errorf("errors = %v", errs)
	}
}

// --- capi_object ---

// Destroying an object deletes it and waits for it to be gone.
func TestObjectResource_DeleteRemovesTheObject(t *testing.T) {
	ctx := context.Background()
	client, _ := mergingObjectClient(t)
	stubObjectClient(t, client)
	s := objectSchema(t)
	stored := createHardware(t, s, map[string]any{"agentID": seedMAC}, nil)
	resp := &resource.DeleteResponse{}
	NewObjectResource().Delete(ctx, resource.DeleteRequest{
		State: tfsdk.State{Schema: s.Schema, Raw: rawOf(t, s, &stored)},
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if _, err := client.Get(
		ctx,
		gvkHardware,
		"tinkerbell",
		"nuc",
	); !errors.Is(
		err,
		capi.ErrObjectNotFound,
	) {
		t.Errorf("after delete: %v, want not found", err)
	}
}
