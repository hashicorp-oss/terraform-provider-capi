// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/addons"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/bmc"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/coreos"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/kairos"
)

// managerFor returns the resource's default manager (kind bootstrap clusters),
// or one wired with the live-node bootstrapper management.bootstrap.type
// names: "coreos" or "kairos".
func (r *clusterResource) managerFor(
	ctx context.Context,
	data *clusterResourceModel,
) (*capi.Manager, diag.Diagnostics) {
	logger := newEngineLogger()
	var bootstrapper capi.Bootstrapper
	var diags diag.Diagnostics
	switch bootstrapType(ctx, data) {
	case bootstrapTypeKairos:
		cfg, d := buildKairosBootstrapConfig(ctx, data)
		diags.Append(d...)
		if diags.HasError() || cfg == nil {
			return r.manager, diags
		}
		bootstrapper = kairos.New(*cfg, kairos.WithLogger(logger))
	case bootstrapTypeCoreOS:
		cfg, d := buildCoreOSBootstrapConfig(ctx, data)
		diags.Append(d...)
		if diags.HasError() || cfg == nil {
			return r.manager, diags
		}
		bootstrapper = coreos.New(*cfg, coreos.WithLogger(logger))
	default:
		if image := kindNodeImage(ctx, data); image != "" {
			return capi.NewManager(
				capi.WithLogger(logger),
				capi.WithBootstrapper(capi.NewKindBootstrapperWithNodeImage(image)),
				capi.WithAddonInstaller(addons.NewInstaller(logger)),
			), nil
		}
		return r.manager, nil
	}
	return capi.NewManager(
		capi.WithLogger(logger),
		capi.WithBootstrapper(bootstrapper),
		capi.WithAddonInstaller(addons.NewInstaller(logger)),
	), diags
}

// bootConfigFromModel converts management.bootstrap.boot; zero fields keep
// the bootstrapper's defaults.
func bootConfigFromModel(
	ctx context.Context,
	bs *managementBootstrapModel,
) (bmc.BootConfig, diag.Diagnostics) {
	var cfg bmc.BootConfig
	boot, diags := extractBoot(ctx, bs)
	if boot == nil {
		return cfg, diags
	}
	cfg.Method = bmc.BootMethod(boot.Method.ValueString())
	if s := boot.Timeout.ValueString(); s != "" {
		if dur, err := time.ParseDuration(s); err == nil {
			cfg.Timeout = dur
		}
	}
	if !boot.Attempts.IsNull() && !boot.Attempts.IsUnknown() {
		cfg.Attempts = int(boot.Attempts.ValueInt64())
	}
	if d := boot.Device.ValueString(); d != "" {
		cfg.Device = bmc.BootDevice(d)
	}
	return cfg, diags
}

// buildKairosBootstrapConfig assembles the Kairos bootstrapper configuration
// from management.bootstrap and the referenced inventory machine. It returns
// nil when the bootstrap type is not "kairos". Field validity is checked by
// validateManagementBootstrap, which runs first.
func buildKairosBootstrapConfig(
	ctx context.Context,
	data *clusterResourceModel,
) (*kairos.Config, diag.Diagnostics) {
	const summary = "Invalid bootstrap configuration"
	var diags diag.Diagnostics

	mgmt, d := extractManagement(ctx, data)
	diags.Append(d...)
	bs, d := extractManagementBootstrap(ctx, mgmt)
	diags.Append(d...)
	if bs == nil || bs.Type.IsNull() || bs.Type.IsUnknown() || bs.Type.ValueString() != "kairos" {
		return nil, diags
	}

	m, d := findInventoryMachine(ctx, data, bs.Machine.ValueString())
	diags.Append(d...)
	if m == nil {
		diags.AddError(
			summary,
			fmt.Sprintf(
				"management.bootstrap.machine %q not found in inventory.",
				bs.Machine.ValueString(),
			),
		)
		return nil, diags
	}
	var network networkModel
	var controller bmcModel
	lenient := basetypes.ObjectAsOptions{UnhandledNullAsEmpty: true, UnhandledUnknownAsEmpty: true}
	diags.Append(m.Network.As(ctx, &network, lenient)...)
	diags.Append(m.BMC.As(ctx, &controller, lenient)...)

	k, d := extractKairos(ctx, bs)
	diags.Append(d...)
	if k == nil {
		diags.AddError(summary, "management.bootstrap.kairos is required when type = \"kairos\".")
		return nil, diags
	}
	s, d := extractKairosSSH(ctx, k)
	diags.Append(d...)
	if s == nil {
		diags.AddError(summary, "management.bootstrap.kairos.ssh is required.")
		return nil, diags
	}
	if diags.HasError() {
		return nil, diags
	}

	cfg := &kairos.Config{
		Machine: kairos.Machine{
			Hostname: m.Hostname.ValueString(),
			Address:  network.IPAddress.ValueString(),
			BMC: bmc.Credentials{
				Address:  controller.Address.ValueString(),
				Username: controller.Username.ValueString(),
				Password: controller.Password.ValueString(),
			},
		},
		ISO: k.ISO.ValueString(),
		SSH: kairos.SSHConfig{
			User:       s.User.ValueString(),
			Port:       int(s.Port.ValueInt64()),
			PrivateKey: s.PrivateKey.ValueString(),
			HostKey:    s.HostKey.ValueString(),
		},
	}
	if a := k.Address.ValueString(); a != "" {
		cfg.Machine.Address = a
	}
	cfg.Boot, d = bootConfigFromModel(ctx, bs)
	diags.Append(d...)

	ad, d := extractBootstrapAddons(ctx, bs)
	diags.Append(d...)
	cfg.Addons, d = addonSetFromModel(ctx, ad)
	diags.Append(d...)
	return cfg, diags
}
