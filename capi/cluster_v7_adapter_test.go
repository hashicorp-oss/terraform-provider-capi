// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// v7Model is the schema-7 model whose engine conversion (v6FromV7) is m,
// as far as schema 7 carries it: the tests that predate schema 7 build
// their clusters in the schema-6 shape and store them through this.
func v7Model(t *testing.T, ctx context.Context, m *clusterV6Model) *clusterResourceModel {
	t.Helper()
	out := nullClusterModel()
	out.ID, out.Name, out.Namespace = m.Id, m.Name, m.Namespace
	out.KubernetesVersion = m.KubernetesVersion
	out.Ref, out.ProviderSecrets = m.Ref, m.ProviderSecrets
	out.Manifests, out.DeletionProtection, out.Timeouts = m.Manifests, m.DeletionProtection, m.Timeouts
	if a := objectAttrs(m.Network); a != nil {
		cidrs := func(v attr.Value) types.List {
			if o, ok := v.(types.Object); ok {
				if l, ok := objectAttrs(o)["cidr_blocks"].(types.List); ok {
					return l
				}
			}
			return types.ListNull(types.StringType)
		}
		endpoint, ok := a["control_plane_endpoint"].(types.Object)
		if !ok {
			t.Fatalf("network.control_plane_endpoint is %T", a["control_plane_endpoint"])
		}
		out.Network = mustObject(t, ctx, clusterNetworkV7AttrTypes(), clusterNetworkV7Model{
			Endpoint: endpoint,
			Pods:     cidrs(a["pods"]),
			Services: cidrs(a["services"]),
			Nodes:    types.ObjectNull(nodeNetworkAttrTypes()),
		})
	}
	if infra, _ := extractInfrastructure(ctx, m); infra != nil {
		stack := stackModel{
			TinkerbellTalos: types.ObjectNull(tinkerbellTalosAttrTypes()),
			DockerKubeadm:   types.ObjectNull(map[string]attr.Type{}),
		}
		switch infra.Provider.ValueString() {
		case "tinkerbell":
			stack.TinkerbellTalos = mustObject(
				t,
				ctx,
				tinkerbellTalosAttrTypes(),
				tinkerbellTalosModel{
					Talos:      types.ObjectNull(stackTalosAttrTypes()),
					Tinkerbell: types.ObjectNull(stackTinkerbellAttrTypes()),
				},
			)
		default:
			stack.DockerKubeadm = types.ObjectValueMust(map[string]attr.Type{}, nil)
		}
		out.Stack = mustObject(t, ctx, stackAttrTypes(), stack)
	}
	if cp, _ := extractControlPlane(ctx, m); cp != nil {
		out.ControlPlane = mustObject(t, ctx, controlPlaneV7AttrTypes(), controlPlaneV7Model{
			Machines: types.MapNull(types.ObjectType{AttrTypes: stackMachineAttrTypes()}),
			Replicas: cp.Replicas,
			Rollout:  types.ObjectNull(controlPlaneRolloutAttrTypes()),
			HealthCheck: types.ObjectNull(
				stackHealthCheckAttrTypes(),
			),
			Deletion: types.ObjectNull(stackDeletionAttrTypes()),
		})
	}
	if mgmt, _ := extractManagement(ctx, m); mgmt != nil {
		out.Providers = mgmt.Providers
		if !mgmt.SelfManaged.ValueBool() {
			out.Management = mustObject(t, ctx, managementV7AttrTypes(), managementV7Model{
				Cluster: v7ManagementRef(t, ctx, mgmt),
			})
		}
		if bs, _ := extractManagementBootstrap(ctx, mgmt); bs != nil {
			out.Bootstrap = v7Bootstrap(t, ctx, bs)
		}
	}
	if st := extractStatus(ctx, m); st != nil {
		out.Phase, out.Endpoint, out.CACertificate = st.Phase, st.Endpoint, st.CACertificate
	}
	return &out
}

// v7ManagementRef is the management.cluster reference an external schema-6
// management block stands for.
func v7ManagementRef(t *testing.T, _ context.Context, mgmt *managementModel) types.Object {
	t.Helper()
	if !mgmt.Cluster.IsNull() {
		return mgmt.Cluster
	}
	return clusterRefValue(t, "management", "default", testClusterToken)
}

// v7Bootstrap is the bootstrap block a schema-6 management.bootstrap stands
// for: its coreos block with the machine it names.
func v7Bootstrap(t *testing.T, ctx context.Context, bs *managementBootstrapModel) types.Object {
	t.Helper()
	coreos := types.ObjectNull(bootstrapCoreOSAttrTypes())
	if c := objectAttrs(bs.CoreOS); c != nil {
		attrs := map[string]attr.Value{}
		for k, v := range c {
			attrs[k] = v
		}
		attrs["boot"] = bs.Boot
		attrs["machine"] = types.ObjectNull(namedStackMachineAttrTypes())
		if !bs.Machine.IsNull() {
			machine := map[string]attr.Value{}
			for k, typ := range namedStackMachineAttrTypes() {
				v, err := nullOf(ctx, typ)
				if err != nil {
					t.Fatal(err)
				}
				machine[k] = v
			}
			machine["name"] = bs.Machine
			attrs["machine"] = types.ObjectValueMust(namedStackMachineAttrTypes(), machine)
		}
		coreos = types.ObjectValueMust(bootstrapCoreOSAttrTypes(), attrs)
	}
	return mustObject(t, ctx, bootstrapV7AttrTypes(), bootstrapV7Model{
		OnFailure: bs.OnFailure,
		CoreOS:    coreos,
	})
}

// nullOf is the null value of typ.
func nullOf(ctx context.Context, typ attr.Type) (attr.Value, error) {
	return typ.ValueFromTerraform(ctx, tftypes.NewValue(typ.TerraformType(ctx), nil))
}

// v7State stores m (schema-6 shape) as a capi_cluster state.
func v7State(t *testing.T, ctx context.Context, m *clusterV6Model) tfsdk.State {
	t.Helper()
	s := currentSchema(t, ctx)
	st := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
	if d := st.Set(ctx, v7Model(t, ctx, m)); d.HasError() {
		t.Fatal(d)
	}
	return st
}

// v6Of reads a capi_cluster state back in the schema-6 shape.
func v6Of(
	t *testing.T,
	ctx context.Context,
	get func(context.Context, any) diag.Diagnostics,
) clusterV6Model {
	t.Helper()
	var m clusterResourceModel
	if d := get(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	v6, d := v6FromV7(ctx, &m)
	if d.HasError() {
		t.Fatal(d)
	}
	return *v6
}

// The adapter carries what schema 7 has of a cluster to the engine and
// back: identity, version, network, providers, management, bootstrap,
// status, and nothing schema 7 lacks.
func TestV6FromV7_RoundTrip(t *testing.T) {
	ctx := context.Background()
	m := storedExternalCluster(t)
	got, d := v6FromV7(ctx, v7Model(t, ctx, &m))
	if d.HasError() {
		t.Fatal(d)
	}
	for name, pair := range map[string][2]attr.Value{
		"name":               {got.Name, m.Name},
		"namespace":          {got.Namespace, m.Namespace},
		"kubernetes_version": {got.KubernetesVersion, m.KubernetesVersion},
		"id":                 {got.Id, m.Id},
		"ref":                {got.Ref, m.Ref},
		"network":            {got.Network, m.Network},
		"provider_secrets":   {got.ProviderSecrets, m.ProviderSecrets},
	} {
		if !sameInput(pair[0], pair[1]) {
			t.Errorf("%s: %v, want %v", name, pair[0], pair[1])
		}
	}
	if s, w := extractStatus(ctx, got), extractStatus(ctx, &m); s == nil ||
		!s.Phase.Equal(w.Phase) || !s.Endpoint.Equal(w.Endpoint) {
		t.Errorf("status %+v, want phase and endpoint of %+v", s, w)
	}
	mgmt, _ := extractManagement(ctx, got)
	if mgmt == nil || mgmt.SelfManaged.ValueBool() || mgmt.Cluster.IsNull() {
		t.Errorf(
			"management %+v: an external cluster reaches its manager through a reference",
			mgmt,
		)
	}
	if !got.Class.IsNull() || !got.Inventory.IsNull() || !got.LastOperation.IsNull() {
		t.Error("class, inventory and last_operation have no schema-7 counterpart")
	}
	if infra, _ := extractInfrastructure(ctx, got); infra == nil ||
		infra.Provider.ValueString() != "docker" {
		t.Errorf("infrastructure %+v, want the docker provider", infra)
	}

	self := selfManagedCluster(t, capi.PhaseReady, "")
	got, d = v6FromV7(ctx, v7Model(t, ctx, &self))
	if d.HasError() {
		t.Fatal(d)
	}
	if mgmt, _ := extractManagement(ctx, got); mgmt == nil || !mgmt.SelfManaged.ValueBool() {
		t.Errorf("no management: self-managed, got %+v", mgmt)
	}
}

// A docker_kubeadm cluster renders no CNI, so it never reports Available
// (proof S5): it waits for its first control plane. tinkerbell_talos waits
// for Available.
func TestV6FromV7_WaitFollowsTheStack(t *testing.T) {
	ctx := context.Background()
	m := storedExternalCluster(t)
	v7 := v7Model(t, ctx, &m)
	waits := func(v7 *clusterResourceModel) []string {
		t.Helper()
		got, d := v6FromV7(ctx, v7)
		if d.HasError() {
			t.Fatal(d)
		}
		var w waitModel
		if d := got.Wait.As(ctx, &w, basetypes.ObjectAsOptions{}); d.HasError() {
			t.Fatal(d)
		}
		var conds []string
		if d := w.Conditions.ElementsAs(ctx, &conds, false); d.HasError() {
			t.Fatal(d)
		}
		return conds
	}
	if got := waits(v7); len(got) != 1 || got[0] != "ControlPlaneInitialized" {
		t.Errorf("docker_kubeadm waits for %v, want [ControlPlaneInitialized]", got)
	}
	v7.Stack = mustObject(t, ctx, stackAttrTypes(), stackModel{
		TinkerbellTalos: mustObject(t, ctx, tinkerbellTalosAttrTypes(), tinkerbellTalosModel{
			Talos:      types.ObjectNull(stackTalosAttrTypes()),
			Tinkerbell: types.ObjectNull(stackTinkerbellAttrTypes()),
		}),
		DockerKubeadm: types.ObjectNull(map[string]attr.Type{}),
	})
	if got := waits(v7); len(got) != 1 || got[0] != defaultWaitCondition {
		t.Errorf("tinkerbell_talos waits for %v, want [%s]", got, defaultWaitCondition)
	}
}

// A v7 cluster has no class block: its stack's ClusterClass carries the
// cluster's name, which a destroy deletes with the templates.
func TestGeneratedClassName_StackClassIsTheClusters(t *testing.T) {
	ctx := context.Background()
	data := baseModel(t, ctx)
	data.Name = types.StringValue("dev")
	data.Class = types.ObjectNull(classAttrTypes())
	if got := generatedClassName(ctx, data); got != "dev" {
		t.Errorf("generatedClassName = %q, want the cluster's name", got)
	}
}
