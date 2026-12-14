// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	capi "github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// managesItself is the private state of a cluster recorded as managing
// itself.
func managesItself() map[string][]byte {
	return map[string][]byte{privateKeyManagesItself: []byte(`{"v":1}`)}
}

// planViaServer plans from prior to config (nil: a destroy) through the
// protocol server, with the given private state, and returns the
// diagnostics.
func planViaServer(
	t *testing.T,
	prior, config *clusterV6Model,
	private map[string][]byte,
) []*tfprotov6.Diagnostic {
	t.Helper()
	ctx := context.Background()
	s := currentSchema(t, ctx)
	typ := s.Type().TerraformType(ctx)
	priorRaw := modelRaw(t, s, prior)
	configRaw := tftypes.NewValue(typ, nil)
	proposed := configRaw
	if config != nil {
		configRaw = modelRaw(t, s, config)
		if planComputedNull {
			configRaw = configOf(t, s, configRaw)
		}
		proposed = proposedNew(t, s, priorRaw, configRaw)
	}
	dv := func(v tftypes.Value) *tfprotov6.DynamicValue {
		d, err := tfprotov6.NewDynamicValue(typ, v)
		if err != nil {
			t.Fatal(err)
		}
		return &d
	}
	priv, err := json.Marshal(private)
	if err != nil {
		t.Fatal(err)
	}
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "capi_cluster",
		PriorState:       dv(priorRaw),
		ProposedNewState: dv(proposed),
		Config:           dv(configRaw),
		PriorPrivate:     priv,
	})
	if err != nil {
		t.Fatal(err)
	}
	lastPlanReplaces = resp.RequiresReplace
	lastPlanned = tftypes.NewValue(typ, nil)
	if resp.PlannedState != nil {
		if v, err := resp.PlannedState.Unmarshal(typ); err == nil {
			lastPlanned = v
		}
	}
	return resp.Diagnostics
}

// planComputedNull makes planViaServer send the configuration as Terraform
// does: every computed-only attribute null.
var planComputedNull bool

// lastPlanned is the planned state of the last planViaServer.
var lastPlanned tftypes.Value

// lastPlanReplaces are the paths the last planViaServer said replace.
var lastPlanReplaces []*tftypes.AttributePath

// diagnostic returns the first diagnostic of the severity whose summary is
// summary, or nil.
func diagnostic(
	diags []*tfprotov6.Diagnostic,
	severity tfprotov6.DiagnosticSeverity,
	summary string,
) *tfprotov6.Diagnostic {
	for _, d := range diags {
		if d.Severity == severity && d.Summary == summary {
			return d
		}
	}
	return nil
}

func TestClusterResource_ModifyPlan_DestroyRefusedForAClusterThatManagesItself(t *testing.T) {
	ctx := context.Background()
	state := externalModel(t, ctx, "admin@talos")

	diags := planViaServer(t, state, nil, managesItself())
	d := diagnostic(diags, tfprotov6.DiagnosticSeverityError, "Cluster is protected")
	if d == nil {
		t.Fatalf("diagnostics = %+v, want the cluster protected", diags)
	}
	for _, want := range []string{"default/test manages itself", "destroy", "deletion_protection = false", "removed block"} {
		if !strings.Contains(d.Detail, want) {
			t.Errorf("detail %q does not mention %q", d.Detail, want)
		}
	}

	if diags := planViaServer(t, state, nil, nil); hasError(diags) {
		t.Errorf("a cluster not recorded as managing itself is refused: %+v", diags)
	}

	state.DeletionProtection = types.BoolValue(false)
	if diags := planViaServer(t, state, nil, managesItself()); hasError(diags) {
		t.Errorf("deletion_protection = false still refuses the destroy: %+v", diags)
	}
}

func TestClusterResource_ModifyPlan_DeletionProtectionRefusesEveryDestroy(t *testing.T) {
	ctx := context.Background()
	state := externalModel(t, ctx, "admin@elsewhere")
	state.DeletionProtection = types.BoolValue(true)

	diags := planViaServer(t, state, nil, nil)
	d := diagnostic(diags, tfprotov6.DiagnosticSeverityError, "Cluster is protected")
	if d == nil || !strings.Contains(d.Detail, "deletion_protection = true") {
		t.Fatalf("diagnostics = %+v, want deletion_protection to refuse the destroy", diags)
	}
}

func TestClusterResource_ModifyPlan_ReplacementRefusedForAClusterThatManagesItself(t *testing.T) {
	ctx := context.Background()
	state := externalModel(t, ctx, "admin@talos")
	config := externalModel(t, ctx, "admin@talos")
	config.Name = types.StringValue("renamed")

	diags := planViaServer(t, state, config, managesItself())
	d := diagnostic(diags, tfprotov6.DiagnosticSeverityError, "Cluster is protected")
	if d == nil {
		t.Fatalf("diagnostics = %+v, want the replacement refused", diags)
	}
	if !strings.Contains(d.Detail, "replace") || !strings.Contains(d.Detail, "(name changes)") {
		t.Errorf("detail %q does not name the replacement and its cause", d.Detail)
	}

	// An update in place is not a replacement.
	inPlace := externalModel(t, ctx, "admin@talos")
	inPlace.Wait = mustObject(t, ctx, waitAttrTypes(), waitModel{
		Conditions: types.ListValueMust(types.StringType, []attr.Value{types.StringValue("Ready")}),
	})
	if diags := planViaServer(t, state, inPlace, managesItself()); hasError(diags) {
		t.Errorf("an in-place update is refused: %+v", diags)
	}

	state.DeletionProtection = types.BoolValue(false)
	config.DeletionProtection = types.BoolValue(false)
	if diags := planViaServer(t, state, config, managesItself()); hasError(diags) {
		t.Errorf("deletion_protection = false still refuses the replacement: %+v", diags)
	}
}

// A cluster that hosts itself (no management: the v7 shape) is refused
// once its create has finished, as the schema says; an unfinished create
// is not (its destroy cleans the bootstrap up), and false refuses nothing.
func TestDeletionRefusal_SelfHostedRefusedOnceFinished(t *testing.T) {
	ctx := context.Background()
	ready := coreosState(t, ctx, capi.PhaseReady, false)
	refusal, diags := deletionRefusal(ctx, ready, fakePrivate{}, "destroy", nil)
	if diags.HasError() || !strings.Contains(refusal, "hosts itself") ||
		!strings.Contains(refusal, "deletion_protection = false") {
		t.Errorf("refusal = %q, %v; want the finished self-hosted cluster refused", refusal, diags)
	}

	unfinished := coreosState(t, ctx, capi.PhaseMoved, false)
	if refusal, _ := deletionRefusal(
		ctx,
		unfinished,
		fakePrivate{},
		"destroy",
		nil,
	); refusal != "" {
		t.Errorf("an unfinished create is refused: %q", refusal)
	}

	ready.DeletionProtection = types.BoolValue(false)
	if refusal, _ := deletionRefusal(ctx, ready, fakePrivate{}, "destroy", nil); refusal != "" {
		t.Errorf("deletion_protection = false still refuses: %q", refusal)
	}
	ready.DeletionProtection = types.BoolValue(true)
	if refusal, _ := deletionRefusal(ctx, ready, fakePrivate{}, "destroy", nil); refusal == "" {
		t.Error("deletion_protection = true does not refuse a self-hosted cluster")
	}
}

func TestClusterResource_Delete_RefusedForAClusterThatManagesItself(t *testing.T) {
	ctx := context.Background()
	s := currentSchema(t, ctx)
	typ := s.Type().TerraformType(ctx)
	state := externalModel(t, ctx, "admin@talos")
	prior, err := tfprotov6.NewDynamicValue(typ, modelRaw(t, s, state))
	if err != nil {
		t.Fatal(err)
	}
	null, _ := tfprotov6.NewDynamicValue(typ, tftypes.NewValue(typ, nil))
	priv, _ := json.Marshal(managesItself())

	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName:       "capi_cluster",
		PriorState:     &prior,
		PlannedState:   &null,
		Config:         &null,
		PlannedPrivate: priv,
	})
	if err != nil {
		t.Fatal(err)
	}
	if diagnostic(
		resp.Diagnostics,
		tfprotov6.DiagnosticSeverityError,
		"Cluster is protected",
	) == nil {
		t.Fatalf("diagnostics = %+v, want the delete refused", resp.Diagnostics)
	}
	got, err := resp.NewState.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	if got.IsNull() {
		t.Error("a refused delete removed the cluster from state")
	}
}

func TestImportState_RecordsThatTheClusterManagesItself(t *testing.T) {
	stubImportedCluster(t, talosTopology(), true)
	private := importViaServer(t, "tinkerbell/talos")
	if _, ok := private[privateKeyManagesItself]; !ok {
		t.Errorf("private state %v does not record that the cluster manages itself", private)
	}

	// Schema 7 imports self-hosted clusters only (design §5.4).
	stubImportedCluster(t, talosTopology(), false)
	if _, _, diags := importClusterViaServer(t); !hasError(diags) {
		t.Error("a cluster that does not manage itself was imported")
	}
}

func TestRecordManagesItself(t *testing.T) {
	ctx := context.Background()
	stub := func(self bool, err error) {
		prev := managesItselfAt
		managesItselfAt = func(context.Context, string, string, string) (bool, error) {
			return self, err
		}
		t.Cleanup(func() { managesItselfAt = prev })
	}
	data := externalModel(t, ctx, "admin@talos")

	private := fakePrivate{}
	stub(true, nil)
	if _, _, d := recordManagesItself(ctx, private, data, "/kubeconfig"); d.HasError() {
		t.Fatal(d)
	}
	if _, ok := private[privateKeyManagesItself]; !ok {
		t.Fatal("not recorded")
	}

	stub(false, errors.New("workload API unreachable"))
	if _, _, d := recordManagesItself(ctx, private, data, "/kubeconfig"); d.HasError() {
		t.Fatal(d)
	}
	if _, ok := private[privateKeyManagesItself]; !ok {
		t.Error("a check that could not tell dropped the record")
	}

	stub(false, nil)
	if _, _, d := recordManagesItself(ctx, private, data, "/kubeconfig"); d.HasError() {
		t.Fatal(d)
	}
	if _, ok := private[privateKeyManagesItself]; ok {
		t.Error("a cluster that no longer manages itself is still recorded")
	}

	selfManaged := baseModel(t, ctx)
	mgmt := nullManagement()
	mgmt.SelfManaged = types.BoolValue(true)
	selfManaged.Management = mustObject(t, ctx, managementAttrTypes(), mgmt)
	stub(true, nil)
	if _, _, d := recordManagesItself(ctx, private, selfManaged, "/kubeconfig"); d.HasError() {
		t.Fatal(d)
	}
	if _, ok := private[privateKeyManagesItself]; ok {
		t.Error("a self-managed cluster is recorded")
	}
}

// plannedReplacements runs the plan modifiers of every attribute outside a
// collection. An attribute inside one that could replace the cluster would
// escape it, and a modifier of a kind it does not run would too.
func TestPlannedReplacements_ReachEveryReplacingAttribute(t *testing.T) {
	ctx := context.Background()
	s := currentSchema(t, ctx)
	replaces := func(desc string) bool {
		d := strings.ToLower(desc)
		return strings.Contains(d, "replac") || strings.Contains(d, "recreate")
	}
	var walk func(attrs map[string]schema.Attribute, p path.Path, inCollection bool)
	walk = func(attrs map[string]schema.Attribute, p path.Path, inCollection bool) {
		for name, a := range attrs {
			at := p.AtName(name)
			descs, supported := modifierDescriptions(ctx, a)
			if len(descs) > 0 && !supported && !inCollection {
				t.Errorf("%s has plan modifiers of a kind plannedReplacements does not run", at)
			}
			for _, d := range descs {
				if inCollection && replaces(d) {
					t.Errorf("%s, inside a collection, can replace the cluster: %q", at, d)
				}
			}
			switch n := a.(type) {
			case schema.SingleNestedAttribute:
				walk(n.Attributes, at, inCollection)
			case schema.ListNestedAttribute:
				walk(n.NestedObject.Attributes, at, true)
			case schema.MapNestedAttribute:
				walk(n.NestedObject.Attributes, at, true)
			case schema.SetNestedAttribute:
				walk(n.NestedObject.Attributes, at, true)
			}
		}
	}
	walk(s.Attributes, path.Empty(), false)
}

// modifierDescriptions returns the descriptions of an attribute's plan
// modifiers and whether requiresReplaceAt runs modifiers of its kind.
func modifierDescriptions(ctx context.Context, a schema.Attribute) ([]string, bool) {
	var out []string
	add := func(ms ...interface{ Description(context.Context) string }) {
		for _, m := range ms {
			out = append(out, m.Description(ctx))
		}
	}
	switch a := a.(type) {
	case schema.StringAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
	case schema.BoolAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
	case schema.Int64Attribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
	case schema.SingleNestedAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
	case schema.ObjectAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
	case schema.MapNestedAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
	case schema.MapAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
	case schema.ListNestedAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
	case schema.ListAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
	case schema.DynamicAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
	case schema.SetNestedAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
		return out, len(out) == 0
	case schema.SetAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
		return out, len(out) == 0
	case schema.Float64Attribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
		return out, len(out) == 0
	case schema.NumberAttribute:
		for _, m := range a.PlanModifiers {
			add(m)
		}
		return out, len(out) == 0
	}
	return out, true
}

func TestClusterResource_ModifyPlan_WarnsWhenTheControlPlaneChanges(t *testing.T) {
	ctx := context.Background()
	const summary = "Control-plane machines may be replaced"
	state := externalModel(t, ctx, "admin@talos")
	state.KubernetesVersion = types.StringValue("v1.36.0")

	bumped := externalModel(t, ctx, "admin@talos")
	bumped.KubernetesVersion = types.StringValue("v1.37.0")
	diags := planViaServer(t, state, bumped, nil)
	d := diagnostic(diags, tfprotov6.DiagnosticSeverityWarning, summary)
	if d == nil {
		t.Fatalf("diagnostics = %+v, want the control-plane warning", diags)
	}
	for _, want := range []string{"default/test", "kubernetes_version", "in place", "maxSurge 0"} {
		if !strings.Contains(d.Detail, want) {
			t.Errorf("detail %q does not mention %q", d.Detail, want)
		}
	}

	other := externalModel(t, ctx, "admin@talos")
	other.KubernetesVersion = types.StringValue("v1.36.0")
	other.DeletionProtection = types.BoolValue(true)
	if d := diagnostic(
		planViaServer(t, state, other, nil),
		tfprotov6.DiagnosticSeverityWarning,
		summary,
	); d != nil {
		t.Errorf("an update that leaves the control plane alone warns: %s", d.Detail)
	}
}

func TestSameInput_ComparesDynamicValuesByContent(t *testing.T) {
	obj := types.DynamicValue(types.ObjectValueMust(
		map[string]attr.Type{
			"replicas": types.NumberType,
			"tags":     types.TupleType{ElemTypes: []attr.Type{types.StringType}},
		},
		map[string]attr.Value{
			"replicas": types.NumberValue(big.NewFloat(3)),
			"tags": types.TupleValueMust(
				[]attr.Type{types.StringType},
				[]attr.Value{types.StringValue("a")},
			),
		},
	))
	m := types.DynamicValue(types.MapValueMust(types.DynamicType, map[string]attr.Value{
		"replicas": types.DynamicValue(types.Int64Value(3)),
		"tags": types.DynamicValue(
			types.ListValueMust(types.StringType, []attr.Value{types.StringValue("a")}),
		),
	}))
	if !sameInput(obj, m) {
		t.Error("an object and a map with the same content differ")
	}
	changed := types.DynamicValue(types.MapValueMust(types.DynamicType, map[string]attr.Value{
		"replicas": types.DynamicValue(types.Int64Value(5)),
		"tags": types.DynamicValue(
			types.ListValueMust(types.StringType, []attr.Value{types.StringValue("a")}),
		),
	}))
	if sameInput(obj, changed) {
		t.Error("different content compares the same")
	}
	if sameInput(types.DynamicUnknown(), obj) {
		t.Error("an unknown value compares the same as a known one")
	}
	if !sameInput(types.StringNull(), types.StringNull()) {
		t.Error("two nulls differ")
	}
}
