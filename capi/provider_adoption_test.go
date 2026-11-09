// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// fakeInstaller records the clusterctl calls the provider resource makes.

type fakeInstaller struct {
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
	return f.installed, nil
}
