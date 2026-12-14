// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A refresh stores no observation: a Cluster whose conditions and
// description moved reads back as the prior state.
func TestClusterRead_StoresNoObservation(t *testing.T) {
	stubClusterManager(t, clusterStub{
		spec:         directClusterSpec("dev-control-plane", nil),
		controlPlane: kubeadmControlPlane("default", "dev-control-plane", "v1.31.0", 1),
	})
	state := storedExternalCluster(t)
	server := newClusterServer(t)
	resp := readCluster(t, server, &state, nil)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatal(errs)
	}
	got, err := resp.NewState.Unmarshal(server.typ)
	if err != nil {
		t.Fatal(err)
	}
	prior, err := server.dv(t, &state).Unmarshal(server.typ)
	if err != nil {
		t.Fatal(err)
	}
	if diff, _ := prior.Diff(got); len(diff) != 0 {
		for _, d := range diff {
			t.Errorf("refresh changed %s: %v -> %v", d.Path, d.Value1, d.Value2)
		}
	}
}

// liveFor is LiveInputs agreeing with talosPlan.
func liveFor() *capi.LiveInputs {
	return &capi.LiveInputs{
		Topology:             true,
		KubernetesVersion:    "v1.37.0",
		ControlPlaneReplicas: new(int64(3)),
		Network: capi.NetworkConfig{
			ControlPlaneEndpoint: &capi.APIEndpoint{Host: "10.1.40.100", Port: 6443},
			PodCIDRs:             []string{"10.42.0.0/16"},
			ServiceCIDRs:         []string{"10.43.0.0/16"},
		},
	}
}

func TestClusterRead_RefreshesInputsByContent(t *testing.T) {
	ctx := context.Background()
	m := talosPlan(t)
	before := *m
	if d := refreshIntent(ctx, m, liveFor()); d.HasError() {
		t.Fatal(d)
	}
	if !m.KubernetesVersion.Equal(before.KubernetesVersion) || !m.Network.Equal(before.Network) ||
		!m.ControlPlane.Equal(before.ControlPlane) {
		t.Errorf("an agreeing cluster changed the state")
	}

	live := liveFor()
	live.KubernetesVersion = "v1.38.0"
	live.Network.PodCIDRs = []string{"10.200.0.0/16"}
	live.ControlPlaneReplicas = new(int64(5))
	if d := refreshIntent(ctx, m, live); d.HasError() {
		t.Fatal(d)
	}
	if m.KubernetesVersion.ValueString() != "v1.38.0" {
		t.Errorf("kubernetes_version = %v, want the live v1.38.0", m.KubernetesVersion)
	}
	n := objectAttrs(m.Network)
	if want := types.ListValueMust(
		types.StringType,
		[]attr.Value{types.StringValue("10.200.0.0/16")},
	); !n["pods"].Equal(want) {
		t.Errorf("network.pods = %v, want %v", n["pods"], want)
	}
	if !n["nodes"].Equal(objectAttrs(before.Network)["nodes"]) ||
		!n["services"].Equal(objectAttrs(before.Network)["services"]) {
		t.Error("network.nodes is never refreshed (B2), and services agreed")
	}
	// replicas is unset (it follows the machines): never drift.
	if r := objectAttrs(m.ControlPlane)["replicas"]; !r.IsNull() {
		t.Errorf("control_plane.replicas = %v, want it left unset", r)
	}

	// A configured replica count is refreshed.
	cp := objectAttrs(m.ControlPlane)
	cp["replicas"] = types.Int64Value(3)
	m.ControlPlane = types.ObjectValueMust(m.ControlPlane.AttributeTypes(ctx), cp)
	if d := refreshIntent(ctx, m, live); d.HasError() {
		t.Fatal(d)
	}
	if r := objectAttrs(m.ControlPlane)["replicas"]; !r.Equal(types.Int64Value(5)) {
		t.Errorf("control_plane.replicas = %v, want the live 5", r)
	}
}

// After an apply, a refresh that saw only controller-written status plans
// nothing.
func TestClusterPlan_NoChangeIsEmpty(t *testing.T) {
	ctx := context.Background()
	stubClusterManager(t, clusterStub{
		spec:         directClusterSpec("dev-control-plane", nil),
		controlPlane: kubeadmControlPlane("default", "dev-control-plane", "v1.31.0", 1),
	})
	stored := storedExternalCluster(t)
	var cp controlPlaneSpecModel
	if d := stored.ControlPlane.As(ctx, &cp, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	cp.Replicas = types.Int64Value(1) // the computed default an apply stores
	stored.ControlPlane = mustObject(t, ctx, controlPlaneSpecAttrTypes(), cp)
	server := newClusterServer(t)
	read := readCluster(t, server, &stored, nil)
	raw, err := read.NewState.Unmarshal(server.typ)
	if err != nil {
		t.Fatal(err)
	}
	st := tfsdk.State{Schema: server.schema, Raw: raw}
	// The configuration is the state without what only the provider sets.
	computed := map[string]bool{
		"id": true, "endpoint": true, "ca_certificate": true,
		"phase": true, "ref": true, "provider_secrets": true,
	}
	cfgRaw, err := tftypes.Transform(
		raw,
		func(p *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
			steps := p.Steps()
			if len(steps) == 2 && steps[0] == tftypes.AttributeName("control_plane") &&
				steps[1] == tftypes.AttributeName("replicas") {
				return tftypes.NewValue(v.Type(), nil), nil // left to its default
			}
			if len(steps) == 1 {
				if name, ok := steps[0].(tftypes.AttributeName); ok && computed[string(name)] {
					return tftypes.NewValue(v.Type(), nil), nil
				}
			}
			return v, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	config := tfsdk.State{Schema: server.schema, Raw: cfgRaw}
	resp := planThroughServer(t, ctx, st, st, config, nil)
	planned, err := resp.PlannedState.Unmarshal(server.typ)
	if err != nil {
		t.Fatal(err)
	}
	if diff, _ := raw.Diff(planned); len(diff) != 0 {
		for _, d := range diff {
			t.Errorf("plan changes %s: %v -> %v", d.Path, d.Value1, d.Value2)
		}
	}
	if len(resp.RequiresReplace) != 0 {
		t.Errorf("replace at %v", resp.RequiresReplace)
	}
}

func TestClusterDataSource_ReportsConditionsMachinesPools(t *testing.T) {
	ctx := context.Background()
	machine := func(name, phase string) unstructured.Unstructured {
		m := unstructured.Unstructured{Object: map[string]any{
			"status": map[string]any{"phase": phase},
		}}
		m.SetName(name)
		return m
	}
	md := func(name string, ready, desired int64) unstructured.Unstructured {
		m := unstructured.Unstructured{Object: map[string]any{
			"spec":   map[string]any{"replicas": desired},
			"status": map[string]any{"readyReplicas": ready},
		}}
		m.SetName(name)
		m.SetLabels(map[string]string{"topology.cluster.x-k8s.io/deployment-name": "general"})
		return m
	}
	var data clusterDataSourceModel
	d := populateClusterMembers(
		ctx,
		&data,
		[]unstructured.Unstructured{machine("cp-b", "Running"), machine("cp-a", "Provisioning")},
		[]unstructured.Unstructured{md("talos-general-x7", 2, 3)},
	)
	if d.HasError() {
		t.Fatal(d)
	}
	var machines []clusterMachineModel
	if d := data.Machines.ElementsAs(ctx, &machines, false); d.HasError() {
		t.Fatal(d)
	}
	if len(machines) != 2 || machines[0].Name.ValueString() != "cp-a" ||
		machines[0].Phase.ValueString() != "Provisioning" ||
		machines[1].Phase.ValueString() != "Running" {
		t.Errorf("machines = %+v", machines)
	}
	var pools []clusterPoolModel
	if d := data.Pools.ElementsAs(ctx, &pools, false); d.HasError() {
		t.Fatal(d)
	}
	if len(pools) != 1 || pools[0].Name.ValueString() != "general" ||
		pools[0].MachineDeployment.ValueString() != "talos-general-x7" ||
		pools[0].ReadyReplicas.ValueInt64() != 2 || pools[0].Replicas.ValueInt64() != 3 {
		t.Errorf("pools = %+v", pools)
	}
}
