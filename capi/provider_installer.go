// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// providerInstallerKind is providers.installer: InstallerOperator when it
// says "operator", InstallerClusterctl otherwise (unset, unknown, no
// providers block).
func providerInstallerKind(ctx context.Context, data *clusterV6Model) capi.InstallerKind {
	if data == nil {
		return capi.InstallerClusterctl
	}
	mgmt, _ := extractManagement(ctx, data)
	if mgmt == nil || mgmt.Providers.IsNull() || mgmt.Providers.IsUnknown() {
		return capi.InstallerClusterctl
	}
	var pv providersModel
	if d := mgmt.Providers.As(ctx, &pv, basetypes.ObjectAsOptions{}); d.HasError() {
		return capi.InstallerClusterctl
	}
	if pv.Installer.ValueString() == string(capi.InstallerOperator) {
		return capi.InstallerOperator
	}
	return capi.InstallerClusterctl
}

// installerChangeRefusal explains why an update may not switch
// providers.installer, "" when it may. Switching is free while the state
// lists no providers (an imported cluster, whose providers capi_cluster
// has not touched yet); once it lists some, they were installed by the
// other installer, and handing them over is not supported.
func installerChangeRefusal(ctx context.Context, state, plan *clusterV6Model) string {
	from, to := providerInstallerKind(ctx, state), providerInstallerKind(ctx, plan)
	if from == to {
		return ""
	}
	if listed, _ := listedProviders(ctx, state); len(listed) == 0 {
		return ""
	}
	return fmt.Sprintf(
		"providers.installer cannot change from %q to %q: the providers this cluster lists were installed by %s, "+
			"and handing them over to the other installer is not supported. Keep the installer, or replace the cluster.",
		from,
		to,
		from,
	)
}

// operatorPlanObjects are the Cluster API Operator objects an update in
// operator mode applies for the providers it adds or changes, for the
// plan's list of object changes: none in clusterctl mode, or when no
// provider is added or changed.
func operatorPlanObjects(
	ctx context.Context,
	state, plan *clusterV6Model,
) []unstructured.Unstructured {
	if providerInstallerKind(ctx, plan) != capi.InstallerOperator {
		return nil
	}
	set, d := extractProviderSet(ctx, plan)
	if d.HasError() {
		return nil
	}
	previous, _ := listedProviders(ctx, state)
	upgrade, _, _, d := providerChanges(ctx, state, plan)
	if d.HasError() {
		return nil
	}
	changed := map[string]bool{}
	for _, key := range upgrade {
		changed[providerKey(key.Type, key.Name)] = true
	}
	var out []unstructured.Unstructured
	for _, p := range set.All() {
		key := providerKey(p.Type, p.Name)
		if _, before := previous[key]; before && !changed[key] {
			continue
		}
		// owner/repository fetch configs resolve at apply time; the plan
		// lists what it can render without clusterctl's registry.
		objs, err := capi.OperatorObjects(p, "")
		if err != nil {
			continue
		}
		out = append(out, objs...)
	}
	return out
}
