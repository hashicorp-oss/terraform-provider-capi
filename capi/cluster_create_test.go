// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// createViaServer plans and applies a capi_cluster configuration through
// the provider server, as Terraform does for a create, and returns the
// apply response.
func createViaServer(
	t *testing.T,
	server clusterServer,
	config tftypes.Value,
) *tfprotov6.ApplyResourceChangeResponse {
	t.Helper()
	ctx := context.Background()
	dv := func(v tftypes.Value) *tfprotov6.DynamicValue {
		d, err := tfprotov6.NewDynamicValue(server.typ, v)
		if err != nil {
			t.Fatal(err)
		}
		return &d
	}
	null := tftypes.NewValue(server.typ, nil)
	plan, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "capi_cluster",
		PriorState:       dv(null),
		ProposedNewState: dv(config),
		Config:           dv(config),
	})
	if err != nil {
		t.Fatal(err)
	}
	if errs := diagnosticsOf(plan.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatalf("plan: %v", errs)
	}
	resp, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName:       "capi_cluster",
		PriorState:     dv(null),
		PlannedState:   plan.PlannedState,
		Config:         dv(config),
		PlannedPrivate: plan.PlannedPrivate,
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// emptySpec is `machine_spec = {}`.
func emptySpec(t *testing.T) types.Dynamic {
	t.Helper()
	v, d := dynamicFromMap(map[string]any{})
	if d.HasError() {
		t.Fatal(d)
	}
	return v
}

// A create on an external management cluster renders and applies the
// cluster objects, waits, and saves the state Read and the dependents build
// from: id, ref (name, namespace, the connection), status.phase ready, a
// last_operation that succeeded, and the templates it generated recorded in
// private state.
func TestClusterResource_CreateExternal(t *testing.T) {
	ctx := context.Background()
	stubClusterManager(t, clusterStub{})
	config := configValue(t,
		setting{path.Root("name"), "dev"},
		setting{path.Root("namespace"), "default"},
		setting{path.Root("kubernetes_version"), "v1.31.0"},
		setting{path.Root("infrastructure").AtName("provider"), "docker"},
		setting{path.Root("control_plane").AtName("provider"), "kubeadm"},
		setting{path.Root("control_plane").AtName("replicas"), int64(1)},
		setting{path.Root("control_plane").AtName("machine_spec"), emptySpec(t)},
		setting{path.Root("management").AtName("kubeconfig"), dummyKubeconfig},
		setting{path.Root("wait").AtName("conditions"), []string{}},
	)
	server := newClusterServer(t)
	resp := createViaServer(t, server, config)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatalf("apply: %v", errs)
	}
	st, ok := server.state(t, resp.NewState)
	if !ok {
		t.Fatal("no state after the create")
	}
	data := v6Of(t, ctx, st.Get)
	if data.Id.ValueString() != "dev" {
		t.Errorf("id = %v", data.Id)
	}
	status := extractStatus(ctx, &data)
	if status == nil || status.Phase.ValueString() != string(capi.PhaseReady) {
		t.Errorf("status = %+v, want phase ready", status)
	}
	var ref clusterRefModel
	if d := data.Ref.As(ctx, &ref, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if ref.Name.ValueString() != "dev" || ref.Namespace.ValueString() != "default" ||
		!known(ref.Endpoint) || !known(ref.Token) {
		t.Errorf("ref = %v, want the cluster's name, namespace, endpoint and token", data.Ref)
	}
	if phase := attrAt(t, st, path.Root("phase")); !phase.Equal(
		types.StringValue(string(capi.PhaseReady)),
	) {
		t.Errorf("phase = %v, want ready", phase)
	}
	var private map[string][]byte
	if err := json.Unmarshal(resp.Private, &private); err != nil {
		t.Fatal(err)
	}
	rec, d := loadTemplateRecord(ctx, fakePrivate(private))
	if d.HasError() {
		t.Fatal(d)
	}
	if tmpl, ok := rec.Current[capi.RoleControlPlaneMachine]; !ok || tmpl.Name == "" ||
		tmpl.Kind != "DockerMachineTemplate" {
		t.Errorf("recorded templates = %v, want the control-plane machine template", rec.Current)
	}
	// The stack renders a ClusterClass: the kinds are its templates'.
	if rec.Kinds[capi.KindRoleInfrastructure] != "DockerClusterTemplate" ||
		rec.Kinds[capi.KindRoleControlPlane] != "KubeadmControlPlaneTemplate" {
		t.Errorf("recorded kinds = %v", rec.Kinds)
	}
}
