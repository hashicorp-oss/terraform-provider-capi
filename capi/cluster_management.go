// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// externalConnection opens the existing management cluster `management`
// names: kubeconfig content, a kubernetes block, or another capi_cluster's
// ref. The cleanup is never nil.
func (r *clusterResource) externalConnection(
	ctx context.Context,
	data *clusterV6Model,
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
		_, conn, cleanup, d := openRef(ctx, mgmt.Cluster)
		if d.HasError() {
			return nil, noop, diagsError("management.cluster", d)
		}
		return conn, cleanup, nil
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
func hasManagementConnection(ctx context.Context, data *clusterV6Model) bool {
	mgmt, _ := extractManagement(ctx, data)
	return mgmt != nil &&
		(!mgmt.Kubeconfig.IsNull() || !mgmt.Kubernetes.IsNull() || !mgmt.Cluster.IsNull())
}

// refValue is the ref other resources build from (design §7): the
// cluster's identity and the endpoint, CA certificate and scoped token of
// the cluster that holds its objects. Self-managed: its own endpoint and CA
// once it has pivoted (null before), and the token this apply created
// (data.Token) or the one the ref recorded, null until an apply creates it.
// Managed by another capi_cluster (management.cluster): that cluster's
// endpoint, CA and token, as its ref carries them. Null when nothing is
// recorded (a v6 external management connection).
func refValue(ctx context.Context, data *clusterV6Model) (types.Object, diag.Diagnostics) {
	null := types.ObjectNull(clusterRefAttrTypes())
	mgmt, diags := extractManagement(ctx, data)
	if diags.HasError() || mgmt == nil {
		return null, diags
	}
	var endpoint, ca, token types.String
	switch {
	case mgmt.SelfManaged.ValueBool():
		status := extractStatus(ctx, data)
		if !pivotComplete(status) || status == nil || status.Endpoint.ValueString() == "" {
			return null, diags
		}
		endpoint, ca = status.Endpoint, status.CACertificate
		token = recordedToken(ctx, data)
	case !mgmt.Cluster.IsNull() && !mgmt.Cluster.IsUnknown():
		var ref clusterRefModel
		diags.Append(mgmt.Cluster.As(ctx, &ref, basetypes.ObjectAsOptions{})...)
		endpoint, ca, token = ref.Endpoint, ref.CACertificate, ref.Token
	default:
		return null, diags
	}
	if diags.HasError() {
		return null, diags
	}
	ref, d := types.ObjectValue(clusterRefAttrTypes(), map[string]attr.Value{
		"name":           data.Name,
		"namespace":      data.Namespace,
		"endpoint":       endpoint,
		"ca_certificate": ca,
		"token":          token,
	})
	diags.Append(d...)
	return ref, diags
}

// recordedToken is the cluster's scoped token: the one this apply created,
// else the one its ref records, else null.
func recordedToken(ctx context.Context, data *clusterV6Model) types.String {
	if data.Token != "" {
		return types.StringValue(data.Token)
	}
	if data.Ref.IsNull() || data.Ref.IsUnknown() {
		return types.StringNull()
	}
	var ref clusterRefModel
	if d := data.Ref.As(ctx, &ref, basetypes.ObjectAsOptions{}); d.HasError() || !known(ref.Token) {
		return types.StringNull()
	}
	return ref.Token
}

// clusterTokenAt is the token the scoped token Secret of cluster holds on the
// cluster kubeconfig reaches, "" when the Secret is gone or empty: a
// variable so tests reach no cluster.
var clusterTokenAt = func(ctx context.Context, kubeconfig, namespace, cluster string) (string, error) {
	client, err := capi.NewObjectClient(
		&capi.Cluster{Name: cluster, KubeconfigPath: kubeconfig},
		capi.DefaultFieldManager,
	)
	if err != nil {
		return "", err
	}
	live, err := client.Get(
		ctx,
		schema.GroupVersionKind{Version: "v1", Kind: "Secret"},
		namespace,
		capi.TokenSecretName(cluster),
	)
	if errors.Is(err, capi.ErrObjectNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	encoded, _, _ := unstructured.NestedString(live.Object, "data", "token")
	token, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf(
			"token Secret %s: %w",
			capi.ObjectKey(namespace, capi.TokenSecretName(cluster)),
			err,
		)
	}
	return string(token), nil
}

// refreshRefToken sets the ref's token to the one the cluster's token Secret
// holds: null once the Secret is gone (revoked), so the next plan recreates
// it, and the live one when it was re-issued. A read that fails keeps the
// ref as it is.
func refreshRefToken(
	ctx context.Context,
	data *clusterV6Model,
	kubeconfig string,
) diag.Diagnostics {
	attrs := objectAttrs(data.Ref)
	if attrs == nil || kubeconfig == "" {
		return nil
	}
	live, err := clusterTokenAt(
		ctx,
		kubeconfig,
		data.Namespace.ValueString(),
		data.Name.ValueString(),
	)
	if err != nil {
		tflog.Warn(
			ctx,
			"The cluster's token Secret was not read",
			map[string]any{"error": err.Error()},
		)
		return nil
	}
	token := types.StringNull()
	if live != "" {
		token = types.StringValue(live)
	}
	if token.Equal(attrs["token"]) {
		return nil
	}
	next := map[string]attr.Value{}
	for k, v := range attrs {
		next[k] = v
	}
	next["token"] = token
	ref, diags := types.ObjectValue(clusterRefAttrTypes(), next)
	if !diags.HasError() {
		data.Ref = ref
	}
	return diags
}

// setRef stores refValue in data.Ref.
func setRef(ctx context.Context, data *clusterV6Model) diag.Diagnostics {
	ref, diags := refValue(ctx, data)
	data.Ref = ref
	return diags
}

// plannedRef is the ref a plan shows. It keeps the prior value when it
// carries a token and neither the cluster's identity, endpoint, CA nor its
// management connection changes, so resources built from the cluster see
// no change on an ordinary update. Otherwise what the plan knows stays
// known (B4): a ref without a token yet (the first apply after an import)
// plans only the token unknown, and a renamed cluster still replaces its
// dependents.
func plannedRef(ctx context.Context, state, plan *clusterV6Model) types.Object {
	unknown := types.ObjectUnknown(clusterRefAttrTypes())
	if plan.Name.IsUnknown() || plan.Namespace.IsUnknown() {
		return unknown
	}
	planned, d := refValue(ctx, &clusterV6Model{
		Name:            plan.Name,
		Namespace:       plan.Namespace,
		Management:      plan.Management,
		Status:          state.Status,
		ProviderSecrets: state.ProviderSecrets,
		Ref:             state.Ref,
	})
	if d.HasError() {
		return unknown
	}
	if pm, _ := extractManagement(ctx, plan); planned.IsNull() && pm != nil &&
		pm.Cluster.IsUnknown() {
		// The managing cluster is being created: its identity is known.
		planned, d = types.ObjectValue(clusterRefAttrTypes(), map[string]attr.Value{
			"name":           plan.Name,
			"namespace":      plan.Namespace,
			"endpoint":       types.StringNull(),
			"ca_certificate": types.StringNull(),
			"token":          types.StringNull(),
		})
		if d.HasError() {
			return unknown
		}
	}
	if planned.IsNull() {
		// A self-managed cluster without a ref has not finished: the apply
		// may stop short again and leave it null.
		if pm, _ := extractManagement(ctx, plan); state.Ref.IsNull() &&
			(pm == nil || pm.SelfManaged.IsUnknown() || pm.SelfManaged.ValueBool()) {
			return unknown
		}
		return planned
	}
	if planned.Equal(state.Ref) && sameManagementConnection(ctx, state, plan) &&
		!planned.Attributes()["token"].IsNull() {
		return state.Ref
	}
	// What the apply fills in (the token it creates, or the endpoint of a
	// manager still being created) is unknown; the rest stays known.
	attrs := planned.Attributes()
	for _, k := range []string{"endpoint", "ca_certificate", "token"} {
		if attrs[k].IsNull() {
			attrs[k] = types.StringUnknown()
		}
	}
	out, d := types.ObjectValue(clusterRefAttrTypes(), attrs)
	if d.HasError() {
		return unknown
	}
	return out
}

// sameManagementConnection reports whether state and plan name the same
// management cluster the same way.
func sameManagementConnection(ctx context.Context, state, plan *clusterV6Model) bool {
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
	state *clusterV6Model,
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
