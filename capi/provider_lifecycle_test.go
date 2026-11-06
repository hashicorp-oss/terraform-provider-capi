// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

func TestProviderChanges(t *testing.T) {
	ctx := context.Background()
	pinned := func(version string) providerModel {
		p := emptyProviderModel()
		p.Version = types.StringValue(version)
		return p
	}

	state := baseModel(t, ctx)
	state.Management = selfManagedWith(t, ctx, providersValue(t, ctx, map[string]types.Map{
		"infrastructure": mustProviderMap(
			t,
			ctx,
			map[string]providerModel{"tinkerbell": pinned("v0.7.9")},
		),
		"control_plane": mustProviderMap(
			t,
			ctx,
			map[string]providerModel{"talos": pinned("v0.7.1")},
		),
		"core": mustProviderMap(
			t,
			ctx,
			map[string]providerModel{"cluster-api": pinned("v1.13.0")},
		),
		"ipam": mustProviderMap(
			t,
			ctx,
			map[string]providerModel{"unifi": pinned("v0.4.1"), "in-cluster": emptyProviderModel()},
		),
		"addon": mustProviderMap(
			t,
			ctx,
			map[string]providerModel{"helm": emptyProviderModel()},
		),
	}), types.ObjectNull(managementBootstrapAttrTypes()))

	plan := baseModel(t, ctx)
	cp := pinned("v0.7.1")
	cp.ResourceConfig = types.StringValue("controlPlaneConfig: {}") // not a provider change
	helm := emptyProviderModel()
	fetch, _ := types.ObjectValueFrom(ctx, fetchConfigAttrTypes(), fetchConfigModel{
		Owner: types.StringValue(
			"me",
		),
		Repository: types.StringNull(),
		URL:        types.StringNull(),
		OCI:        types.StringNull(),
	})
	helm.FetchConfig = fetch // upgrade: same version, other source
	plan.Management = selfManagedWith(t, ctx, providersValue(t, ctx, map[string]types.Map{
		"infrastructure": mustProviderMap(
			t,
			ctx,
			map[string]providerModel{"tinkerbell": pinned("v0.8.0")},
		), // upgrade
		"control_plane": mustProviderMap(t, ctx, map[string]providerModel{"talos": cp}),
		// core unpinned: never removed
		"ipam": mustProviderMap(
			t,
			ctx,
			map[string]providerModel{"unifi": pinned("v0.4.1")},
		), // in-cluster removed
		"addon": mustProviderMap(
			t,
			ctx,
			map[string]providerModel{"helm": helm, "other": emptyProviderModel()},
		), // other added
	}), types.ObjectNull(managementBootstrapAttrTypes()))

	upgrade, removed, added, diags := providerChanges(ctx, state, plan)
	if diags.HasError() {
		t.Fatal(diags)
	}
	want := []capi.ProviderKey{
		{Type: capi.ProviderTypeInfrastructure, Name: "tinkerbell"},
		{Type: capi.ProviderTypeAddon, Name: "helm"},
	}
	if len(upgrade) != len(want) || upgrade[0] != want[0] || upgrade[1] != want[1] {
		t.Errorf("upgrade = %v, want %v", upgrade, want)
	}
	if keys := removed.Keys(); len(keys) != 1 ||
		keys[0] != (capi.ProviderKey{Type: capi.ProviderTypeIPAM, Name: "in-cluster"}) {
		t.Errorf("removed = %v (only ipam and addon entries are deleted)", keys)
	}
	if !added {
		t.Error("the new addon entry must be reported as added")
	}

	// No change at all.
	upgrade, removed, added, diags = providerChanges(ctx, state, state)
	if diags.HasError() || len(upgrade) != 0 || !removed.Empty() || added {
		t.Errorf("identical maps: %v %v %v %v", upgrade, removed.Keys(), added, diags)
	}
}

func TestParseImportID(t *testing.T) {
	cases := map[string][3]string{
		"prod":                              {"", "", "prod"},
		"capi-system/prod":                  {"", "capi-system", "prod"},
		"~/.kube/mgmt:capi-system/prod":     {"~/.kube/mgmt", "capi-system", "prod"},
		"/etc/kube/a:b.yaml:prod":           {"/etc/kube/a:b.yaml", "", "prod"},
		" /home/me/kubeconfig : ns / prod ": {"/home/me/kubeconfig", "ns", "prod"},
		"":                                  {"", "", ""},
		"/path/with/slashes/only:capi/":     {"/path/with/slashes/only", "capi", ""},
		"ns/":                               {"", "ns", ""},
	}
	for id, want := range cases {
		k, ns, name := parseImportID(id)
		if k != want[0] || ns != want[1] || name != want[2] {
			t.Errorf("%q → %q %q %q, want %v", id, k, ns, name, want)
		}
	}
}

func TestUpgradeInventoryAndAddonsJSON_AddsUninstall(t *testing.T) {
	raw := []byte(`{"name":"x","management":{"kubeconfig":null,"bootstrap":null,"addons":null}}`)
	var state map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if err := upgradeInventoryAndAddonsJSON(state); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(state["management"]), `"uninstall":false`) {
		t.Errorf("management.uninstall must default to false: %s", state["management"])
	}
}
