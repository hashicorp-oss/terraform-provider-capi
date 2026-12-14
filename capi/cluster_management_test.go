// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// kubeContext is a kubernetes block naming a kubeconfig file and context.
func kubeContext(t *testing.T, ctx context.Context, file, context string) types.Object {
	t.Helper()
	k := nullKubernetesBlock()
	k.ConfigPath = types.StringValue(file)
	if context != "" {
		k.ConfigContext = types.StringValue(context)
	}
	return kubernetesBlock(t, ctx, k)
}

// managementWith builds a management block; unset fields are null.
func managementWith(t *testing.T, ctx context.Context, m managementModel) types.Object {
	t.Helper()
	if m.SelfManaged.IsNull() && !m.SelfManaged.IsUnknown() {
		m.SelfManaged = types.BoolValue(false)
	}
	if m.Uninstall.IsNull() && !m.Uninstall.IsUnknown() {
		m.Uninstall = types.BoolValue(false)
	}
	null := nullManagement()
	if m.Providers.IsNull() {
		m.Providers = null.Providers
	}
	if m.Bootstrap.IsNull() {
		m.Bootstrap = null.Bootstrap
	}
	if m.Kubeconfig.IsNull() {
		m.Kubeconfig = null.Kubeconfig
	}
	if m.Kubernetes.IsNull() {
		m.Kubernetes = null.Kubernetes
	}
	if m.Cluster.IsNull() {
		m.Cluster = null.Cluster
	}
	return mustObject(t, ctx, managementAttrTypes(), m)
}

// externalModel is baseModel managed through a kubeconfig context.
func externalModel(t *testing.T, ctx context.Context, context string) *clusterV6Model {
	t.Helper()
	data := baseModel(t, ctx)
	data.Management = managementWith(t, ctx, managementModel{
		Kubernetes: kubeContext(t, ctx, "/etc/kube/config", context),
	})
	return data
}

// validateConfig runs ValidateConfig on a configuration built from data.
func validateConfig(
	t *testing.T,
	ctx context.Context,
	data *clusterV6Model,
) diag.Diagnostics {
	t.Helper()
	s := currentSchema(t, ctx)
	resp := &resource.ValidateConfigResponse{}
	(&clusterResource{}).ValidateConfig(
		ctx,
		resource.ValidateConfigRequest{Config: tfsdk.Config{Schema: s, Raw: modelRaw(t, s, data)}},
		resp,
	)
	return resp.Diagnostics
}

// modifyPlan runs ModifyPlan from state to plan and returns the response.
func modifyPlan(
	t *testing.T,
	ctx context.Context,
	state, plan *clusterV6Model,
) *resource.ModifyPlanResponse {
	t.Helper()
	s := currentSchema(t, ctx)
	set := func(m *clusterV6Model) tftypes.Value {
		return modelRaw(t, s, m)
	}
	stateRaw, planRaw := set(state), set(plan)
	resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: s, Raw: planRaw}}
	(&clusterResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{
		State:  tfsdk.State{Schema: s, Raw: stateRaw},
		Plan:   tfsdk.Plan{Schema: s, Raw: planRaw},
		Config: tfsdk.Config{Schema: s, Raw: planRaw},
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return resp
}

func TestClusterResource_ModifyPlan_RefKeptAcrossInPlaceChange(t *testing.T) {
	ctx := context.Background()
	state := externalModel(t, ctx, "admin@talos")
	state.Ref = clusterRefValue(t, "test", "default", testClusterToken)

	plan := externalModel(t, ctx, "admin@talos")
	plan.ControlPlane = controlPlaneValue(t, ctx, "kubeadm", 3,
		templateRef(t, ctx, "DockerMachineTemplate", "cp-aaaa"), types.DynamicNull())
	plan.Ref = types.ObjectUnknown(clusterRefAttrTypes())

	resp := modifyPlan(t, ctx, state, plan)
	var got types.Object
	resp.Diagnostics.Append(resp.Plan.GetAttribute(ctx, path.Root("ref"), &got)...)
	if !got.Equal(state.Ref) {
		t.Errorf("planned ref = %v, want the prior %v", got, state.Ref)
	}

	// The managing cluster's token rotates: the ref carries the new one.
	moved := externalModel(t, ctx, "admin@talos")
	moved.Management = managementWith(t, ctx, managementModel{
		Cluster: clusterRefValue(t, "management", "default", "rotated"),
	})
	moved.Ref = types.ObjectUnknown(clusterRefAttrTypes())
	resp = modifyPlan(t, ctx, state, moved)
	resp.Diagnostics.Append(resp.Plan.GetAttribute(ctx, path.Root("ref"), &got)...)
	if got.IsUnknown() || got.IsNull() {
		t.Fatalf("planned ref = %v, want it known", got)
	}
	attrs := got.Attributes()
	if !attrs["name"].Equal(types.StringValue("test")) ||
		!attrs["namespace"].Equal(types.StringValue("default")) ||
		!attrs["token"].Equal(types.StringValue("rotated")) {
		t.Errorf("planned ref = %v, want test/default with the rotated token", attrs)
	}
}

func TestRefValue(t *testing.T) {
	ctx := context.Background()

	t.Run("management.cluster", func(t *testing.T) {
		data := baseModel(t, ctx)
		data.Management = managementWith(t, ctx, managementModel{
			Cluster: tokenRef(t, "https://mgmt:6443", "mgmt-ca", "mgmt-token"),
		})
		got, d := refValue(ctx, data)
		if d.HasError() {
			t.Fatal(d)
		}
		ref, d := readClusterRef(ctx, got)
		if d.HasError() {
			t.Fatal(d)
		}
		if ref.Name.ValueString() != "test" || ref.Namespace.ValueString() != "default" {
			t.Errorf("ref = %s/%s", ref.Namespace.ValueString(), ref.Name.ValueString())
		}
		if ref.Endpoint.ValueString() != "https://mgmt:6443" ||
			ref.CACertificate.ValueString() != "mgmt-ca" ||
			ref.Token.ValueString() != "mgmt-token" {
			t.Errorf("ref = %+v, want the managing cluster's endpoint, CA and token", ref)
		}
	})

	selfManagedAt := func(phase string) *clusterV6Model {
		data := baseModel(t, ctx)
		data.Management = selfManaged(t, ctx)
		st := nullStatusModel()
		st.Phase = types.StringValue(phase)
		st.Endpoint = types.StringValue("https://10.0.0.1:6443")
		st.CACertificate = types.StringValue("test-ca")
		data.Status = mustObject(t, ctx, statusAttrTypes(), st)
		return data
	}

	t.Run("self-managed ready", func(t *testing.T) {
		data := selfManagedAt(string(capi.PhaseReady))
		data.Token = "fresh"
		got, d := refValue(ctx, data)
		if d.HasError() {
			t.Fatal(d)
		}
		ref, d := readClusterRef(ctx, got)
		if d.HasError() {
			t.Fatal(d)
		}
		if ref.Endpoint.ValueString() != "https://10.0.0.1:6443" ||
			ref.CACertificate.ValueString() != "test-ca" || ref.Token.ValueString() != "fresh" {
			t.Errorf("ref = %+v, want the cluster's endpoint and CA and the apply's token", ref)
		}
	})

	t.Run("self-managed keeps the recorded token", func(t *testing.T) {
		data := selfManagedAt(string(capi.PhaseReady))
		data.Ref = tokenRef(t, "https://10.0.0.1:6443", "test-ca", "recorded")
		got, d := refValue(ctx, data)
		if d.HasError() {
			t.Fatal(d)
		}
		if tok := got.Attributes()["token"]; !tok.Equal(types.StringValue("recorded")) {
			t.Errorf("token = %v, want the recorded one", tok)
		}
	})

	t.Run("self-managed paused", func(t *testing.T) {
		got, d := refValue(ctx, selfManagedAt(string(capi.PhasePaused)))
		if d.HasError() {
			t.Fatal(d)
		}
		if !got.IsNull() {
			t.Errorf("ref = %v, want null before the cluster is ready", got)
		}
	})
}

func TestPreviousManagementManifests(t *testing.T) {
	ctx := context.Background()
	if got, d := previousManagementManifests(ctx, nil, false); d.HasError() || got != nil {
		t.Fatalf("create: %v %v", got, d)
	}
	state := externalModel(t, ctx, "admin@talos")
	list, d := types.ListValueFrom(ctx, types.StringType, []string{
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n",
		"",
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: b}\n",
	})
	if d.HasError() {
		t.Fatal(d)
	}
	state.Manifests = mustObject(
		t,
		ctx,
		manifestsAttrTypes(),
		manifestsModel{Management: list, Secrets: types.ListNull(types.StringType)},
	)
	got, d := previousManagementManifests(ctx, state, false)
	if d.HasError() {
		t.Fatal(d)
	}
	ids, err := capi.ManifestIdentities(got)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0].Name != "a" || ids[1].Name != "b" {
		t.Errorf("previous = %+v, want a and b", ids)
	}
}

// A cluster managed by a self-managed capi_cluster hands its dependents
// that cluster's endpoint, CA and token: its objects live there.
func TestRefValue_ManagedBySelfManagedCluster(t *testing.T) {
	ctx := context.Background()
	mgmt := baseModel(t, ctx)
	mgmt.Name = types.StringValue("kairos")
	mgmt.Management = selfManaged(t, ctx)
	st := nullStatusModel()
	st.Phase = types.StringValue(string(capi.PhaseReady))
	st.Endpoint = types.StringValue("https://10.0.0.1:6443")
	st.CACertificate = types.StringValue("kairos-ca")
	mgmt.Status = mustObject(t, ctx, statusAttrTypes(), st)
	mgmt.Token = "kairos-token"
	mgmtRef, d := refValue(ctx, mgmt)
	if d.HasError() {
		t.Fatal(d)
	}

	edge := baseModel(t, ctx)
	edge.Name = types.StringValue("edge")
	edge.Management = managementWith(t, ctx, managementModel{Cluster: mgmtRef})
	edgeRef, d := refValue(ctx, edge)
	if d.HasError() {
		t.Fatal(d)
	}
	ref, d := readClusterRef(ctx, edgeRef)
	if d.HasError() {
		t.Fatal(d)
	}
	if ref.Name.ValueString() != "edge" || ref.Endpoint.ValueString() != "https://10.0.0.1:6443" ||
		ref.Token.ValueString() != "kairos-token" {
		t.Errorf("edge's ref = %+v, want edge on kairos's endpoint with its token", ref)
	}
}

// A managed cluster is replaced when it moves to another manager (its name
// or namespace) or starts or stops being managed, never when the manager's
// credentials change: a rotated token must not destroy the clusters it
// manages.
func TestClusterResource_ManagementCredentialsChangeInPlace(t *testing.T) {
	ctx := context.Background()
	managed := func(name, token string) *clusterV6Model {
		data := baseModel(t, ctx)
		data.Management = managementWith(t, ctx, managementModel{
			Cluster: clusterRefValue(t, name, "default", token),
		})
		return data
	}
	replaced := func(state, config *clusterV6Model) bool {
		t.Helper()
		if diags := planViaServer(t, state, config, nil); hasError(diags) {
			t.Fatalf("plan: %+v", diags)
		}
		return len(lastPlanReplaces) > 0
	}
	if replaced(managed("mgmt", "a"), managed("mgmt", "rotated")) {
		t.Errorf("a rotated management token replaces the cluster: %v", lastPlanReplaces)
	}
	if !replaced(managed("mgmt", "a"), managed("other", "a")) {
		t.Error("another manager does not replace the cluster")
	}
	if !replaced(managed("mgmt", "a"), baseModel(t, ctx)) {
		t.Error("a managed cluster that starts hosting itself is not replaced")
	}
}
