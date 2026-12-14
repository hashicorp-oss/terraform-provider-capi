// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// A refresh of capi_cluster stores intent only (design §6): the
// configuration, rewritten where the live Cluster disagrees with an input
// it carries (`kubernetes_version`, `network.endpoint`, `network.pods`,
// `network.services`, a configured `control_plane.replicas`), compared by
// content and projected onto what the configuration set. `network.nodes` is
// never read back: the seed is create-only (B2). What the controllers write
// (conditions, the describe tree, machine phases) is the data source's.

// refreshIntent rewrites, in m, each input the live Cluster disagrees with.
// Only a cluster whose create finished (phase ready) is the truth.
func refreshIntent(
	ctx context.Context,
	m *clusterResourceModel,
	live *capi.LiveInputs,
) diag.Diagnostics {
	var diags diag.Diagnostics
	if live == nil {
		return diags
	}
	if v := m.KubernetesVersion; live.KubernetesVersion != "" && !v.IsNull() &&
		!v.IsUnknown() && v.ValueString() != live.KubernetesVersion {
		m.KubernetesVersion = types.StringValue(live.KubernetesVersion)
	}
	if cp := objectAttrs(m.ControlPlane); cp != nil && live.ControlPlaneReplicas != nil {
		if r, ok := cp["replicas"].(types.Int64); ok && !r.IsNull() && !r.IsUnknown() &&
			r.ValueInt64() != *live.ControlPlaneReplicas {
			cp["replicas"] = types.Int64Value(*live.ControlPlaneReplicas)
			obj, d := types.ObjectValue(m.ControlPlane.AttributeTypes(ctx), cp)
			diags.Append(d...)
			m.ControlPlane = obj
		}
	}
	if n := objectAttrs(m.Network); n != nil {
		changed := false
		member := func(name string, live attr.Value) {
			configured := n[name]
			if configured == nil || configured.IsNull() || configured.IsUnknown() ||
				sameInput(configured, live) {
				return
			}
			n[name] = live
			changed = true
		}
		if ep := live.Network.ControlPlaneEndpoint; ep != nil {
			member("endpoint", types.ObjectValueMust(endpointAttrTypes(), map[string]attr.Value{
				"host": types.StringValue(ep.Host),
				"port": types.Int64Value(int64(ep.Port)),
			}))
		}
		member("pods", cidrList(live.Network.PodCIDRs))
		member("services", cidrList(live.Network.ServiceCIDRs))
		if changed {
			obj, d := types.ObjectValue(m.Network.AttributeTypes(ctx), n)
			diags.Append(d...)
			m.Network = obj
		}
	}
	return diags
}

// cidrList is a list of strings, empty for none.
func cidrList(in []string) types.List {
	values := make([]attr.Value, len(in))
	for i, s := range in {
		values[i] = types.StringValue(s)
	}
	return types.ListValueMust(types.StringType, values)
}
