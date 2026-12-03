// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// externalConnection opens the existing management cluster `management`
// names: kubeconfig content, a kubernetes block, or another capi_cluster's
// ref. The cleanup is never nil.
func (r *clusterResource) externalConnection(
	ctx context.Context,
	data *clusterResourceModel,
) (*managementConnection, func(), error) {
	noop := func() {}
	mgmt, d := extractManagement(ctx, data)
	if d.HasError() {
		return nil, noop, diagsError("management", d)
	}
	if mgmt == nil {
		return nil, noop, fmt.Errorf(
			"no management connection recorded for cluster %s/%s",
			data.Namespace.ValueString(),
			data.Name.ValueString(),
		)
	}
	ttl := derivedCredentialTTL(ctx)
	if !mgmt.Cluster.IsNull() {
		ref, conn, d := readClusterRef(ctx, mgmt.Cluster)
		if d.HasError() {
			return nil, noop, diagsError("management.cluster", d)
		}
		return conn.open(ctx, ref.Name.ValueString(), ttl)
	}
	// A cluster that manages itself is reached through the root credential
	// captured from it (cluster_self_hosted.go), not through the kubeconfig
	// it was imported with.
	if hosted, ok := hostedConnection(ctx, data); ok {
		return hosted.open(ctx, data.Name.ValueString(), ttl)
	}
	conn, cleanup, err := connectionModel{
		Kubeconfig:     mgmt.Kubeconfig,
		Kubernetes:     mgmt.Kubernetes,
		Endpoint:       types.StringNull(),
		Secrets:        types.MapNull(types.StringType),
		SecretsCluster: types.StringNull(),
	}.open(ctx, data.Name.ValueString(), ttl)
	if errors.Is(err, errNoClusterConnection) {
		return nil, noop, fmt.Errorf(
			"no management connection recorded for cluster %s/%s",
			data.Namespace.ValueString(),
			data.Name.ValueString(),
		)
	}
	return conn, cleanup, err
}

// hasManagementConnection reports whether data records a connection to an
// existing management cluster.
func hasManagementConnection(ctx context.Context, data *clusterResourceModel) bool {
	mgmt, _ := extractManagement(ctx, data)
	return mgmt != nil &&
		(!mgmt.Kubeconfig.IsNull() || !mgmt.Kubernetes.IsNull() || !mgmt.Cluster.IsNull())
}

// refValue is the ref other resources build from: the cluster's identity
// and the connection to the cluster that manages it. External: the
// connection as configured (for management.cluster, that cluster's
// connection verbatim). Self-managed: the cluster's endpoint and root
// secrets once it has pivoted; null before. A cluster imported through its
// own kubeconfig that manages itself: its endpoint and the root secrets
// captured from it (hostedConnection). Null too when no connection is
// recorded (state upgraded from v5).
func refValue(ctx context.Context, data *clusterResourceModel) (types.Object, diag.Diagnostics) {
	null := types.ObjectNull(clusterRefAttrTypes())
	mgmt, diags := extractManagement(ctx, data)
	if diags.HasError() || mgmt == nil {
		return null, diags
	}
	var conn types.Object
	switch {
	case mgmt.SelfManaged.ValueBool():
		status := extractStatus(ctx, data)
		if !pivotComplete(status) || status == nil || status.Endpoint.ValueString() == "" {
			return null, diags
		}
		secrets, d := providerSecretsFromDynamic(ctx, data.ProviderSecrets)
		diags.Append(d...)
		secrets = rootSecrets(secrets)
		if len(secrets) == 0 {
			return null, diags
		}
		m, d := types.MapValueFrom(ctx, types.StringType, secrets)
		diags.Append(d...)
		conn, d = types.ObjectValue(connectionAttrTypes(), map[string]attr.Value{
			"kubeconfig":      types.StringNull(),
			"kubernetes":      types.ObjectNull(kubernetesConfigAttrTypes()),
			"endpoint":        status.Endpoint,
			"secrets":         m,
			"secrets_cluster": data.Name,
		})
		diags.Append(d...)
	case !mgmt.Cluster.IsNull():
		var ref clusterRefModel
		diags.Append(mgmt.Cluster.As(ctx, &ref, basetypes.ObjectAsOptions{})...)
		conn = ref.Connection
	case !mgmt.Kubeconfig.IsNull() || !mgmt.Kubernetes.IsNull():
		var d diag.Diagnostics
		if hosted, ok := hostedConnection(ctx, data); ok {
			conn, d = types.ObjectValueFrom(ctx, connectionAttrTypes(), hosted)
			diags.Append(d...)
			break
		}
		conn, d = types.ObjectValue(connectionAttrTypes(), map[string]attr.Value{
			"kubeconfig":      mgmt.Kubeconfig,
			"kubernetes":      mgmt.Kubernetes,
			"endpoint":        types.StringNull(),
			"secrets":         types.MapNull(types.StringType),
			"secrets_cluster": types.StringNull(),
		})
		diags.Append(d...)
	default:
		return null, diags
	}
	if diags.HasError() {
		return null, diags
	}
	ref, d := types.ObjectValue(clusterRefAttrTypes(), map[string]attr.Value{
		"name":       data.Name,
		"namespace":  data.Namespace,
		"connection": conn,
	})
	diags.Append(d...)
	return ref, diags
}

// setRef stores refValue in data.Ref.
func setRef(ctx context.Context, data *clusterResourceModel) diag.Diagnostics {
	ref, diags := refValue(ctx, data)
	data.Ref = ref
	return diags
}

// plannedRef is the ref a plan shows. It keeps the prior value when neither
// the cluster's identity nor its management connection changes, so
// resources built from the cluster see no change on an ordinary update;
// otherwise the identity stays known and only the connection is unknown,
// so a renamed cluster still replaces them.
func plannedRef(ctx context.Context, state, plan *clusterResourceModel) types.Object {
	if !state.Ref.IsNull() && !state.Ref.IsUnknown() &&
		plan.Name.Equal(state.Name) && plan.Namespace.Equal(state.Namespace) &&
		sameManagementConnection(ctx, state, plan) {
		return state.Ref
	}
	if plan.Name.IsUnknown() || plan.Namespace.IsUnknown() {
		return types.ObjectUnknown(clusterRefAttrTypes())
	}
	// A self-managed cluster without a ref has not finished: the apply may
	// stop short again and leave it null.
	if pm, _ := extractManagement(ctx, plan); state.Ref.IsNull() &&
		(pm == nil || pm.SelfManaged.IsUnknown() || pm.SelfManaged.ValueBool()) {
		return types.ObjectUnknown(clusterRefAttrTypes())
	}
	ref, d := types.ObjectValue(clusterRefAttrTypes(), map[string]attr.Value{
		"name":       plan.Name,
		"namespace":  plan.Namespace,
		"connection": types.ObjectUnknown(connectionAttrTypes()),
	})
	if d.HasError() {
		return types.ObjectUnknown(clusterRefAttrTypes())
	}
	return ref
}

// sameManagementConnection reports whether state and plan name the same
// management cluster the same way.
func sameManagementConnection(ctx context.Context, state, plan *clusterResourceModel) bool {
	s, _ := extractManagement(ctx, state)
	p, _ := extractManagement(ctx, plan)
	if s == nil || p == nil {
		return s == nil && p == nil
	}
	return s.SelfManaged.Equal(p.SelfManaged) &&
		s.Kubeconfig.Equal(p.Kubeconfig) &&
		s.Kubernetes.Equal(p.Kubernetes) &&
		s.Cluster.Equal(p.Cluster)
}

// previousManagementManifests is what the last run applied to the
// management cluster before the cluster objects: the state's inventory, as
// rendered once the cluster has pivoted when it has, and its
// manifests.management. Nil on create.
func previousManagementManifests(
	ctx context.Context,
	state *clusterResourceModel,
	pivoted bool,
) ([][]byte, diag.Diagnostics) {
	if state == nil {
		return nil, nil
	}
	opts, d := buildCreateOptions(ctx, state)
	var diags diag.Diagnostics
	if d.HasError() || opts == nil {
		// Not pruning is safer than failing the apply over the old state.
		diags.AddWarning(
			"Previous management manifests unavailable",
			"Nothing removed from manifests.management or inventory is deleted this run: "+
				previousStateProblem(d),
		)
		return nil, diags
	}
	var out [][]byte
	inventory, err := capi.InventoryManifest(*opts, pivoted)
	if err != nil {
		diags.AddError("Rendering the previous inventory", err.Error())
		return nil, diags
	}
	if inventory != nil {
		out = append(out, inventory)
	}
	return append(out, opts.ManagementManifests...), diags
}

// previousStateProblem explains why the previous state could not be read
// back: its diagnostics, else that nothing was recorded.
func previousStateProblem(d diag.Diagnostics) string {
	if text := diagsText(d); text != "" {
		return text + "."
	}
	return "the previous state renders nothing."
}
