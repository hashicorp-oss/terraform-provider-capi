// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// Where a capi_cluster reaches its objects: the management cluster named in
// the configuration, the bootstrap cluster while a self-managed create is
// under way, or the cluster itself once it manages itself.

// managementKubeconfig is where the cluster's objects live: the management
// cluster `management` names, the bootstrap cluster while a self-managed
// create is under way, or the cluster itself once it manages itself, reached
// through a credential derived from provider_secrets. The cleanup, when set,
// removes the derived kubeconfig file.
func (r *clusterResource) managementKubeconfig(
	ctx context.Context,
	data *clusterResourceModel,
	cp *capi.Checkpoint,
) (string, func(), error) {
	mgmt, _ := extractManagement(ctx, data)
	if mgmt == nil || !mgmt.SelfManaged.ValueBool() {
		conn, cleanup, err := r.externalConnection(ctx, data)
		if err != nil {
			return "", nil, err
		}
		return conn.KubeconfigPath, cleanup, nil
	}
	status := extractStatus(ctx, data)
	if !onItself(status, cp) {
		bootstrapName := bootstrapNameFrom(status, cp)
		if bootstrapName == "" || liveNode(bootstrapType(ctx, data)) {
			return "", nil, fmt.Errorf(
				"cluster %s has not pivoted yet (phase %s); its objects are on the bootstrap cluster",
				data.Name.ValueString(),
				status.Phase.ValueString(),
			)
		}
		if err := foreignKind(
			cp.Bootstrap,
			fmt.Sprintf("The unfinished create of cluster %s", data.Name.ValueString()),
		); err != nil {
			return "", nil, err
		}
		// Exported by the bootstrapper now: the file a create wrote may be
		// gone with the temp directory while the kind cluster is not.
		kubeconfig, err := r.manager.BootstrapKubeconfig(ctx, bootstrapName)
		if err != nil {
			return "", nil, err
		}
		return kubeconfig, nil, nil
	}
	return r.selfKubeconfig(ctx, data, cp)
}

// selfKubeconfig reaches a cluster that manages itself: through a kubeconfig
// derived from provider_secrets, or else through the one the move recorded
// in the checkpoint (until the root credential is captured, and for clusters
// whose providers keep none).
func (r *clusterResource) selfKubeconfig(
	ctx context.Context,
	data *clusterResourceModel,
	cp *capi.Checkpoint,
) (string, func(), error) {
	secrets, d := providerSecretsFromDynamic(ctx, data.ProviderSecrets)
	secrets = rootSecrets(secrets)
	if (d.HasError() || len(secrets) == 0) && cp != nil && cp.WorkloadKubeconfig != "" {
		dir, err := os.MkdirTemp("", "capi-tf-"+data.Name.ValueString()+"-")
		if err != nil {
			return "", nil, err
		}
		p := filepath.Join(dir, "kubeconfig")
		if err := os.WriteFile(p, []byte(cp.WorkloadKubeconfig), 0o600); err != nil {
			_ = os.RemoveAll(dir)
			return "", nil, err
		}
		return p, func() { _ = os.RemoveAll(dir) }, nil
	}
	return r.derivedKubeconfig(ctx, data)
}

// derivedKubeconfig writes a short-lived admin kubeconfig for a self-managed
// cluster from provider_secrets and status.endpoint.
func (r *clusterResource) derivedKubeconfig(
	ctx context.Context,
	data *clusterResourceModel,
) (string, func(), error) {
	secrets, d := providerSecretsFromDynamic(ctx, data.ProviderSecrets)
	secrets = rootSecrets(secrets)
	if d.HasError() || len(secrets) == 0 {
		return "", nil, fmt.Errorf(
			"cluster %s manages itself but provider_secrets holds no root credential; import it through its kubeconfig with an `@<context>` import ID",
			data.Name.ValueString(),
		)
	}
	status := extractStatus(ctx, data)
	endpoint := ""
	if status != nil && !status.Endpoint.IsNull() {
		endpoint = status.Endpoint.ValueString()
	}
	if endpoint == "" {
		return "", nil, fmt.Errorf(
			"cluster %s manages itself but status.endpoint is unknown",
			data.Name.ValueString(),
		)
	}
	root, err := capi.ParseRootSecrets(data.Name.ValueString(), secrets)
	if err != nil {
		return "", nil, err
	}
	raw, err := capi.DeriveKubeconfig(
		root,
		endpoint,
		data.Name.ValueString(),
		derivedCredentialTTL(ctx),
		time.Now(),
	)
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", "capi-tf-"+data.Name.ValueString()+"-")
	if err != nil {
		return "", nil, err
	}
	p := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	return p, func() { _ = os.RemoveAll(dir) }, nil
}
