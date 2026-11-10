// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// clusterStub serves a capi.Manager for an external cluster without a
// management cluster: applies succeed, the readiness wait returns waitErr,
// and the cluster describes itself as fresh.
type clusterStub struct {
	waitErr error
}

func (clusterStub) Apply(context.Context, *capi.Cluster, []byte) error { return nil }

func (clusterStub) Delete(context.Context, *capi.Cluster, string, string) error { return nil }

func (clusterStub) Pause(context.Context, *capi.Cluster, string, string) error { return nil }

func (clusterStub) Unpause(context.Context, *capi.Cluster, string, string) error { return nil }

func (clusterStub) Get(
	_ context.Context,
	_ *capi.Cluster,
	name, namespace string,
) (*unstructured.Unstructured, error) {
	return &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": name, "namespace": namespace},
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Available", "status": "True", "reason": "Fresh"},
		}},
	}}, nil
}

func (clusterStub) WaitForControlPlane(
	context.Context,
	*capi.Cluster,
	string, string,
	capi.WaitOptions,
) error {
	return nil
}

func (clusterStub) WaitForWorkers(
	context.Context,
	*capi.Cluster,
	string, string,
	capi.WaitOptions,
) error {
	return nil
}

func (s clusterStub) WaitForClusterReady(
	context.Context,
	*capi.Cluster,
	string, string,
	capi.WaitOptions,
) error {
	return s.waitErr
}

func (clusterStub) WaitForClusterDeleted(
	context.Context,
	*capi.Cluster,
	string, string,
	capi.WaitOptions,
) error {
	return nil
}

func (clusterStub) WaitForAddons(
	context.Context,
	*capi.Cluster,
	string, string,
	capi.WaitOptions,
) error {
	return nil
}

func (clusterStub) WaitForMachineNodes(
	context.Context,
	*capi.Cluster,
	string, string,
	capi.WaitOptions,
) error {
	return nil
}

func (clusterStub) GetKubeconfig(context.Context, *capi.Cluster, string, string) (string, error) {
	return "", nil
}

func (clusterStub) Describe(context.Context, *capi.Cluster, string, string) (string, error) {
	return "Cluster/dev True (fresh)", nil
}

// clusterUpdate is what an Update through the provider server returned.
type clusterUpdate struct {
	State       tfsdk.State
	Diagnostics []*tfprotov6.Diagnostic
}

func (u clusterUpdate) hasError() bool {
	for _, d := range u.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			return true
		}
	}
	return false
}

// updateCluster runs capi_cluster's Update through the provider server (so
// private state is real), from a stored, ready external cluster to a
// Kubernetes version change, on a stubbed manager.
func updateCluster(t *testing.T, stub clusterStub) (clusterResourceModel, clusterUpdate) {
	t.Helper()
	ctx := context.Background()
	gen := capi.NewManifestGenerator(
		fixtureKinds{fixtureCatalog(t, "core.yaml", "docker-kubeadm.yaml")},
	)
	prev := newClusterManager
	newClusterManager = func() *capi.Manager {
		return capi.NewManager(
			capi.WithManifestGenerator(gen),
			capi.WithApplier(stub),
			capi.WithWaiter(stub),
			capi.WithInfoRetriever(stub),
			capi.WithDescriber(stub),
		)
	}
	t.Cleanup(func() { newClusterManager = prev })
	r := &clusterResource{}
	sets := []setting{
		{path.Root("name"), "dev"},
		{path.Root("namespace"), "default"},
		{path.Root("kubernetes_version"), "v1.31.0"},
		{path.Root("infrastructure").AtName("provider"), "docker"},
		{path.Root("control_plane").AtName("provider"), "kubeadm"},
		{path.Root("management").AtName("kubeconfig"), dummyKubeconfig},
	}
	for k, v := range map[string]string{
		"api_group":   "infrastructure.cluster.x-k8s.io",
		"api_version": "infrastructure.cluster.x-k8s.io/v1beta2",
		"kind":        "DockerMachineTemplate",
		"name":        "dev-cp",
		"namespace":   "default",
	} {
		sets = append(
			sets,
			setting{path.Root("control_plane").AtName("infrastructure").AtName(k), v},
		)
	}
	s := currentSchema(t, ctx)
	var state clusterResourceModel
	if d := (tfsdk.Plan{Schema: s, Raw: configValue(t, sets...)}).Get(ctx, &state); d.HasError() {
		t.Fatal(d)
	}
	state.Id = types.StringValue("dev")
	r.ensureManagementComputed(ctx, &state)
	r.ensureWaitComputed(ctx, &state)
	state.Status = mustObject(t, ctx, statusAttrTypes(), statusModel{
		Phase:            types.StringValue(string(capi.PhaseReady)),
		Error:            types.StringNull(),
		Endpoint:         types.StringValue("https://10.0.0.10:6443"),
		CACertificate:    types.StringNull(),
		Description:      types.StringValue("Cluster/dev True (stale)"),
		BootstrapCluster: types.StringNull(),
		Conditions:       types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
	})
	if d := setRef(ctx, &state); d.HasError() {
		t.Fatal(d)
	}
	state.LastOperation = recordedOperation(t)

	plan := state
	plan.KubernetesVersion = types.StringValue("v1.32.0")
	plan.LastOperation = types.ObjectUnknown(lastOperationAttrTypes())

	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	ps := &provider.SchemaResponse{}
	New("test")().Schema(ctx, provider.SchemaRequest{}, ps)
	pt := ps.Schema.Type().TerraformType(ctx)
	pcfg, err := tfprotov6.NewDynamicValue(pt, tftypes.NewValue(pt, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.ConfigureProvider(
		ctx,
		&tfprotov6.ConfigureProviderRequest{Config: &pcfg},
	); err != nil {
		t.Fatal(err)
	}
	typ := s.Type().TerraformType(ctx)
	dv := func(m *clusterResourceModel) *tfprotov6.DynamicValue {
		d, err := tfprotov6.NewDynamicValue(typ, modelRaw(t, s, m))
		if err != nil {
			t.Fatal(err)
		}
		return &d
	}
	resp, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName:     "capi_cluster",
		PriorState:   dv(&state),
		PlannedState: dv(&plan),
		Config:       dv(&plan),
	})
	if err != nil {
		t.Fatal(err)
	}
	newState, err := resp.NewState.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	return state, clusterUpdate{
		State:       tfsdk.State{Schema: s, Raw: newState},
		Diagnostics: resp.Diagnostics,
	}
}

// The planned (prior) status comes back exactly, the stale description
// included, and the readiness wait is in last_operation.
func TestClusterResource_UpdateReturnsThePlannedStatus(t *testing.T) {
	state, resp := updateCluster(t, clusterStub{})
	if resp.hasError() {
		for _, d := range resp.Diagnostics {
			t.Errorf("%s: %s", d.Summary, d.Detail)
		}
		t.FailNow()
	}
	if got := attrAt(t, resp.State, path.Root("status")); !got.Equal(state.Status) {
		t.Errorf("status = %v, want the planned %v", got, state.Status)
	}
	if v := attrAt(t, resp.State, path.Root("kubernetes_version")); !v.Equal(
		types.StringValue("v1.32.0"),
	) {
		t.Errorf("kubernetes_version = %v", v)
	}
	if v := attrAt(t, resp.State, path.Root("ref")); !v.Equal(state.Ref) {
		t.Errorf("ref = %v, want the planned %v", v, state.Ref)
	}
	lo := lastOperationOf(t, resp.State)
	if lo.Action.ValueString() != operationUpdate || lo.Outcome.ValueString() != outcomeSucceeded {
		t.Errorf("last_operation = %v/%v", lo.Action, lo.Outcome)
	}
	var waits []operationWaitModel
	lo.Waits.ElementsAs(context.Background(), &waits, false)
	if len(waits) != 1 || waits[0].Target.ValueString() != "Cluster default/dev" ||
		waits[0].Outcome.ValueString() != capi.WaitSucceeded {
		t.Errorf("waits = %+v", waits)
	}
}

// A failed update saves the prior state, its version included, with the
// failure and the wait that failed in last_operation.
func TestClusterResource_FailedUpdateKeepsThePriorState(t *testing.T) {
	state, resp := updateCluster(t, clusterStub{
		waitErr: capi.MarkTimedOut(errors.New("Cluster default/dev did not reach [Available]")),
	})
	if !resp.hasError() {
		t.Fatal("want the readiness error")
	}
	if v := attrAt(t, resp.State, path.Root("kubernetes_version")); !v.Equal(
		state.KubernetesVersion,
	) {
		t.Errorf("kubernetes_version = %v, want the prior %v", v, state.KubernetesVersion)
	}
	if v := attrAt(t, resp.State, path.Root("status")); !v.Equal(state.Status) {
		t.Errorf("status = %v, want the prior", v)
	}
	lo := lastOperationOf(t, resp.State)
	if lo.Outcome.ValueString() != outcomeFailed {
		t.Errorf("outcome = %v", lo.Outcome)
	}
	ctx := context.Background()
	var waits []operationWaitModel
	lo.Waits.ElementsAs(ctx, &waits, false)
	if len(waits) != 1 || waits[0].Outcome.ValueString() != capi.WaitTimedOut {
		t.Errorf("waits = %+v", waits)
	}
	var failures []operationFailureModel
	lo.Failures.ElementsAs(ctx, &failures, false)
	if len(failures) != 1 || failures[0].Object.ValueString() != "Cluster default/dev" ||
		!strings.HasPrefix(failures[0].Reason.ValueString(), "stopped at phase ") {
		t.Errorf("failures = %+v", failures)
	}
}
