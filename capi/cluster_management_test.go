// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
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
func externalModel(t *testing.T, ctx context.Context, context string) *clusterResourceModel {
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
	data *clusterResourceModel,
) diag.Diagnostics {
	t.Helper()
	s := currentSchema(t, ctx)
	st := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
	if d := st.Set(ctx, data); d.HasError() {
		t.Fatal(d)
	}
	resp := &resource.ValidateConfigResponse{}
	(&clusterResource{}).ValidateConfig(
		ctx,
		resource.ValidateConfigRequest{Config: tfsdk.Config{Schema: s, Raw: st.Raw}},
		resp,
	)
	return resp.Diagnostics
}

func TestClusterResource_ValidateConfig_ManagementConnection(t *testing.T) {
	ctx := context.Background()
	const required = "management cluster required"
	kubeconfig := types.StringValue(twoContextKubeconfig)
	kube := kubeContext(t, ctx, "/etc/kube/config", "admin@talos")
	ref := clusterRefValue(t, "mgmt", "default", connectionModel{
		Kubeconfig:     kubeconfig,
		Kubernetes:     types.ObjectNull(kubernetesConfigAttrTypes()),
		Endpoint:       types.StringNull(),
		Secrets:        types.MapNull(types.StringType),
		SecretsCluster: types.StringNull(),
	})
	cases := map[string]struct {
		mgmt types.Object
		want string // "" = valid
	}{
		"nothing":                   {types.ObjectNull(managementAttrTypes()), required},
		"not self-managed, nothing": {managementWith(t, ctx, managementModel{}), required},
		"kubeconfig and kubernetes": {
			managementWith(t, ctx, managementModel{Kubeconfig: kubeconfig, Kubernetes: kube}),
			"at most one",
		},
		"kubernetes and self-managed": {
			managementWith(
				t,
				ctx,
				managementModel{Kubernetes: kube, SelfManaged: types.BoolValue(true)},
			),
			"self_managed",
		},
		"cluster":    {managementWith(t, ctx, managementModel{Cluster: ref}), ""},
		"kubernetes": {managementWith(t, ctx, managementModel{Kubernetes: kube}), ""},
		"self-managed": {
			managementWith(t, ctx, managementModel{SelfManaged: types.BoolValue(true)}),
			"",
		},
		"providers on an external cluster": {
			managementWith(t, ctx, managementModel{
				Kubernetes: kube,
				Providers: providersValue(t, ctx, map[string]types.Map{
					"addon": mustProviderMap(
						t,
						ctx,
						map[string]providerModel{"helm": nullProviderModel()},
					),
				}),
			}),
			"",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			data := baseModel(t, ctx)
			data.Management = tc.mgmt
			diags := validateConfig(t, ctx, data)
			if tc.want == "" {
				if diags.HasError() {
					t.Errorf("want valid, got %v", diags)
				}
				return
			}
			if !hasErrorContaining(diags, tc.want) {
				t.Errorf("want an error containing %q, got %v", tc.want, diags)
			}
		})
	}
}

// modifyPlan runs ModifyPlan from state to plan and returns the response.
func modifyPlan(
	t *testing.T,
	ctx context.Context,
	state, plan *clusterResourceModel,
) *resource.ModifyPlanResponse {
	t.Helper()
	s := currentSchema(t, ctx)
	set := func(m *clusterResourceModel) tftypes.Value {
		st := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
		if d := st.Set(ctx, m); d.HasError() {
			t.Fatal(d)
		}
		return st.Raw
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
	ref, d := refValue(ctx, state)
	if d.HasError() {
		t.Fatal(d)
	}
	state.Ref = ref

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

	moved := externalModel(t, ctx, "admin@elsewhere")
	moved.Ref = types.ObjectUnknown(clusterRefAttrTypes())
	resp = modifyPlan(t, ctx, state, moved)
	resp.Diagnostics.Append(resp.Plan.GetAttribute(ctx, path.Root("ref"), &got)...)
	if got.IsUnknown() || got.IsNull() {
		t.Fatalf("planned ref = %v, want name and namespace known", got)
	}
	attrs := got.Attributes()
	if !attrs["name"].Equal(types.StringValue("test")) ||
		!attrs["namespace"].Equal(types.StringValue("default")) {
		t.Errorf("planned ref name/namespace = %v", attrs)
	}
	if !attrs["connection"].IsUnknown() {
		t.Errorf(
			"planned ref connection = %v, want unknown after a connection change",
			attrs["connection"],
		)
	}
}

func TestRefValue(t *testing.T) {
	ctx := context.Background()

	t.Run("management.cluster", func(t *testing.T) {
		inner := connectionModel{
			Kubeconfig:     types.StringValue(twoContextKubeconfig),
			Kubernetes:     types.ObjectNull(kubernetesConfigAttrTypes()),
			Endpoint:       types.StringNull(),
			Secrets:        types.MapNull(types.StringType),
			SecretsCluster: types.StringNull(),
		}
		data := baseModel(t, ctx)
		data.Management = managementWith(t, ctx, managementModel{
			Cluster: clusterRefValue(t, "mgmt", "capi", inner),
		})
		got, d := refValue(ctx, data)
		if d.HasError() {
			t.Fatal(d)
		}
		ref, conn, d := readClusterRef(ctx, got)
		if d.HasError() {
			t.Fatal(d)
		}
		if ref.Name.ValueString() != "test" || ref.Namespace.ValueString() != "default" {
			t.Errorf("ref = %s/%s", ref.Namespace.ValueString(), ref.Name.ValueString())
		}
		if conn.Kubeconfig.ValueString() != twoContextKubeconfig {
			t.Error("the managing cluster's connection must be copied verbatim")
		}
	})

	selfManagedAt := func(phase string) *clusterResourceModel {
		data := baseModel(t, ctx)
		data.Management = selfManaged(t, ctx)
		crt, key := testClusterCA(t)
		secrets, d := providerSecretsToDynamic(ctx, map[string]string{
			"test-ca/tls.crt": crt,
			"test-ca/tls.key": key,
		})
		if d.HasError() {
			t.Fatal(d)
		}
		data.ProviderSecrets = secrets
		st := nullStatusModel()
		st.Phase = types.StringValue(phase)
		st.Endpoint = types.StringValue("https://10.0.0.1:6443")
		data.Status = mustObject(t, ctx, statusAttrTypes(), st)
		return data
	}

	t.Run("self-managed ready", func(t *testing.T) {
		got, d := refValue(ctx, selfManagedAt(string(capi.PhaseReady)))
		if d.HasError() {
			t.Fatal(d)
		}
		_, conn, d := readClusterRef(ctx, got)
		if d.HasError() {
			t.Fatal(d)
		}
		if conn.Endpoint.ValueString() != "https://10.0.0.1:6443" {
			t.Errorf("endpoint = %q", conn.Endpoint.ValueString())
		}
		secrets := map[string]string{}
		conn.Secrets.ElementsAs(ctx, &secrets, false)
		if secrets["test-ca/tls.crt"] == "" || secrets["test-ca/tls.key"] == "" {
			t.Errorf("secrets = %v, want the root CA pair", secrets)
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

func TestClusterResource_ImportState_ConnectionSuffix(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config")
	t.Setenv("KUBE_CONFIG_PATH", file)
	var received connectionModel
	prev := importedCluster
	importedCluster = func(_ context.Context, conn connectionModel, _, _ string) (*capi.ClusterInputs, bool, diag.Diagnostics) {
		received = conn
		return talosTopology(), false, nil
	}
	t.Cleanup(func() { importedCluster = prev })

	resp, st, _ := importViaServer(t, "tinkerbell/talos@admin@talos")
	for _, d := range resp.Diagnostics {
		if d.Severity == 1 { // error
			t.Fatalf("import: %s: %s", d.Summary, d.Detail)
		}
	}
	ctx := context.Background()
	var data clusterResourceModel
	if d := st.Get(ctx, &data); d.HasError() {
		t.Fatal(d)
	}
	if data.Name.ValueString() != "talos" || data.Namespace.ValueString() != "tinkerbell" {
		t.Errorf("imported %s/%s", data.Namespace.ValueString(), data.Name.ValueString())
	}
	mgmt, d := extractManagement(ctx, &data)
	if d.HasError() || mgmt == nil {
		t.Fatalf("management = %v (%v)", data.Management, d)
	}
	var k kubernetesConfigModel
	if d := mgmt.Kubernetes.As(ctx, &k, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if k.ConfigContext.ValueString() != "admin@talos" || k.ConfigPath.ValueString() != file {
		t.Errorf(
			"management.kubernetes = %s @ %s",
			k.ConfigPath.ValueString(),
			k.ConfigContext.ValueString(),
		)
	}
	var rk kubernetesConfigModel
	if d := received.Kubernetes.As(ctx, &rk, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if rk.ConfigContext.ValueString() != "admin@talos" {
		t.Errorf("importedCluster got context %q", rk.ConfigContext.ValueString())
	}
	if !strings.HasPrefix(k.ConfigPath.ValueString(), "/") {
		t.Error("config_path must be absolute")
	}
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

// Review #1: a cluster managed by a self-managed capi_cluster hands its
// dependents that cluster's connection, whose root secrets are keyed by the
// managing cluster's name; opening it as the dependent's cluster must work,
// and the ephemeral kubeconfig must read the dependent's Secret rather than
// derive the managing cluster's credential.
func TestRefValue_ManagedBySelfManagedCluster(t *testing.T) {
	ctx := context.Background()
	mgmt := baseModel(t, ctx)
	mgmt.Name = types.StringValue("kairos")
	mgmt.Management = selfManaged(t, ctx)
	crt, key := testClusterCA(t)
	secrets, d := providerSecretsToDynamic(ctx, map[string]string{
		"kairos-ca/tls.crt": crt,
		"kairos-ca/tls.key": key,
	})
	if d.HasError() {
		t.Fatal(d)
	}
	mgmt.ProviderSecrets = secrets
	st := nullStatusModel()
	st.Phase = types.StringValue(string(capi.PhaseReady))
	st.Endpoint = types.StringValue("https://10.0.0.1:6443")
	mgmt.Status = mustObject(t, ctx, statusAttrTypes(), st)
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
	ref, conn, d := readClusterRef(ctx, edgeRef)
	if d.HasError() {
		t.Fatal(d)
	}
	opened, cleanup, err := conn.open(ctx, ref.Name.ValueString(), time.Hour)
	if err != nil {
		t.Fatalf("a dependent of edge cannot reach kairos: %v", err)
	}
	defer cleanup()
	if got := currentServer(t, opened.KubeconfigPath); got != "https://10.0.0.1:6443" {
		t.Errorf("server = %q, want the managing cluster's endpoint", got)
	}
	if conn.derivesFor("edge") {
		t.Error(
			"edge's kubeconfig is its Secret on kairos, not a credential derived from kairos's CA",
		)
	}
	if _, kconn, _ := readClusterRef(ctx, mgmtRef); !kconn.derivesFor("kairos") {
		t.Error("a self-managed cluster's own kubeconfig is derived from its root secrets")
	}
}
