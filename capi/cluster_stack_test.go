// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"os"
	"reflect"
	"slices"
	"sort"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// talosPlan is the talos example's planned capi_cluster, as
// testdata/v7/talos-plan.json records it (credentials redacted).
func talosPlan(t *testing.T) *clusterResourceModel {
	t.Helper()
	ctx := context.Background()
	var resp resource.SchemaResponse
	NewClusterResource().Schema(ctx, resource.SchemaRequest{}, &resp)
	data, err := os.ReadFile("testdata/v7/talos-plan.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := tftypes.ValueFromJSONWithOpts(
		data,
		resp.Schema.Type().TerraformType(ctx),
		tftypes.ValueFromJSONOpts{IgnoreUndefinedAttributes: false},
	)
	if err != nil {
		t.Fatal(err)
	}
	var m clusterResourceModel
	if d := (tfsdk.Plan{Schema: resp.Schema, Raw: raw}).Get(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	return &m
}

// liveTalosVariableNames are the topology variables the live talos Cluster
// carries (internal/capi/testdata/live/talos).
func liveTalosVariableNames(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile("../internal/capi/testdata/live/talos/class.yaml")
	if err != nil {
		t.Fatal(err)
	}
	objs, err := capi.DecodeDocuments(data)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, o := range objs {
		if o.GetKind() != "Cluster" {
			continue
		}
		vars, _, _ := unstructured.NestedSlice(o.Object, "spec", "topology", "variables")
		for _, v := range vars {
			names = append(names, v.(map[string]any)["name"].(string)) //nolint:forcetypeassert
		}
	}
	sort.Strings(names)
	return names
}

func talosRenderCatalog(t *testing.T) *capi.KindCatalog {
	t.Helper()
	return fixtureCatalog(
		t,
		"core.yaml",
		"capt.yaml",
		"cacppt.yaml",
		"cabpt.yaml",
		"ipam-in-cluster.yaml",
	)
}

func TestBuildCreateOptions_TalosExample(t *testing.T) {
	ctx := context.Background()
	opts, d := buildCreateOptionsV7(ctx, talosPlan(t), nil, map[string]string{"talos-cp-b": "pw"})
	if d.HasError() {
		t.Fatal(d)
	}
	if opts.Stack == nil {
		t.Fatal("no stack")
	}
	c := capi.StackCluster{
		Name:              "talos",
		Namespace:         "tinkerbell",
		KubernetesVersion: "v1.37.0",
		Network:           opts.Network,
	}
	gen, err := capi.StackGenerateOptions(c, *opts.Stack, talosRenderCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	var workers []string
	for name := range gen.Class.Workers {
		workers = append(workers, name)
	}
	if !slices.Equal(workers, []string{capi.PlaceholderWorkerClass}) {
		t.Errorf("worker classes = %v, want the placeholder only", workers)
	}
	var vars []string
	for name := range gen.Variables {
		vars = append(vars, name)
	}
	sort.Strings(vars)
	if want := liveTalosVariableNames(t); !slices.Equal(vars, want) {
		t.Errorf("topology variables = %v, want the live cluster's %v", vars, want)
	}
	if gen.Variables["talosVersion"] != "v1.13.0" || gen.Variables["ipPool"] != "talos-nodes" {
		t.Errorf("variables = %v", gen.Variables)
	}
	if *gen.ControlPlane.Replicas != 3 {
		t.Errorf("replicas = %d, want the three machines", *gen.ControlPlane.Replicas)
	}
	if got := gen.ControlPlane.Spec["rolloutStrategy"].(map[string]any)["type"]; got != "OnDelete" { //nolint:forcetypeassert
		t.Errorf("rollout = %v, want OnDelete", got)
	}
	if gen.ClusterAnnotations[capi.NodeNetworkAnnotation] == "" {
		t.Error("the node network is recorded on the Cluster for the pools")
	}

	// Three machines, the first by name the seed; only the password this
	// apply sends.
	var names []string
	for _, m := range opts.Machines {
		names = append(names, m.Name)
		if m.Role != "controlplane" || m.BMC == nil || m.BMC.Username != "REDACTED" {
			t.Errorf("machine %s = %+v", m.Name, m)
		}
		if want := map[string]string{"talos-cp-b": "pw"}[m.Name]; m.BMC.Password != want {
			t.Errorf("machine %s password sent = %q, want %q", m.Name, m.BMC.Password, want)
		}
	}
	if !slices.Equal(names, []string{"talos-cp-a", "talos-cp-b", "talos-cp-c"}) ||
		opts.SeedMachine != "talos-cp-a" {
		t.Errorf("machines = %v, seed %q", names, opts.SeedMachine)
	}
	wantSeed := capi.NetworkSeed{
		Prefix:      24,
		Gateway:     "10.1.40.1",
		Nameservers: []string{"10.1.40.1", "1.1.1.1"},
		Routes:      []capi.Route{{Destination: "10.1.40.100/32", Gateway: "10.1.40.1"}},
	}
	if !reflect.DeepEqual(opts.NodeNetwork, wantSeed) {
		t.Errorf("node network = %+v", opts.NodeNetwork)
	}
	if opts.ManageInventory || len(opts.Inventory) != 0 {
		t.Error("a v7 cluster's machines are not v6 inventory")
	}

	// The stack's objects: the install Task; a pool the configuration
	// names renders nothing, and cni is null.
	objs, err := capi.StackObjects(c, *opts.Stack, talosRenderCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 1 || objs[0].GetKind() != "Task" || objs[0].GetName() != "talos-install" {
		t.Errorf("stack objects = %v, want the install Task", objs)
	}

	// With cni set, its proxy too.
	plan := talosPlan(t)
	plan.CNI = mustObject(t, ctx, cniAttrTypes(), cniModel{
		Cilium: mustObject(t, ctx, ciliumAttrTypes(), ciliumModel{
			Version:    types.StringValue("1.18.0"),
			Repository: types.StringNull(),
			Values:     types.StringNull(),
		}),
	})
	opts, d = buildCreateOptionsV7(ctx, plan, nil, nil)
	if d.HasError() {
		t.Fatal(d)
	}
	objs, err = capi.StackObjects(c, *opts.Stack, talosRenderCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 2 || objs[1].GetKind() != "HelmChartProxy" {
		t.Errorf("stack objects with cni = %v", objs)
	}
}

func TestBuildCreateOptions_OverridesMergeLast(t *testing.T) {
	ctx := context.Background()
	c := capi.StackCluster{Name: "talos", Namespace: "tinkerbell", KubernetesVersion: "v1.37.0"}
	render := func(plan *clusterResourceModel) map[string]any {
		t.Helper()
		opts, d := buildCreateOptionsV7(ctx, plan, nil, nil)
		if d.HasError() {
			t.Fatal(d)
		}
		gen, err := capi.StackGenerateOptions(c, *opts.Stack, talosRenderCatalog(t))
		if err != nil {
			t.Fatal(err)
		}
		return gen.ControlPlane.Spec
	}
	plain := render(talosPlan(t))

	plan := talosPlan(t)
	var override map[string]any
	if err := yaml.Unmarshal([]byte(`
control_plane_template:
  spec:
    template:
      spec:
        controlPlaneConfig:
          controlplane:
            talosVersion: v1.13.1
`), &override); err != nil {
		t.Fatal(err)
	}
	v, d := dynamicFromGo(override)
	if d.HasError() {
		t.Fatal(d)
	}
	plan.Overrides = v
	got := render(plan)

	want := capi.BuildSpec(plain, map[string]any{
		"controlPlaneConfig": map[string]any{
			"controlplane": map[string]any{"talosVersion": "v1.13.1"},
		},
	})
	if !reflect.DeepEqual(got, want) {
		t.Errorf(
			"TalosControlPlaneTemplate spec = %v,\nwant only controlPlaneConfig.controlplane.talosVersion added: %v",
			got,
			want,
		)
	}
	if reflect.DeepEqual(got, plain) {
		t.Error("the override changed nothing")
	}
}

func TestBuildCreateOptions_UnknownOverrideIsAnError(t *testing.T) {
	ctx := context.Background()
	plan := talosPlan(t)
	v, d := dynamicFromGo(map[string]any{"cluster_class": map[string]any{}})
	if d.HasError() {
		t.Fatal(d)
	}
	plan.Overrides = v
	if _, d := buildCreateOptionsV7(ctx, plan, nil, nil); !d.HasError() {
		t.Error("an unknown override key must be an error")
	}
}

// An update prunes what the prior configuration rendered: its stack and
// its machines.
func TestBuildCreateOptions_CarriesThePriorRendering(t *testing.T) {
	ctx := context.Background()
	prior := talosPlan(t)
	opts, d := buildCreateOptionsV7(ctx, talosPlan(t), prior, nil)
	if d.HasError() {
		t.Fatal(d)
	}
	if opts.PreviousStack == nil || len(opts.PreviousMachines) != 3 {
		t.Errorf("previous stack %v, machines %d", opts.PreviousStack, len(opts.PreviousMachines))
	}
}
