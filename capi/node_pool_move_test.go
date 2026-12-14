// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
)

// The schema version capi_machine_deployment states carry; a move from
// version 1 (a connection in the cluster reference) is read too, from 0 refused.
const machineDeploymentStateVersion = 2

func moveViaServer(
	t *testing.T,
	version int64,
	state map[string]any,
) *tfprotov6.MoveResourceStateResponse {
	t.Helper()
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.MoveResourceState(context.Background(), &tfprotov6.MoveResourceStateRequest{
		SourceProviderAddress: "registry.terraform.io/tinkerbell-community/capi",
		SourceTypeName:        "capi_machine_deployment",
		SourceSchemaVersion:   version,
		SourceState:           &tfprotov6.RawState{JSON: raw},
		TargetTypeName:        "capi_node_pool",
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// topologyGroupState is a version 2 state: the reference carries a token.
func topologyGroupState() map[string]any {
	s := topologyGroupStateV1()
	s["cluster"] = map[string]any{
		"name": "talos", "namespace": "tinkerbell",
		"endpoint": "https://10.1.40.100:6443", "ca_certificate": "ca", "token": "t",
	}
	return s
}

// topologyGroupStateV1 is a version 1 state: the reference carries a connection.
func topologyGroupStateV1() map[string]any {
	return map[string]any{
		"id": "tinkerbell/talos/amd64-amd",
		"cluster": map[string]any{
			"name":      "talos",
			"namespace": "tinkerbell",
			"connection": map[string]any{
				"kubeconfig": "x", "kubernetes": nil, "endpoint": nil,
				"secrets": nil, "secrets_cluster": nil,
			},
		},
		"namespace":   "tinkerbell",
		"name":        "amd64-amd",
		"class":       map[string]any{"name": "amd64_amd", "variables": nil},
		"autoscaling": map[string]any{"min": 1, "max": 1},
		"rollout": map[string]any{
			"strategy": "RollingUpdate", "max_surge": 0, "max_unavailable": 1,
		},
		"object_name":             "talos-amd64-amd-abcde",
		"scale_to_zero_on_delete": false,
	}
}

func TestNodePoolMoveState_FromTopologyGroup(t *testing.T) {
	if got := schemaOf(
		t,
		NewMachineDeploymentResource(),
	).Version; got != machineDeploymentStateVersion {
		t.Fatalf("capi_machine_deployment is at schema version %d, the move expects %d",
			got, machineDeploymentStateVersion)
	}
	resp := moveViaServer(t, machineDeploymentStateVersion, topologyGroupState())
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("%s: %s", d.Summary, d.Detail)
		}
	}
	ctx := context.Background()
	s := schemaOf(t, NewNodePoolResource())
	raw, err := resp.TargetState.Unmarshal(s.Type().TerraformType(ctx))
	if err != nil {
		t.Fatal(err)
	}
	var m nodePoolResourceModel
	if d := (tfsdk.State{Schema: s, Raw: raw}).Get(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	if m.ID.ValueString() != "tinkerbell/talos/amd64-amd" || m.Name.ValueString() != "amd64-amd" ||
		clusterRefName(ctx, m.Cluster) != "talos" ||
		clusterRefNamespace(ctx, m.Cluster) != "tinkerbell" {
		t.Errorf("identity = %v %v %v", m.ID, m.Name, m.Cluster)
	}
	if m.Class.ValueString() != "amd64_amd" {
		t.Errorf("class = %v", m.Class)
	}
	if m.ObjectName.ValueString() != "talos-amd64-amd-abcde" {
		t.Errorf("object_name = %v", m.ObjectName)
	}
	if !m.Machines.IsNull() {
		t.Error("machines are not null: the next plan must show them added")
	}
	var as autoscalingModel
	if d := m.Autoscaling.As(ctx, &as, basetypes.ObjectAsOptions{}); d.HasError() ||
		as.Min.ValueInt64() != 1 || as.Max.ValueInt64() != 1 {
		t.Errorf("autoscaling = %v", m.Autoscaling)
	}
	var ro rolloutModel
	if d := m.Rollout.As(ctx, &ro, basetypes.ObjectAsOptions{}); d.HasError() ||
		ro.Strategy.ValueString() != "RollingUpdate" || ro.MaxUnavailable.ValueInt64() != 1 {
		t.Errorf("rollout = %v", m.Rollout)
	}
	if !strings.Contains(string(resp.TargetPrivate), privateKeyImport) {
		t.Error("the move does not mark the state for the takeover update")
	}
	if resp.TargetIdentity == nil {
		t.Error("the move sets no identity")
	}
}

// A state from before the token (version 1) still moves: the reference keeps
// its identity, and the token is null until the configuration's ref fills it.
func TestNodePoolMoveState_FromVersion1(t *testing.T) {
	resp := moveViaServer(t, 1, topologyGroupStateV1())
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("%s: %s", d.Summary, d.Detail)
		}
	}
	ctx := context.Background()
	s := schemaOf(t, NewNodePoolResource())
	raw, err := resp.TargetState.Unmarshal(s.Type().TerraformType(ctx))
	if err != nil {
		t.Fatal(err)
	}
	var m nodePoolResourceModel
	if d := (tfsdk.State{Schema: s, Raw: raw}).Get(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	if clusterRefName(ctx, m.Cluster) != "talos" ||
		clusterRefNamespace(ctx, m.Cluster) != "tinkerbell" {
		t.Errorf("cluster = %v", m.Cluster)
	}
	if tok := m.Cluster.Attributes()["token"]; tok == nil || !tok.IsNull() {
		t.Errorf("token = %v, want null", tok)
	}
}

func TestNodePoolMoveState_RefusesDirectMode(t *testing.T) {
	state := topologyGroupState()
	delete(state, "class")
	state["infrastructure"] = map[string]any{"provider": "tinkerbell", "kind": nil, "spec": nil}
	resp := moveViaServer(t, machineDeploymentStateVersion, state)
	var errs []string
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			errs = append(errs, d.Summary+": "+d.Detail)
		}
	}
	if len(errs) != 1 || !strings.Contains(errs[0], "import") ||
		!strings.Contains(errs[0], "tinkerbell/talos/amd64-amd") {
		t.Errorf("errors = %v, want one naming the remove-and-import path", errs)
	}
}

func TestNodePoolMoveState_RefusesAnOlderVersion(t *testing.T) {
	resp := moveViaServer(t, 0, topologyGroupState())
	if len(resp.Diagnostics) == 0 ||
		resp.Diagnostics[0].Severity != tfprotov6.DiagnosticSeverityError {
		t.Errorf("a version 0 state moved: %v", resp.Diagnostics)
	}
}

// The first update after a move releases the v6 group's manager from the
// topology entry: takeover never strips this provider's own managers.
func TestNodePool_TakeOverReleasesTheGroupManager(t *testing.T) {
	ctx := context.Background()
	client, _, fake := talosPoolClient(t)
	claimEntry(t, fake, nodeGroupFieldManager("amd64-amd"), "amd64-amd")
	in := amd64PoolInputs()
	in.Name, in.Spec.Class, in.Spec.Variant = "amd64-amd", "amd64_amd", "amd64_amd"
	in.Spec.AllowDiscovered = false
	if _, err := (&nodePoolResource{}).apply(
		ctx, client, in, &templateRecord{}, &capi.TakeOverReport{},
	); err != nil {
		t.Fatal(err)
	}
	stored, err := fake.Tracker().Get(k8sschema.GroupVersionResource{
		Group: "cluster.x-k8s.io", Version: "v1beta2", Resource: "clusters",
	}, "tinkerbell", "talos")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := stored.(*unstructured.Unstructured)
	for _, e := range u.GetManagedFields() {
		if e.Manager == nodeGroupFieldManager("amd64-amd") &&
			e.Operation == meta_v1.ManagedFieldsOperationApply &&
			strings.Contains(string(e.FieldsV1.GetRawBytes()), "amd64-amd") {
			t.Errorf("the group's manager still owns the entry: %s", e.FieldsV1.GetRawBytes())
		}
	}
}
