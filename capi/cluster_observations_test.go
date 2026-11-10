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
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

// clusterStub serves a capi.Manager for an external cluster without a
// management cluster: applies succeed, the readiness wait returns waitErr,
// a read returns getErr, deletions are recorded in deleted (the Cluster's
// key and the kubeconfig they went through), and the cluster describes
// itself as fresh.
type clusterStub struct {
	waitErr error
	getErr  error
	deleted *[]string
	// spec, when set, is the live Cluster's spec; controlPlane, when set,
	// is the control-plane object its controlPlaneRef names.
	spec         map[string]any
	controlPlane *unstructured.Unstructured
}

func (clusterStub) Apply(context.Context, *capi.Cluster, []byte) error { return nil }

func (s clusterStub) Delete(_ context.Context, c *capi.Cluster, name, namespace string) error {
	if s.deleted != nil {
		*s.deleted = append(*s.deleted, capi.ObjectKey(namespace, name)+" via "+c.KubeconfigPath)
	}
	return nil
}

func (clusterStub) Pause(context.Context, *capi.Cluster, string, string) error { return nil }

func (clusterStub) Unpause(context.Context, *capi.Cluster, string, string) error { return nil }

func (s clusterStub) Get(
	_ context.Context,
	_ *capi.Cluster,
	name, namespace string,
) (*unstructured.Unstructured, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": name, "namespace": namespace},
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Available", "status": "True", "reason": "Fresh"},
		}},
	}}
	if s.spec != nil {
		obj.Object["spec"] = runtime.DeepCopyJSON(s.spec)
	}
	return obj, nil
}

// objectClients serves the manager's object client (GetClusterInfo reads
// the Cluster through it) from a fake holding what Get would answer: the
// Cluster for every name, or nothing (NotFound) and a failing get for the
// stub's getErr.
func (s clusterStub) objectClients(t *testing.T) func(*capi.Cluster) (*capi.ObjectClient, error) {
	t.Helper()
	gvk := k8sschema.GroupVersionKind{
		Group:   "cluster.x-k8s.io",
		Version: "v1beta2",
		Kind:    "Cluster",
	}
	cpGVK := k8sschema.GroupVersionKind{
		Group:   "controlplane.cluster.x-k8s.io",
		Version: "v1beta2",
		Kind:    "KubeadmControlPlane",
	}
	client, fake := fakeObjectClient(t, gvk, cpGVK)
	if s.controlPlane != nil {
		if err := fake.Tracker().Add(s.controlPlane); err != nil {
			t.Fatal(err)
		}
	}
	fake.PrependReactor(
		"get",
		"clusters",
		func(action k8stesting.Action) (bool, runtime.Object, error) {
			ga, ok := action.(k8stesting.GetAction)
			if !ok {
				return false, nil, nil
			}
			if s.getErr != nil {
				if errors.Is(s.getErr, capi.ErrClusterNotFound) {
					return true, nil, apierrors.NewNotFound(
						k8sschema.GroupResource{Group: gvk.Group, Resource: "clusters"},
						ga.GetName(),
					)
				}
				return true, nil, s.getErr
			}
			obj, _ := s.Get(context.Background(), nil, ga.GetName(), ga.GetNamespace())
			obj.SetGroupVersionKind(gvk)
			return true, obj, nil
		},
	)
	return func(*capi.Cluster) (*capi.ObjectClient, error) { return client, nil }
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

// stubClusterManager makes every capi_cluster the provider server configures
// run on a manager built from the stub (and extra options, a bootstrapper
// say) for the rest of the test.
func stubClusterManager(t *testing.T, stub clusterStub, extra ...capi.ManagerOption) {
	t.Helper()
	gen := capi.NewManifestGenerator(
		fixtureKinds{fixtureCatalog(t, "core.yaml", "docker-kubeadm.yaml")},
	)
	prev := newClusterManager
	newClusterManager = func() *capi.Manager {
		opts := []capi.ManagerOption{
			capi.WithManifestGenerator(gen),
			capi.WithApplier(stub),
			capi.WithWaiter(stub),
			capi.WithInfoRetriever(stub),
			capi.WithDescriber(stub),
			capi.WithObjectClients(stub.objectClients(t)),
		}
		return capi.NewManager(append(opts, extra...)...)
	}
	t.Cleanup(func() { newClusterManager = prev })
}

// storedExternalCluster is the state of a ready docker/kubeadm cluster on
// an external management cluster (management.kubeconfig).
func storedExternalCluster(t *testing.T) clusterResourceModel {
	t.Helper()
	ctx := context.Background()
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
	return state
}

// clusterServer is a configured provider server with capi_cluster's schema,
// and dv encodes a model for it (nil for a null value).
type clusterServer struct {
	tfprotov6.ProviderServer
	schema schema.Schema
	typ    tftypes.Type
}

func newClusterServer(t *testing.T) clusterServer {
	t.Helper()
	ctx := context.Background()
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
	s := currentSchema(t, ctx)
	return clusterServer{ProviderServer: server, schema: s, typ: s.Type().TerraformType(ctx)}
}

func (c clusterServer) dv(t *testing.T, m *clusterResourceModel) *tfprotov6.DynamicValue {
	t.Helper()
	raw := tftypes.NewValue(c.typ, nil)
	if m != nil {
		raw = modelRaw(t, c.schema, m)
	}
	d, err := tfprotov6.NewDynamicValue(c.typ, raw)
	if err != nil {
		t.Fatal(err)
	}
	return &d
}

// state decodes a returned state; a null one is reported as such.
func (c clusterServer) state(t *testing.T, v *tfprotov6.DynamicValue) (tfsdk.State, bool) {
	t.Helper()
	if v == nil {
		return tfsdk.State{}, false
	}
	raw, err := v.Unmarshal(c.typ)
	if err != nil {
		t.Fatal(err)
	}
	return tfsdk.State{Schema: c.schema, Raw: raw}, !raw.IsNull()
}

// updateCluster runs capi_cluster's Update through the provider server (so
// private state is real), from a stored, ready external cluster to a
// Kubernetes version change, on a stubbed manager.
func updateCluster(t *testing.T, stub clusterStub) (clusterResourceModel, clusterUpdate) {
	t.Helper()
	ctx := context.Background()
	stubClusterManager(t, stub)
	state := storedExternalCluster(t)

	plan := state
	plan.KubernetesVersion = types.StringValue("v1.32.0")
	plan.LastOperation = types.ObjectUnknown(lastOperationAttrTypes())

	server := newClusterServer(t)
	resp, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName:     "capi_cluster",
		PriorState:   server.dv(t, &state),
		PlannedState: server.dv(t, &plan),
		Config:       server.dv(t, &plan),
	})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := server.state(t, resp.NewState)
	return state, clusterUpdate{State: st, Diagnostics: resp.Diagnostics}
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
