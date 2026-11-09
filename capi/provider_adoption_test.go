// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// fakeInstaller records the clusterctl calls the provider resource makes.

type fakeInstaller struct {
	installedCalls              int
	inits, upgrades, uninstalls []capi.ProviderSet
	initOpts                    []capi.InitOptions
	installed                   []capi.InstalledProvider
}

func (f *fakeInstaller) Init(_ context.Context, _ *capi.Cluster, opts capi.InitOptions) error {
	f.inits = append(f.inits, opts.Providers)
	f.initOpts = append(f.initOpts, opts)
	for _, ps := range opts.Providers {
		for _, p := range ps {
			f.installed = append(
				f.installed,
				capi.InstalledProvider{
					Name:      p.Name,
					Type:      p.Type,
					Version:   orDefault(p.Version, "v9.9.9"),
					Namespace: p.Name + "-system",
				},
			)
		}
	}
	return nil
}

func (f *fakeInstaller) Upgrade(
	_ context.Context,
	_ *capi.Cluster,
	opts capi.UpgradeOptions,
) error {
	f.upgrades = append(f.upgrades, opts.Providers)
	for i := range f.installed {
		for _, ps := range opts.Providers {
			for _, p := range ps {
				if f.installed[i].Name == p.Name && f.installed[i].Type == p.Type &&
					p.Version != "" {
					f.installed[i].Version = p.Version
				}
			}
		}
	}
	return nil
}

func (f *fakeInstaller) Uninstall(
	_ context.Context,
	_ *capi.Cluster,
	opts capi.UninstallOptions,
) error {
	f.uninstalls = append(f.uninstalls, opts.Providers)
	var keep []capi.InstalledProvider
	for _, inst := range f.installed {
		removed := false
		for _, p := range opts.Providers[inst.Type] {
			if p.Name == inst.Name {
				removed = true
			}
		}
		if !removed {
			keep = append(keep, inst)
		}
	}
	f.installed = keep
	return nil
}

func (f *fakeInstaller) Installed(
	context.Context,
	*capi.Cluster,
) ([]capi.InstalledProvider, error) {
	f.installedCalls++
	return f.installed, nil
}

// externalWith is an externally managed cluster (kubeconfig content) whose
// management.providers lists the given addon/ipam/infrastructure entries.
func externalWith(
	t *testing.T,
	ctx context.Context,
	uninstall bool,
	entries map[string]map[string]providerModel,
) *clusterResourceModel {
	t.Helper()
	data := baseModel(t, ctx)
	m := managementModel{
		Kubeconfig: types.StringValue(twoContextKubeconfig),
		Uninstall:  types.BoolValue(uninstall),
	}
	if len(entries) > 0 {
		maps := map[string]types.Map{}
		for typ, e := range entries {
			maps[typ] = mustProviderMap(t, ctx, e)
		}
		m.Providers = providersValue(t, ctx, maps)
	}
	data.Management = managementWith(t, ctx, m)
	return data
}

func versioned(v string) providerModel {
	p := nullProviderModel()
	p.Version = types.StringValue(v)
	return p
}

func TestExternalProviderPlan(t *testing.T) {
	ctx := context.Background()
	helm := map[string]providerModel{"helm": versioned("v0.6.0")}
	cases := map[string]struct {
		state, plan *clusterResourceModel
		skip        bool
		upgrade     []string
		warning     string
	}{
		"no providers": {nil, externalWith(t, ctx, false, nil), true, nil, ""},
		"create": {
			nil,
			externalWith(t, ctx, false, map[string]map[string]providerModel{"addon": helm}),
			false,
			nil,
			"",
		},
		"unchanged": {
			externalWith(t, ctx, false, map[string]map[string]providerModel{"addon": helm}),
			externalWith(t, ctx, false, map[string]map[string]providerModel{"addon": helm}),
			true, nil, "",
		},
		"new version": {
			externalWith(t, ctx, false, map[string]map[string]providerModel{"addon": helm}),
			externalWith(
				t,
				ctx,
				false,
				map[string]map[string]providerModel{"addon": {"helm": versioned("v0.7.0")}},
			),
			false,
			[]string{"addon/helm"},
			"",
		},
		"removed": {
			externalWith(t, ctx, false, map[string]map[string]providerModel{
				"addon": helm,
				"ipam":  {"in-cluster": nullProviderModel()},
			}),
			externalWith(t, ctx, false, map[string]map[string]providerModel{"addon": helm}),
			true, nil, "Provider ipam/in-cluster left installed",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			skip, upgrade, warnings, d := externalProviderPlan(ctx, tc.state, tc.plan)
			if d.HasError() {
				t.Fatal(d)
			}
			if skip != tc.skip {
				t.Errorf("skipInit = %v, want %v", skip, tc.skip)
			}
			var got []string
			for _, k := range upgrade {
				got = append(got, string(k.Type)+"/"+k.Name)
			}
			if strings.Join(got, ",") != strings.Join(tc.upgrade, ",") {
				t.Errorf("upgrade = %v, want %v", got, tc.upgrade)
			}
			joined := strings.Join(warnings, "\n")
			if tc.warning == "" && joined != "" || !strings.Contains(joined, tc.warning) {
				t.Errorf("warnings = %q, want %q", joined, tc.warning)
			}
		})
	}
}

func TestClusterResource_ExternalAdoptsInstalled(t *testing.T) {
	ctx := context.Background()
	fake := &fakeInstaller{installed: []capi.InstalledProvider{
		{Name: "tinkerbell", Type: capi.ProviderTypeInfrastructure, Version: "v0.7.9"},
	}}
	r := &clusterResource{installer: fake}
	plan := externalWith(t, ctx, false, map[string]map[string]providerModel{
		"infrastructure": {"tinkerbell": nullProviderModel()},
		"addon":          {"helm": nullProviderModel()},
	})
	priv := fakePrivate{}
	if d := r.adoptProviders(ctx, plan, nil, priv); d.HasError() {
		t.Fatal(d)
	}
	adopted, d := loadAdoptedProviders(ctx, priv)
	if d.HasError() {
		t.Fatal(d)
	}
	if len(adopted) != 1 || !adopted["infrastructure/tinkerbell"] {
		t.Errorf("adopted = %v, want infrastructure/tinkerbell only", adopted)
	}
}

func TestClusterResource_ExternalUninstallSkipsAdopted(t *testing.T) {
	ctx := context.Background()
	entries := map[string]map[string]providerModel{
		"infrastructure": {"tinkerbell": nullProviderModel()},
		"addon":          {"helm": nullProviderModel()},
	}
	adopted := map[string]bool{"infrastructure/tinkerbell": true}

	set, d := uninstallSet(ctx, externalWith(t, ctx, true, entries), adopted)
	if d.HasError() {
		t.Fatal(d)
	}
	if len(set.All()) != 1 || set[capi.ProviderTypeAddon][0].Name != "helm" {
		t.Errorf("uninstall set = %v, want addon/helm only", set)
	}

	set, _ = uninstallSet(ctx, externalWith(t, ctx, false, entries), adopted)
	if len(set.All()) != 0 {
		t.Errorf("without uninstall nothing is removed: %v", set)
	}
}

// Review Focus 5: an external management cluster without providers (talos:
// CAPI Operator, no clusterctl inventory) is never asked about providers.
func TestClusterResource_ExternalWithoutProviders_NeverTouchesInventory(t *testing.T) {
	ctx := context.Background()
	fake := &fakeInstaller{}
	r := &clusterResource{installer: fake}
	data := externalWith(t, ctx, true, nil)

	if d := r.adoptProviders(ctx, data, nil, fakePrivate{}); d.HasError() {
		t.Fatal(d)
	}
	if d := r.adoptProviders(ctx, data, data, fakePrivate{}); d.HasError() {
		t.Fatal(d)
	}
	if skip, _, _, _ := externalProviderPlan(ctx, data, data); !skip {
		t.Error("no providers must skip init")
	}
	if set, _ := uninstallSet(ctx, data, nil); len(set.All()) != 0 {
		t.Errorf("uninstall set = %v", set)
	}
	if fake.installedCalls != 0 || len(fake.inits)+len(fake.upgrades)+len(fake.uninstalls) != 0 {
		t.Errorf("installer touched: installed %d, inits %d, upgrades %d, uninstalls %d",
			fake.installedCalls, len(fake.inits), len(fake.upgrades), len(fake.uninstalls))
	}
}

// A structural provider-map change replaces a self-managed cluster (its
// providers are its own), never one on an existing management cluster.
func TestProviderMapRequiresReplace_ExternalInPlace(t *testing.T) {
	ctx := context.Background()
	s := currentSchema(t, ctx)
	tink := map[string]providerModel{"tinkerbell": nullProviderModel()}
	docker := map[string]providerModel{"docker": nullProviderModel()}
	run := func(data *clusterResourceModel) bool {
		t.Helper()
		st := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
		if d := st.Set(ctx, data); d.HasError() {
			t.Fatal(d)
		}
		req := planmodifier.MapRequest{
			Path:       path.Root("management").AtName("providers").AtName("infrastructure"),
			Plan:       tfsdk.Plan{Schema: s, Raw: st.Raw},
			State:      tfsdk.State{Schema: s, Raw: st.Raw},
			StateValue: mustProviderMap(t, ctx, tink),
			PlanValue:  mustProviderMap(t, ctx, docker),
		}
		resp := &planmodifier.MapResponse{PlanValue: req.PlanValue}
		providerMapRequiresReplace().PlanModifyMap(ctx, req, resp)
		return resp.RequiresReplace
	}
	if run(
		externalWith(t, ctx, false, map[string]map[string]providerModel{"infrastructure": docker}),
	) {
		t.Error("an external cluster's provider listing changes in place")
	}
	self := baseModel(t, ctx)
	self.Management = selfManagedWith(
		t,
		ctx,
		providersValue(
			t,
			ctx,
			map[string]types.Map{"infrastructure": mustProviderMap(t, ctx, docker)},
		),
		types.ObjectNull(managementBootstrapAttrTypes()),
	)
	if !run(self) {
		t.Error("a self-managed cluster's infrastructure change replaces it")
	}
}
