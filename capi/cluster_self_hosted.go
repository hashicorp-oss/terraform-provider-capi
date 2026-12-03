// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// The root credential of a cluster that manages itself without having been
// pivoted by this provider.
//
// A cluster imported through its own kubeconfig (`management.kubernetes`
// naming the cluster itself) is managed as an external one, and until now
// every operation, and every resource built from its `ref`, needed that
// kubeconfig file on the machine running Terraform. Once a Read finds that
// the cluster manages itself it captures the root credential its providers
// keep (the `<name>-talos` bundle or the `<name>-ca` key pair) into
// provider_secrets, as a pivot does, and from then on:
//
//   - capi_cluster reaches the cluster through a short-lived certificate
//     derived from it (externalConnection);
//   - `ref.connection` is the cluster's endpoint and those secrets
//     (refValue), so dependents need no kubeconfig either.
//
// The credential is stored only after a certificate derived from it reached
// the cluster and found it managing itself. A Read that cannot get in with
// it falls back to the configured connection and captures it again; a Read
// that finds the cluster managed from elsewhere drops it. An external
// cluster holds nothing else in provider_secrets, so a root credential
// there always means this.

// readRootSecretsAt reads a cluster's root credential through a management
// kubeconfig. A variable so tests run without a cluster.
var readRootSecretsAt = func(
	ctx context.Context,
	m *capi.Manager,
	kubeconfig, name, namespace string,
) (map[string]string, error) {
	return m.RootSecrets(ctx, kubeconfig, name, namespace)
}

// hostedConnection is the connection to a cluster that is not self-managed
// and holds a captured root credential: its endpoint and those secrets.
func hostedConnection(ctx context.Context, data *clusterResourceModel) (connectionModel, bool) {
	var none connectionModel
	if mgmt, _ := extractManagement(ctx, data); mgmt == nil || mgmt.SelfManaged.ValueBool() ||
		!mgmt.Cluster.IsNull() {
		return none, false
	}
	secrets, d := providerSecretsFromDynamic(ctx, data.ProviderSecrets)
	secrets = rootSecrets(secrets)
	status := extractStatus(ctx, data)
	if d.HasError() || len(secrets) == 0 || status == nil || status.Endpoint.ValueString() == "" {
		return none, false
	}
	m, d := types.MapValueFrom(ctx, types.StringType, secrets)
	if d.HasError() {
		return none, false
	}
	return connectionModel{
		Kubeconfig:     types.StringNull(),
		Kubernetes:     types.ObjectNull(kubernetesConfigAttrTypes()),
		Endpoint:       status.Endpoint,
		Secrets:        m,
		SecretsCluster: data.Name,
	}, true
}

// refreshRootCredential keeps provider_secrets of a cluster that is not
// self-managed in step with what a Read found: captured (and proven) when
// the cluster manages itself and none is held, dropped when it is managed
// from elsewhere, untouched when the check could not tell. kubeconfig is the
// connection the Read used. A capture that fails is logged and tried again
// by the next Read.
func (r *clusterResource) refreshRootCredential(
	ctx context.Context,
	data *clusterResourceModel,
	kubeconfig string,
	self, known bool,
) {
	if mgmt, _ := extractManagement(ctx, data); mgmt == nil || mgmt.SelfManaged.ValueBool() ||
		!known {
		return
	}
	_, held := hostedConnection(ctx, data)
	switch {
	case !self:
		if held {
			data.ProviderSecrets = types.DynamicNull()
		}
		return
	case held:
		return
	}
	name, namespace := data.Name.ValueString(), data.Namespace.ValueString()
	skip := func(why string, err error) {
		fields := map[string]any{"reason": why}
		if err != nil {
			fields["error"] = err.Error()
		}
		tflog.Warn(ctx, "Root credential of the cluster not captured", fields)
	}
	secrets, err := readRootSecretsAt(ctx, r.manager, kubeconfig, name, namespace)
	if err != nil {
		skip("reading it failed", err)
		return
	}
	if secrets = rootSecrets(secrets); len(secrets) == 0 {
		skip("the cluster's providers keep none", nil)
		return
	}
	value, d := providerSecretsToDynamic(ctx, secrets)
	if d.HasError() {
		skip("encoding it failed", diagsError("provider_secrets", d))
		return
	}
	candidate := *data
	candidate.ProviderSecrets = value
	hosted, ok := hostedConnection(ctx, &candidate)
	if !ok {
		skip("the cluster's endpoint is not known", nil)
		return
	}
	conn, cleanup, err := hosted.open(ctx, name, managesItselfTimeout)
	defer cleanup()
	if err != nil {
		skip("deriving a certificate from it failed", err)
		return
	}
	if proven, err := managesItselfAt(ctx, conn.KubeconfigPath, namespace, name); err != nil ||
		!proven {
		skip("a certificate derived from it did not reach the cluster", err)
		return
	}
	data.ProviderSecrets = value
}
