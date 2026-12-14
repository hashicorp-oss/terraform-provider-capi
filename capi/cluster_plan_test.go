// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// Plans through the provider server, so the attribute plan modifiers run as
// the framework runs them, before ModifyPlan.

// clusterState is a cluster resource state built from a model, to edit
// attribute by attribute.
func clusterState(t *testing.T, ctx context.Context, m *clusterV6Model) tfsdk.State {
	t.Helper()
	return v7State(t, ctx, m)
}

// setAt sets one attribute of a state copy and returns it.
func setAt(
	t *testing.T,
	ctx context.Context,
	st tfsdk.State,
	p path.Path,
	v attr.Value,
) tfsdk.State {
	t.Helper()
	if d := st.SetAttribute(ctx, p, v); d.HasError() {
		t.Fatal(d)
	}
	return st
}

// planThroughServer plans prior → proposed (the proposed state doubles as
// the configuration: computed attributes it carries are not marked
// unknown, which is what matters to these tests) with the prior private
// state, and returns the response.
func planThroughServer(
	t *testing.T,
	ctx context.Context,
	prior, proposed, config tfsdk.State,
	private map[string][]byte,
) *tfprotov6.PlanResourceChangeResponse {
	t.Helper()
	typ := prior.Schema.Type().TerraformType(ctx)
	dyn := func(st tfsdk.State) *tfprotov6.DynamicValue {
		v, err := tfprotov6.NewDynamicValue(typ, st.Raw)
		if err != nil {
			t.Fatal(err)
		}
		return &v
	}
	var privateBytes []byte
	if private != nil {
		privateBytes, _ = json.Marshal(private)
	}
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "capi_cluster",
		PriorState:       dyn(prior),
		ProposedNewState: dyn(proposed),
		Config:           dyn(config),
		PriorPrivate:     privateBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("plan error: %s: %s", d.Summary, d.Detail)
		}
	}
	return resp
}

// plannedAt reads one attribute of a planned state.
func plannedAt(
	t *testing.T,
	ctx context.Context,
	s tfsdk.State,
	resp *tfprotov6.PlanResourceChangeResponse,
	p path.Path,
	into any,
) {
	t.Helper()
	raw, err := resp.PlannedState.Unmarshal(s.Schema.Type().TerraformType(ctx))
	if err != nil {
		t.Fatal(err)
	}
	planned := tfsdk.State{Schema: s.Schema, Raw: raw}
	if d := planned.GetAttribute(ctx, p, into); d.HasError() {
		t.Fatal(d)
	}
}

func hasResumeWarning(resp *tfprotov6.PlanResourceChangeResponse) bool {
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityWarning &&
			d.Summary == "Resuming cluster creation" {
			return true
		}
	}
	return false
}

func replaces(resp *tfprotov6.PlanResourceChangeResponse, names ...string) bool {
	want := tftypes.NewAttributePath()
	for _, n := range names {
		want = want.WithAttributeName(n)
	}
	for _, rp := range resp.RequiresReplace {
		if rp.Equal(want) {
			return true
		}
	}
	return false
}

func defaultWait(t *testing.T, ctx context.Context) types.Object {
	t.Helper()
	return mustObject(t, ctx, waitAttrTypes(), waitModel{
		Conditions: types.ListValueMust(
			types.StringType,
			[]attr.Value{types.StringValue(defaultWaitCondition)},
		),
	})
}

// --- management.bootstrap: replace only the bootstrap in use ---

// coreosState is a self-managed coreos cluster whose create stopped at
// phase (ready when empty), with a bootstrap cluster still named when
// bootstrapNamed.
func coreosState(
	t *testing.T,
	ctx context.Context,
	phase capi.Phase,
	bootstrapNamed bool,
) *clusterV6Model {
	t.Helper()
	m := coreosData(ctx, t, true, nil)
	m.Wait = defaultWait(t, ctx)
	st := statusModel{
		Phase:            types.StringValue(string(phase)),
		Error:            types.StringNull(),
		Endpoint:         types.StringNull(),
		CACertificate:    types.StringNull(),
		Description:      types.StringNull(),
		BootstrapCluster: types.StringNull(),
		Conditions:       types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
	}
	if phase != capi.PhaseReady {
		st.Error = types.StringValue("boot: timeout")
	}
	if bootstrapNamed {
		st.BootstrapCluster = types.StringValue("test-bootstrap")
	}
	m.Status = mustObject(t, ctx, statusAttrTypes(), st)
	return m
}

func bootstrapPath(names ...string) path.Path {
	p := path.Root("bootstrap")
	for _, n := range names {
		p = p.AtName(n)
	}
	return p
}

func TestClusterResource_Plan_BootstrapTuningChangeResumesInPlace(t *testing.T) {
	ctx := context.Background()
	m := coreosState(t, ctx, capi.PhaseBootstrapping, true)
	prior := clusterState(t, ctx, m)
	proposed := setAt(
		t,
		ctx,
		clusterState(t, ctx, m),
		bootstrapPath("coreos", "boot"),
		mustObject(t, ctx, bootAttrTypes(), bootModel{
			Method:   types.StringValue("bmc"),
			Timeout:  types.StringValue("15m"),
			Attempts: types.Int64Value(3),
			Device:   types.StringValue("usb"),
		}),
	)
	resp := planThroughServer(t, ctx, prior, proposed, proposed, nil)
	if len(resp.RequiresReplace) != 0 {
		t.Errorf(
			"a boot.device change must resume in place, got replace at %v",
			resp.RequiresReplace,
		)
	}
	var phase types.String
	plannedAt(t, ctx, prior, resp, path.Root("phase"), &phase)
	if !phase.IsUnknown() {
		t.Errorf("planned phase = %v, want unknown for the resume", phase)
	}
	if !hasResumeWarning(resp) {
		t.Errorf("no resume warning in %+v", resp.Diagnostics)
	}
	var device types.String
	plannedAt(t, ctx, prior, resp, bootstrapPath("coreos", "boot", "device"), &device)
	if device.ValueString() != "usb" {
		t.Errorf("planned boot.device = %v, want usb for the resume to use", device)
	}
}

func TestClusterResource_Plan_BootstrapChangeAfterPivotIsInPlace(t *testing.T) {
	ctx := context.Background()
	m := coreosState(t, ctx, capi.PhaseReady, false)
	m.DeletionProtection = types.BoolValue(true)
	prior := clusterState(t, ctx, m)
	proposed := setAt(
		t,
		ctx,
		clusterState(t, ctx, m),
		bootstrapPath("on_failure"),
		types.StringValue("fail"),
	)
	// A type change after the pivot changes nothing either: the bootstrap
	// is gone, and the reverse pivot always runs kind.
	proposed = setAt(
		t, ctx, proposed, bootstrapPath("coreos"), types.ObjectNull(bootstrapCoreOSAttrTypes()),
	)
	resp := planThroughServer(t, ctx, prior, proposed, proposed, nil)
	if len(resp.RequiresReplace) != 0 {
		t.Errorf(
			"a bootstrap change after the pivot must be in place, got replace at %v",
			resp.RequiresReplace,
		)
	}
	if hasResumeWarning(resp) {
		t.Error("a ready cluster does not resume")
	}
}

func TestClusterResource_Plan_BootstrapIdentityChangeWhileInUseReplaces(t *testing.T) {
	ctx := context.Background()
	m := coreosState(t, ctx, capi.PhaseBootstrapping, true)
	prior := clusterState(t, ctx, m)
	proposed := setAt(
		t,
		ctx,
		clusterState(t, ctx, m),
		bootstrapPath("coreos"),
		types.ObjectNull(bootstrapCoreOSAttrTypes()),
	)
	resp := planThroughServer(t, ctx, prior, proposed, proposed, nil)
	if !replaces(resp, "bootstrap") {
		t.Errorf(
			"a bootstrap type change while the bootstrap is in use must replace, got %v",
			resp.RequiresReplace,
		)
	}
	if hasResumeWarning(resp) {
		t.Error("a replacement does not resume")
	}

	// The same with only the checkpoint knowing the bootstrap (status
	// names none after the move), and the machine changing.
	m = coreosState(t, ctx, capi.PhaseMoved, false)
	prior = clusterState(t, ctx, m)
	proposed = setAt(
		t,
		ctx,
		clusterState(t, ctx, m),
		bootstrapPath("coreos", "machine", "name"),
		types.StringValue("other"),
	)
	cp, _ := json.Marshal(capi.Checkpoint{
		Version:   capi.CheckpointVersion,
		Bootstrap: &capi.BootstrapRecord{Type: "coreos", Name: "test-bootstrap"},
	})
	resp = planThroughServer(t, ctx, prior, proposed, proposed, map[string][]byte{
		privateKeyCreate: cp,
	})
	if !replaces(resp, "bootstrap") {
		t.Errorf(
			"a bootstrap machine change before the bootstrap is deleted must replace, got %v",
			resp.RequiresReplace,
		)
	}

	// Once the checkpoint records the bootstrap deleted, nothing replaces.
	done := &capi.Checkpoint{
		Version:   capi.CheckpointVersion,
		Bootstrap: &capi.BootstrapRecord{Type: "coreos", Name: "test-bootstrap"},
	}
	done.Mark(capi.StepMoved)
	done.Mark(capi.StepBootstrapDeleted)
	cp, _ = json.Marshal(done)
	resp = planThroughServer(t, ctx, prior, proposed, proposed, map[string][]byte{
		privateKeyCreate: cp,
	})
	if len(resp.RequiresReplace) != 0 {
		t.Errorf(
			"after the bootstrap is deleted a machine change is in place, got %v",
			resp.RequiresReplace,
		)
	}
	if !hasResumeWarning(resp) {
		t.Errorf("no resume warning in %+v", resp.Diagnostics)
	}
}
