// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"strings"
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
func clusterState(t *testing.T, ctx context.Context, m *clusterResourceModel) tfsdk.State {
	t.Helper()
	s := currentSchema(t, ctx)
	st := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
	if d := st.Set(ctx, m); d.HasError() {
		t.Fatal(d)
	}
	return st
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

// A configuration without `wait` plans the default, not an unknown that
// reads as the prior value removed, on an update.
func TestClusterResource_Plan_WaitStaysKnownWhenUnset(t *testing.T) {
	ctx := context.Background()
	m := externalModel(t, ctx, "admin@talos")
	m.Wait = defaultWait(t, ctx)
	m.KubernetesVersion = types.StringValue("v1.34.0")
	prior := clusterState(t, ctx, m)
	proposed := setAt(
		t,
		ctx,
		clusterState(t, ctx, m),
		path.Root("kubernetes_version"),
		types.StringValue("v1.35.0"),
	)
	config := setAt(t, ctx, proposed, path.Root("wait"), types.ObjectNull(waitAttrTypes()))
	resp := planThroughServer(t, ctx, prior, proposed, config, nil)
	var wait types.Object
	plannedAt(t, ctx, prior, resp, path.Root("wait"), &wait)
	if wait.IsUnknown() || !wait.Equal(m.Wait) {
		t.Errorf("planned wait = %v, want the default %v", wait, m.Wait)
	}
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
) *clusterResourceModel {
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
	p := path.Root("management").AtName("bootstrap")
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
		bootstrapPath("boot"),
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
	var status types.Object
	plannedAt(t, ctx, prior, resp, path.Root("status"), &status)
	if !status.IsUnknown() {
		t.Errorf("planned status = %v, want unknown for the resume", status)
	}
	if !hasResumeWarning(resp) {
		t.Errorf("no resume warning in %+v", resp.Diagnostics)
	}
	var device types.String
	plannedAt(t, ctx, prior, resp, bootstrapPath("boot", "device"), &device)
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
	proposed = setAt(t, ctx, proposed, bootstrapPath("type"), types.StringValue("kind"))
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
		bootstrapPath("type"),
		types.StringValue("kind"),
	)
	resp := planThroughServer(t, ctx, prior, proposed, proposed, nil)
	if !replaces(resp, "management", "bootstrap") {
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
		bootstrapPath("machine"),
		types.StringValue("other"),
	)
	cp, _ := json.Marshal(capi.Checkpoint{
		Version:   capi.CheckpointVersion,
		Bootstrap: &capi.BootstrapRecord{Type: "coreos", Name: "test-bootstrap"},
	})
	resp = planThroughServer(t, ctx, prior, proposed, proposed, map[string][]byte{
		privateKeyCreate: cp,
	})
	if !replaces(resp, "management", "bootstrap") {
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

func TestClusterResource_Schema_BootstrapDescribesInPlaceChanges(t *testing.T) {
	bs, ok := clusterAttributeAt(t, "management", "bootstrap").(interface{ GetMarkdownDescription() string })
	if !ok {
		t.Fatal("management.bootstrap has no description")
	}
	desc := bs.GetMarkdownDescription()
	for _, want := range []string{"in place", "`type`", "`machine`"} {
		if !strings.Contains(desc, want) {
			t.Errorf("management.bootstrap description lacks %q: %s", want, desc)
		}
	}
}

// A kind other than the one the cluster's objects are rendered under
// (recorded in private state at every apply) replaces the cluster; the
// recorded kind, or no record, is an update.
func TestClusterResource_Plan_KindChangeAgainstTheRecordReplaces(t *testing.T) {
	ctx := context.Background()
	state := storedExternalCluster(t)
	prior := clusterState(t, ctx, &state)
	withKind := setAt(
		t,
		ctx,
		clusterState(t, ctx, &state),
		path.Root("infrastructure").AtName("kind"),
		types.StringValue("DevCluster"),
	)
	record := func(kind string) map[string][]byte {
		raw, err := json.Marshal(templateRecord{
			Version: templateRecordVersion,
			Current: map[string]capi.RecordedTemplate{},
			Kinds:   map[string]string{capi.KindRoleInfrastructure: kind},
		})
		if err != nil {
			t.Fatal(err)
		}
		return map[string][]byte{privateKeyTemplates: raw}
	}
	resp := planThroughServer(t, ctx, prior, withKind, withKind, record("DockerCluster"))
	if !replaces(resp, "infrastructure", "kind") {
		t.Errorf("a kind the objects are not rendered under must replace: %v", resp.RequiresReplace)
	}
	resp = planThroughServer(t, ctx, prior, withKind, withKind, record("DevCluster"))
	if len(resp.RequiresReplace) != 0 {
		t.Errorf("naming the recorded kind is in place, got %v", resp.RequiresReplace)
	}
	resp = planThroughServer(t, ctx, prior, withKind, withKind, nil)
	if len(resp.RequiresReplace) != 0 {
		t.Errorf("a kind with no record is in place, got %v", resp.RequiresReplace)
	}
}
