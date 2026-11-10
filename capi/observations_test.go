// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// --- plan helpers ---

// modelRaw encodes a resource model as a value of schema s.
func modelRaw(t *testing.T, s schema.Schema, m any) tftypes.Value {
	t.Helper()
	ctx := context.Background()
	st := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
	if d := st.Set(ctx, m); d.HasError() {
		t.Fatal(d)
	}
	return st.Raw
}

// proposedNew is what Terraform proposes from a prior state and a
// configuration: the configuration, with every computed attribute it leaves
// null taken from the prior state.
func proposedNew(t *testing.T, s schema.Schema, prior, config tftypes.Value) tftypes.Value {
	t.Helper()
	ctx := context.Background()
	out, err := tftypes.Transform(
		config,
		func(p *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
			if len(p.Steps()) == 0 || !v.IsNull() {
				return v, nil
			}
			a, err := s.AttributeAtTerraformPath(ctx, p)
			if err != nil || !a.IsComputed() {
				return v, nil //nolint:nilerr // not an attribute: kept as configured
			}
			pv, _, err := tftypes.WalkAttributePath(prior, p)
			if err != nil {
				return v, nil //nolint:nilerr // absent from the prior state
			}
			priorValue, ok := pv.(tftypes.Value)
			if !ok {
				return v, nil
			}
			return priorValue, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// planChange runs PlanResourceChange through the provider server and
// returns the planned state.
func planChange(
	t *testing.T,
	typeName string,
	s schema.Schema,
	prior, config tftypes.Value,
) tfsdk.State {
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
	resp, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         typeName,
		PriorState:       dv(prior),
		ProposedNewState: dv(proposedNew(t, s, prior, config)),
		Config:           dv(config),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("plan: %s: %s", d.Summary, d.Detail)
		}
	}
	planned, err := resp.PlannedState.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	return tfsdk.State{Schema: s, Raw: planned}
}

// attrAt reads one attribute of a planned or prior state.
func attrAt(t *testing.T, st tfsdk.State, p path.Path) attr.Value {
	t.Helper()
	var v attr.Value
	if d := st.GetAttribute(context.Background(), p, &v); d.HasError() {
		t.Fatal(d)
	}
	return v
}

// wantCarried fails unless each named attribute is planned as it is in prior.
func wantCarried(t *testing.T, planned, prior tfsdk.State, names ...string) {
	t.Helper()
	for _, n := range names {
		got, want := attrAt(t, planned, path.Root(n)), attrAt(t, prior, path.Root(n))
		if got.IsUnknown() || !got.Equal(want) {
			t.Errorf("%s planned %v, want the prior %v", n, got, want)
		}
	}
}

// wantUnknown fails unless each named attribute is planned unknown.
func wantUnknown(t *testing.T, planned tfsdk.State, names ...string) {
	t.Helper()
	for _, n := range names {
		if got := attrAt(t, planned, path.Root(n)); !got.IsUnknown() {
			t.Errorf("%s planned %v, want unknown", n, got)
		}
	}
}

// recordedOperation is a last_operation as a successful create records it.
func recordedOperation(t *testing.T) types.Object {
	t.Helper()
	op := &applyOperation{rec: capi.NewOperation(), action: operationCreate, subject: "x"}
	op.rec.Event(capi.EventNormal, "Applied", "applied")
	v, d := op.value(context.Background(), outcomeSucceeded, nil)
	if d.HasError() {
		t.Fatal(d)
	}
	return v
}

func lastOperationOf(t *testing.T, st tfsdk.State) lastOperationModel {
	t.Helper()
	var m lastOperationModel
	if d := st.GetAttribute(context.Background(), path.Root("last_operation"), &m); d.HasError() {
		t.Fatal(d)
	}
	return m
}

// --- capi_object ---

// objectStatePair is a stored capi_object Hardware (prior) and the
// configuration that created it.
func objectStatePair(t *testing.T) (schema.Schema, objectResourceModel, objectResourceModel) {
	t.Helper()
	s := objectSchema(t).Schema
	config := hardwareModel(t, map[string]any{"agentID": seedMAC}, nil)
	config.ID, config.Manifest, config.UID = types.StringNull(), types.StringNull(), types.StringNull()
	config.Status, config.LastOperation = types.DynamicNull(), lastOperationNull()
	prior := config
	prior.ID = types.StringValue("Hardware:tinkerbell/nuc")
	prior.UID = types.StringValue("uid-nuc")
	prior.Manifest = types.StringValue("apiVersion: tinkerbell.org/v1alpha2\nkind: Hardware\n")
	st, d := dynamicFromMap(map[string]any{"state": "Ready", "conditions": []any{
		map[string]any{"type": "Ready", "status": "True", "reason": "Available"},
	}})
	if d.HasError() {
		t.Fatal(d)
	}
	prior.Status = st
	prior.LastOperation = recordedOperation(t)
	return s, prior, config
}

// An update that changes nothing the object renders from plans status and
// manifest as they are; last_operation is the one unknown.
func TestObjectResource_PlanCarriesObservationsOver(t *testing.T) {
	s, prior, config := objectStatePair(t)
	priorRaw := modelRaw(t, s, &prior)
	priorState := tfsdk.State{Schema: s, Raw: priorRaw}

	// Nothing changed: no update at all.
	planned := planChange(t, "capi_object", s, priorRaw, modelRaw(t, s, &config))
	if !planned.Raw.Equal(priorRaw) {
		t.Error("an unchanged configuration plans a change")
	}

	// A wait change applies nothing the object renders from.
	waited := config
	waited.Wait = mustObject(t, context.Background(), objectWaitAttrTypes(), objectWaitModel{
		Conditions: types.ListValueMust(types.StringType, []attr.Value{types.StringValue("Ready")}),
	})
	planned = planChange(t, "capi_object", s, priorRaw, modelRaw(t, s, &waited))
	wantCarried(t, planned, priorState, "status", "manifest", "uid", "id")
	wantUnknown(t, planned, "last_operation")

	// A spec change renders a new manifest and the update returns the
	// status it reads after the apply: both are planned unknown.
	changed := config
	spec, d := dynamicFromMap(map[string]any{"agentID": "aa:bb:cc:dd:ee:02"})
	if d.HasError() {
		t.Fatal(d)
	}
	changed.Spec = spec
	planned = planChange(t, "capi_object", s, priorRaw, modelRaw(t, s, &changed))
	wantCarried(t, planned, priorState, "uid", "id")
	wantUnknown(t, planned, "status", "manifest", "last_operation")
}

// Update returns the planned status exactly (Terraform refuses anything
// else) and records the apply; Read then refreshes status from the object.
func TestObjectResource_UpdateReturnsThePlannedStatus(t *testing.T) {
	ctx := context.Background()
	client, fake := mergingObjectClient(t)
	stubObjectClient(t, client)
	s := objectSchema(t)
	prior := createHardware(t, s, map[string]any{"agentID": seedMAC}, nil)
	if lo := lastOperationOf(
		t,
		tfsdk.State{Schema: s.Schema, Raw: rawOf(t, s, &prior)},
	); lo.Action.ValueString() != operationCreate ||
		lo.Outcome.ValueString() != outcomeSucceeded {
		t.Errorf("create recorded %v/%v", lo.Action, lo.Outcome)
	}
	stale, d := dynamicFromMap(map[string]any{"state": "Stale"})
	if d.HasError() {
		t.Fatal(d)
	}
	prior.Status = stale

	// The controller moved on since the last refresh.
	live := liveHardware(t, client)
	live.Object["status"] = map[string]any{"state": "Live"}
	gvr := gvkHardware.GroupVersion().WithResource("hardwares")
	if err := fake.Tracker().Update(gvr, live, "tinkerbell"); err != nil {
		t.Fatal(err)
	}

	planned := prior
	planned.Wait = mustObject(t, ctx, objectWaitAttrTypes(), objectWaitModel{
		Conditions: types.ListNull(types.StringType),
	})
	planned.LastOperation = types.ObjectUnknown(lastOperationAttrTypes())
	resp := &resource.UpdateResponse{
		State: tfsdk.State{Schema: s.Schema, Raw: rawOf(t, s, &planned)},
	}
	NewObjectResource().Update(ctx, resource.UpdateRequest{
		Plan:  tfsdk.Plan{Schema: s.Schema, Raw: rawOf(t, s, &planned)},
		State: tfsdk.State{Schema: s.Schema, Raw: rawOf(t, s, &prior)},
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	var updated objectResourceModel
	if d := resp.State.Get(ctx, &updated); d.HasError() {
		t.Fatal(d)
	}
	if !updated.Status.Equal(stale) || !updated.Manifest.Equal(prior.Manifest) {
		t.Errorf("update returned status %v, manifest changed %v: want them as planned",
			updated.Status, !updated.Manifest.Equal(prior.Manifest))
	}
	lo := lastOperationOf(t, resp.State)
	if lo.Action.ValueString() != operationUpdate || lo.Outcome.ValueString() != outcomeSucceeded ||
		lo.Started.IsNull() || lo.Duration.IsNull() {
		t.Errorf("last_operation = %+v", lo)
	}

	readResp := &resource.ReadResponse{State: resp.State}
	NewObjectResource().Read(ctx, resource.ReadRequest{State: resp.State}, readResp)
	if readResp.Diagnostics.HasError() {
		t.Fatal(readResp.Diagnostics)
	}
	var read objectResourceModel
	if d := readResp.State.Get(ctx, &read); d.HasError() {
		t.Fatal(d)
	}
	want, _ := dynamicFromMap(map[string]any{"state": "Live"})
	if !read.Status.Equal(want) {
		t.Errorf("read status = %v, want the live %v", read.Status, want)
	}
	if !read.LastOperation.Equal(updated.LastOperation) {
		t.Error("read changed last_operation")
	}
}

// Terraform plans an update for a dynamic value whose type alone changed,
// which the framework compares as no change: the plan then carries the prior
// last_operation as known, and the update must return it as planned (a new
// one is "Provider produced inconsistent result after apply").
func TestObjectResource_UpdateKeepsAPlannedLastOperation(t *testing.T) {
	ctx := context.Background()
	client, _ := mergingObjectClient(t)
	stubObjectClient(t, client)
	s := objectSchema(t)
	prior := createHardware(t, s, map[string]any{"agentID": seedMAC}, nil)

	planned := prior
	planned.Wait = mustObject(t, ctx, objectWaitAttrTypes(), objectWaitModel{
		Conditions: types.ListNull(types.StringType),
	})
	resp := &resource.UpdateResponse{
		State: tfsdk.State{Schema: s.Schema, Raw: rawOf(t, s, &planned)},
	}
	NewObjectResource().Update(ctx, resource.UpdateRequest{
		Plan:  tfsdk.Plan{Schema: s.Schema, Raw: rawOf(t, s, &planned)},
		State: tfsdk.State{Schema: s.Schema, Raw: rawOf(t, s, &prior)},
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	var updated objectResourceModel
	if d := resp.State.Get(ctx, &updated); d.HasError() {
		t.Fatal(d)
	}
	if !updated.LastOperation.Equal(prior.LastOperation) {
		t.Errorf("a known planned last_operation must come back as planned:\n%v\nwant\n%v",
			updated.LastOperation, prior.LastOperation)
	}
}

// A failed update leaves every attribute as it was and records the failure
// in last_operation alone.
func TestObjectResource_FailedUpdateKeepsThePriorState(t *testing.T) {
	ctx := context.Background()
	prevResource := openObjectClient
	openObjectClient = func(context.Context, types.Object) (*capi.ObjectClient, func(), diag.Diagnostics) {
		var d diag.Diagnostics
		d.AddError("Management cluster connection", "dial tcp 10.0.0.1:6443: connection refused")
		return nil, func() {}, d
	}
	t.Cleanup(func() { openObjectClient = prevResource })
	sr := objectSchema(t)
	_, prior, _ := objectStatePair(t)
	planned := prior
	spec, _ := dynamicFromMap(map[string]any{"agentID": "aa:bb:cc:dd:ee:02"})
	planned.Spec = spec
	planned.Manifest = types.StringUnknown()
	planned.LastOperation = types.ObjectUnknown(lastOperationAttrTypes())
	priorRaw := rawOf(t, sr, &prior)
	resp := &resource.UpdateResponse{
		State: tfsdk.State{Schema: sr.Schema, Raw: rawOf(t, sr, &planned)},
	}
	NewObjectResource().Update(ctx, resource.UpdateRequest{
		Plan:  tfsdk.Plan{Schema: sr.Schema, Raw: rawOf(t, sr, &planned)},
		State: tfsdk.State{Schema: sr.Schema, Raw: priorRaw},
	}, resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("want the connection error")
	}
	var saved objectResourceModel
	if d := resp.State.Get(ctx, &saved); d.HasError() {
		t.Fatal(d)
	}
	if !saved.Spec.Equal(prior.Spec) || !saved.Manifest.Equal(prior.Manifest) ||
		!saved.Status.Equal(prior.Status) {
		t.Error("a failed update must keep every attribute's prior value")
	}
	lo := lastOperationOf(t, resp.State)
	if lo.Action.ValueString() != operationUpdate || lo.Outcome.ValueString() != outcomeFailed {
		t.Errorf("last_operation = %v/%v, want update/failed", lo.Action, lo.Outcome)
	}
	var failures []operationFailureModel
	if d := lo.Failures.ElementsAs(ctx, &failures, false); d.HasError() {
		t.Fatal(d)
	}
	if len(failures) != 1 || failures[0].Object.ValueString() != "Hardware tinkerbell/nuc" ||
		failures[0].Reason.ValueString() != "Management cluster connection" ||
		!strings.Contains(failures[0].Message.ValueString(), "connection refused") {
		t.Errorf("failures = %+v", failures)
	}
	// Everything but last_operation is the prior state, so the next plan
	// shows the spec change again.
	for _, n := range []string{"spec", "manifest", "status", "uid", "id", "labels"} {
		if !attrAt(t, resp.State, path.Root(n)).Equal(
			attrAt(t, tfsdk.State{Schema: sr.Schema, Raw: priorRaw}, path.Root(n)),
		) {
			t.Errorf("%s changed by a failed update", n)
		}
	}
}

// --- capi_machine_deployment ---

func nodeGroupSchema(t *testing.T) schema.Schema {
	t.Helper()
	resp := resource.SchemaResponse{}
	NewMachineDeploymentResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return resp.Schema
}

// nodeGroupStatePair is a stored topology node group and its configuration.
func nodeGroupStatePair(
	t *testing.T,
) (machineDeploymentResourceModel, machineDeploymentResourceModel) {
	t.Helper()
	ctx := context.Background()
	config := machineDeploymentResourceModel{
		ID:        types.StringNull(),
		Cluster:   clusterRefValue(t, "talos", "tinkerbell", nullConnection()),
		Namespace: types.StringNull(),
		Name:      types.StringValue("general"),
		Replicas:  types.Int64Value(2),
		Autoscaling: types.ObjectNull(
			autoscalingAttrTypes(),
		),
		Version:        types.StringNull(),
		Infrastructure: types.ObjectNull(nodeGroupSpecAttrTypes()),
		Bootstrap:      types.ObjectNull(nodeGroupSpecAttrTypes()),
		Class: mustObject(t, ctx, nodeGroupClassAttrTypes(), nodeGroupClassModel{
			Name:      types.StringValue("general"),
			Variables: types.DynamicNull(),
		}),
		FailureDomain: types.StringNull(),
		Labels:        types.MapNull(types.StringType),
		Annotations:   types.MapNull(types.StringType),
		Rollout:       types.ObjectNull(rolloutAttrTypes()),
		Deletion:      types.ObjectNull(nodeDeletionAttrTypes()),
		Wait:          types.ObjectNull(objectWaitAttrTypes()),
		ScaleToZero:   types.BoolNull(),
		ObjectName:    types.StringNull(),
		Manifest:      types.StringNull(),
		Status:        types.ObjectNull(nodeGroupStatusAttrTypes()),
		Conditions: types.ListNull(
			types.ObjectType{AttrTypes: conditionAttrTypes()},
		),
		LastOperation: lastOperationNull(),
		Timeouts:      timeoutsNullValue(),
	}
	prior := config
	prior.ID = types.StringValue("tinkerbell/talos/general")
	prior.Namespace = types.StringValue("tinkerbell")
	prior.Version = types.StringValue("v1.34.0")
	prior.ScaleToZero = types.BoolValue(false)
	prior.ObjectName = types.StringValue("talos-general-x7k2p")
	prior.Manifest = types.StringValue("kind: Cluster\nspec:\n  topology: {}\n")
	prior.Status = mustObject(t, ctx, nodeGroupStatusAttrTypes(), nodeGroupStatusModel{
		Phase:             types.StringValue("Running"),
		Replicas:          types.Int64Value(2),
		ReadyReplicas:     types.Int64Value(2),
		AvailableReplicas: types.Int64Value(2),
		UpToDateReplicas:  types.Int64Value(2),
	})
	conds, d := types.ListValueFrom(
		ctx,
		types.ObjectType{AttrTypes: conditionAttrTypes()},
		[]conditionModel{{
			Type:    types.StringValue("Available"),
			Status:  types.StringValue("True"),
			Reason:  types.StringValue("Available"),
			Message: types.StringNull(),
		}},
	)
	if d.HasError() {
		t.Fatal(d)
	}
	prior.Conditions = conds
	prior.LastOperation = recordedOperation(t)
	return prior, config
}

// The measured noise: conditions, status and the realised object name plan
// as they are; the manifest too unless something it renders from changes
// (a topology entry carries no version, so an unconfigured version that
// plans unknown does not count).
func TestMachineDeploymentResource_PlanCarriesObservationsOver(t *testing.T) {
	s := nodeGroupSchema(t)
	prior, config := nodeGroupStatePair(t)
	priorRaw := modelRaw(t, s, &prior)
	priorState := tfsdk.State{Schema: s, Raw: priorRaw}

	waited := config
	waited.Wait = mustObject(t, context.Background(), objectWaitAttrTypes(), objectWaitModel{
		Conditions: types.ListValueMust(
			types.StringType,
			[]attr.Value{types.StringValue("Available")},
		),
	})
	planned := planChange(t, "capi_machine_deployment", s, priorRaw, modelRaw(t, s, &waited))
	wantCarried(t, planned, priorState, "status", "conditions", "object_name", "manifest", "id")
	wantUnknown(t, planned, "last_operation")

	// A scale renders a new manifest and the update returns the status and
	// conditions it reads after the rollout.
	scaled := config
	scaled.Replicas = types.Int64Value(3)
	planned = planChange(t, "capi_machine_deployment", s, priorRaw, modelRaw(t, s, &scaled))
	wantCarried(t, planned, priorState, "object_name")
	wantUnknown(t, planned, "status", "conditions", "manifest", "last_operation")
}

// Direct mode renders the version into the MachineDeployment: a version
// change plans a new manifest.
func TestNodeGroupManifestInputs_VersionOnlyWithoutAClass(t *testing.T) {
	ctx := context.Background()
	s := nodeGroupSchema(t)
	prior, _ := nodeGroupStatePair(t)
	has := func(m machineDeploymentResourceModel) bool {
		plan := tfsdk.Plan{Schema: s, Raw: modelRaw(t, s, &m)}
		for _, p := range nodeGroupManifestInputs(ctx, plan) {
			if p.Equal(path.Root("version")) {
				return true
			}
		}
		return false
	}
	if has(prior) {
		t.Error("a topology entry's manifest does not render the version")
	}
	direct := prior
	direct.Class = types.ObjectNull(nodeGroupClassAttrTypes())
	if !has(direct) {
		t.Error("a direct MachineDeployment renders the version")
	}
}

// A wait timeout names each machine that is not ready as a failure.
func TestRecordMachineFailures(t *testing.T) {
	op := capi.NewOperation()
	ctx := capi.WithOperation(context.Background(), op)
	m := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "general-abc", "namespace": "tinkerbell"},
		"status": map[string]any{
			"phase": "Provisioning",
			"conditions": []any{map[string]any{
				"type":    "Ready",
				"status":  "False",
				"reason":  "WaitingForBootstrapData",
				"message": "bootstrap data secret not ready",
			}},
		},
	}}
	recordMachineFailures(ctx, "tinkerbell", readMachineFailures([]unstructured.Unstructured{m}))
	got := op.Record().Failures
	if len(got) != 1 || got[0].Object != "Machine tinkerbell/general-abc" ||
		got[0].Reason != "phase=Provisioning Ready=False (WaitingForBootstrapData)" ||
		!strings.Contains(got[0].Message, "bootstrap data secret not ready") {
		t.Errorf("failures = %+v", got)
	}
}

// --- capi_cluster ---

// clusterStatePair is a stored, ready cluster and its configuration.
func clusterStatePair(t *testing.T) (schema.Schema, clusterResourceModel, clusterResourceModel) {
	t.Helper()
	ctx := context.Background()
	s := currentSchema(t, ctx)
	config := *baseModel(t, ctx)
	config.KubernetesVersion = types.StringValue("v1.34.0")
	config.Id = types.StringNull()
	config.Namespace = types.StringValue("default")
	mgmt := nullManagement()
	mgmt.Kubeconfig = types.StringValue("/etc/capi/management.kubeconfig")
	config.Management = mustObject(t, ctx, managementAttrTypes(), mgmt)
	prior := config
	prior.Id = types.StringValue("test")
	if d := setRef(ctx, &prior); d.HasError() || prior.Ref.IsNull() {
		t.Fatalf("ref: %v %v", prior.Ref, d)
	}
	prior.Wait = mustObject(t, ctx, waitAttrTypes(), waitModel{
		Conditions: types.ListValueMust(
			types.StringType,
			[]attr.Value{types.StringValue(defaultWaitCondition)},
		),
	})
	conds, d := types.ListValueFrom(
		ctx,
		types.ObjectType{AttrTypes: conditionAttrTypes()},
		[]conditionModel{{
			Type:    types.StringValue("Available"),
			Status:  types.StringValue("True"),
			Reason:  types.StringNull(),
			Message: types.StringNull(),
		}},
	)
	if d.HasError() {
		t.Fatal(d)
	}
	prior.Status = mustObject(t, ctx, statusAttrTypes(), statusModel{
		Phase:            types.StringValue(string(capi.PhaseReady)),
		Error:            types.StringNull(),
		Endpoint:         types.StringValue("https://10.0.0.10:6443"),
		CACertificate:    types.StringNull(),
		Description:      types.StringValue("Cluster/test True"),
		BootstrapCluster: types.StringNull(),
		Conditions:       conds,
	})
	prior.LastOperation = recordedOperation(t)
	return s, prior, config
}

func withStatus(
	t *testing.T,
	m clusterResourceModel,
	mutate func(*statusModel),
) clusterResourceModel {
	t.Helper()
	st := extractStatus(context.Background(), &m)
	mutate(st)
	m.Status = mustObject(t, context.Background(), statusAttrTypes(), *st)
	return m
}

// An in-place change plans status as it is; a create that stopped at a phase
// plans it unknown (the resume moves it), with or without a change, and so
// does a status that still names a bootstrap cluster.
func TestClusterResource_PlanCarriesStatusOver(t *testing.T) {
	s, prior, config := clusterStatePair(t)
	priorRaw := modelRaw(t, s, &prior)
	priorState := tfsdk.State{Schema: s, Raw: priorRaw}

	planned := planChange(t, "capi_cluster", s, priorRaw, modelRaw(t, s, &config))
	if !planned.Raw.Equal(priorRaw) {
		t.Error("an unchanged configuration plans a change")
	}

	upgraded := config
	upgraded.KubernetesVersion = types.StringValue("v1.35.0")
	planned = planChange(t, "capi_cluster", s, priorRaw, modelRaw(t, s, &upgraded))
	wantCarried(t, planned, priorState, "status")
	wantUnknown(t, planned, "last_operation")

	stopped := withStatus(t, prior, func(st *statusModel) {
		st.Phase = types.StringValue(string(capi.PhaseControlPlaneInitialized))
		st.Error = types.StringValue("waiting for control plane: timed out")
	})
	stoppedRaw := modelRaw(t, s, &stopped)
	planned = planChange(t, "capi_cluster", s, stoppedRaw, modelRaw(t, s, &config))
	wantUnknown(t, planned, "status", "last_operation")

	leftover := withStatus(t, prior, func(st *statusModel) {
		st.BootstrapCluster = types.StringValue("test-bootstrap")
	})
	leftoverRaw := modelRaw(t, s, &leftover)
	planned = planChange(t, "capi_cluster", s, leftoverRaw, modelRaw(t, s, &upgraded))
	wantUnknown(t, planned, "status", "last_operation")
	// Without a change nothing is planned for it.
	planned = planChange(t, "capi_cluster", s, leftoverRaw, modelRaw(t, s, &config))
	if !planned.Raw.Equal(leftoverRaw) {
		t.Error("a leftover bootstrap name alone plans a change")
	}
}

// --- every resource ---

// States stored before last_operation existed read with it null.
func TestUpgradeResourceState_LastOperationNull(t *testing.T) {
	ctx := context.Background()
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	for typeName, tc := range map[string]struct {
		r   resource.Resource
		raw string
	}{
		"capi_cluster": {NewClusterResource(), `{"name":"test","namespace":"default","id":"test",` +
			`"status":{"phase":"ready"}}`},
		"capi_machine_deployment": {NewMachineDeploymentResource(), `{"id":"a/b/c","name":"c",` +
			`"cluster":{"name":"b","namespace":"a","connection":null},"object_name":"c-x"}`},
		"capi_object": {NewObjectResource(), `{"id":"Hardware:a/b","kind":"Hardware","name":"b",` +
			`"namespace":"a","uid":"u-1"}`},
		"capi_helm_chart_proxy": {NewHelmChartProxyResource(), `{"id":"a/b","name":"b",` +
			`"namespace":"a"}`},
		"capi_cluster_resource_set": {NewClusterResourceSetResource(), `{"id":"a/b","name":"b",` +
			`"namespace":"a"}`},
		"capi_machine_health_check": {NewMachineHealthCheckResource(), `{"id":"a/b","name":"b",` +
			`"namespace":"a"}`},
		"capi_hardware": {NewHardwareResource(), `{"id":"a/b","name":"b","namespace":"a"}`},
	} {
		s := resource.SchemaResponse{}
		tc.r.Schema(ctx, resource.SchemaRequest{}, &s)
		resp, err := server.UpgradeResourceState(ctx, &tfprotov6.UpgradeResourceStateRequest{
			TypeName: typeName,
			Version:  s.Schema.Version,
			RawState: &tfprotov6.RawState{JSON: []byte(tc.raw)},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range resp.Diagnostics {
			if d.Severity == tfprotov6.DiagnosticSeverityError {
				t.Fatalf("%s: %s: %s", typeName, d.Summary, d.Detail)
			}
		}
		state, err := resp.UpgradedState.Unmarshal(s.Schema.Type().TerraformType(ctx))
		if err != nil {
			t.Fatal(err)
		}
		var attrs map[string]tftypes.Value
		if err := state.As(&attrs); err != nil {
			t.Fatal(err)
		}
		if v, ok := attrs["last_operation"]; !ok || !v.IsNull() {
			t.Errorf("%s: last_operation = %v, want null", typeName, v)
		}
	}
}

// --- the recorder as the attribute ---

// A failed apply with no recorded failure records its errors; the caps and
// the truncation note reach the attribute.
func TestApplyOperation_Value(t *testing.T) {
	ctx := context.Background()
	op := &applyOperation{rec: capi.NewOperation(), action: operationUpdate, subject: "Thing ns/a"}
	for range capi.MaxOperationEvents + 3 {
		op.rec.Event(capi.EventNormal, "Step", "step")
	}
	op.rec.StartWait("Thing ns/a", "Ready").Done(capi.MarkTimedOut(context.DeadlineExceeded))
	var diags diag.Diagnostics
	diags.AddError("Waiting for Thing", "Thing ns/a did not reach [Ready]")
	v, d := op.value(ctx, "", diags)
	if d.HasError() {
		t.Fatal(d)
	}
	var m lastOperationModel
	if d := v.As(ctx, &m, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if m.Outcome.ValueString() != outcomeFailed || m.Action.ValueString() != operationUpdate {
		t.Errorf("outcome/action = %v/%v", m.Outcome, m.Action)
	}
	var events []operationEventModel
	m.Events.ElementsAs(ctx, &events, false)
	if len(events) != capi.MaxOperationEvents || events[0].Reason.ValueString() != "Truncated" ||
		events[0].Message.ValueString() != "4 earlier events not kept" {
		t.Errorf("events = %d, first %+v", len(events), events[0])
	}
	var waits []operationWaitModel
	m.Waits.ElementsAs(ctx, &waits, false)
	if len(waits) != 1 || waits[0].Outcome.ValueString() != capi.WaitTimedOut {
		t.Errorf("waits = %+v", waits)
	}
	var failures []operationFailureModel
	m.Failures.ElementsAs(ctx, &failures, false)
	if len(failures) != 1 || failures[0].Object.ValueString() != "Thing ns/a" ||
		failures[0].Reason.ValueString() != "Waiting for Thing" {
		t.Errorf("failures = %+v", failures)
	}

	// Recorded failures win over the diagnostics.
	op = &applyOperation{rec: capi.NewOperation(), action: operationResume, subject: "Cluster ns/c"}
	op.rec.Failure("Cluster ns/c", "stopped at phase moved", "boom")
	v, _ = op.value(ctx, outcomeResumable, diags)
	if d := v.As(ctx, &m, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	failures = nil
	m.Failures.ElementsAs(ctx, &failures, false)
	if m.Outcome.ValueString() != outcomeResumable || len(failures) != 1 ||
		failures[0].Reason.ValueString() != "stopped at phase moved" {
		t.Errorf("outcome %v, failures %+v", m.Outcome, failures)
	}
}

// Every input an unless-changed modifier names exists in its resource's
// schema: a path that does not would read as unknown and leave the value
// unknown on every update, silently.
func TestUnlessChangedInputsExist(t *testing.T) {
	ctx := context.Background()
	found := 0
	for _, r := range []resource.Resource{
		NewClusterResource(),
		NewMachineDeploymentResource(),
		NewObjectResource(),
		NewHelmChartProxyResource(),
		NewClusterResourceSetResource(),
		NewMachineHealthCheckResource(),
		NewHardwareResource(),
	} {
		resp := resource.SchemaResponse{}
		r.Schema(ctx, resource.SchemaRequest{}, &resp)
		s := resp.Schema
		null := tfsdk.Plan{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
		for name, a := range s.Attributes {
			var mods []any
			switch a := a.(type) {
			case schema.StringAttribute:
				for _, m := range a.PlanModifiers {
					mods = append(mods, m)
				}
			case schema.SingleNestedAttribute:
				for _, m := range a.PlanModifiers {
					mods = append(mods, m)
				}
			case schema.ListNestedAttribute:
				for _, m := range a.PlanModifiers {
					mods = append(mods, m)
				}
			case schema.DynamicAttribute:
				for _, m := range a.PlanModifiers {
					mods = append(mods, m)
				}
			}
			for _, m := range mods {
				u, ok := m.(unlessChanged)
				if !ok {
					continue
				}
				found++
				for _, p := range u.inputs(ctx, null) {
					if _, d := s.AttributeAtPath(ctx, p); d.HasError() {
						t.Errorf("%s: input %s is not in the schema: %v", name, p, d)
					}
				}
			}
		}
	}
	if found < 8 {
		t.Errorf("found %d unless-changed modifiers, want every manifest and the rest", found)
	}
}
