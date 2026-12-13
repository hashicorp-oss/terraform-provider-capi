// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// nodePoolFieldManager is a pool's field manager: one per pool, so each
// owns exactly its class entry, its topology entry, its templates and its
// machines' objects.
func nodePoolFieldManager(name string) string {
	return capi.DefaultFieldManager + "/node-pool/" + name
}

// nodePoolInputs is everything a pool renders from.
type nodePoolInputs struct {
	Cluster, Namespace, Name string
	// Spec is the pool's worker class: Spec.Class is the class name.
	Spec      capi.PoolSpec
	Variables capi.PoolOverrides
	Templates capi.PoolTemplateOverrides
	// Machines are sorted by name; a BMC password is set only when it is
	// sent this apply.
	Machines []capi.StackMachine
	// Dropped are the machines the prior state has and the plan does not:
	// an update releases or deletes them.
	Dropped        []string
	Replicas       *int64
	AutoscalingMin *int64
	AutoscalingMax *int64
	Strategy       string
	MaxSurge       *int64
	MaxUnavailable *int64
}

// nodePoolInputsFrom reads a pool's inputs from its model. passwords are
// the BMC passwords to send this apply, by machine name.
func nodePoolInputsFrom(
	ctx context.Context,
	data *nodePoolResourceModel,
	passwords map[string]string,
) (nodePoolInputs, diag.Diagnostics) {
	var diags diag.Diagnostics
	in := nodePoolInputs{
		Cluster:   clusterRefName(ctx, data.Cluster),
		Namespace: clusterRefNamespace(ctx, data.Cluster),
		Name:      data.Name.ValueString(),
	}
	class := data.Class.ValueString()
	if class == "" {
		class = in.Name
	}
	in.Spec = capi.PoolSpec{
		Class:           class,
		Variant:         data.Variant.ValueString(),
		AllowDiscovered: data.AllowDiscovered.ValueBool(),
		HealthCheck:     capi.DefaultPoolHealthCheck(),
		Deletion:        capi.DefaultDeletion(),
	}
	diags.Append(readHealthCheck(ctx, data.HealthCheck, &in.Spec.HealthCheck)...)
	diags.Append(readDeletion(ctx, data.Deletion, &in.Spec.Deletion)...)
	diags.Append(readPoolTalos(ctx, data.Talos, &in.Variables)...)

	if !data.Overrides.IsNull() && !data.Overrides.IsUnknown() {
		overrides, d := dynamicToPatch(data.Overrides)
		diags.Append(d...)
		for k, v := range overrides {
			m, _ := v.(map[string]any)
			switch k {
			case "machine_template":
				in.Templates.Machine = m
			case "config_template":
				in.Templates.Config = m
			default:
				diags.AddAttributeError(
					path.Root("overrides").AtName(k),
					"Unknown override",
					fmt.Sprintf(
						"overrides.%s: only machine_template and config_template are overridden.",
						k,
					),
				)
			}
		}
	}

	if !data.Replicas.IsNull() {
		in.Replicas = new(data.Replicas.ValueInt64())
	}
	if !data.Autoscaling.IsNull() {
		var a autoscalingModel
		diags.Append(data.Autoscaling.As(ctx, &a, basetypes.ObjectAsOptions{})...)
		in.AutoscalingMin, in.AutoscalingMax = new(a.Min.ValueInt64()), new(a.Max.ValueInt64())
	}
	if !data.Rollout.IsNull() {
		var r rolloutModel
		diags.Append(data.Rollout.As(ctx, &r, basetypes.ObjectAsOptions{})...)
		in.Strategy = r.Strategy.ValueString()
		if !r.MaxSurge.IsNull() {
			in.MaxSurge = new(r.MaxSurge.ValueInt64())
		}
		if !r.MaxUnavailable.IsNull() {
			in.MaxUnavailable = new(r.MaxUnavailable.ValueInt64())
		}
	}

	machines, d := readStackMachines(ctx, data.Machines, "worker", in.Spec.Variant, passwords)
	diags.Append(d...)
	in.Machines = machines
	return in, diags
}

// readStackMachines reads a machines map into engine machines sorted by
// name, each with role and, unless it sets its own, variant.
func readStackMachines(
	ctx context.Context,
	machines types.Map,
	role, variant string,
	passwords map[string]string,
) ([]capi.StackMachine, diag.Diagnostics) {
	var diags diag.Diagnostics
	if machines.IsNull() || machines.IsUnknown() {
		return nil, diags
	}
	var models map[string]stackMachineModel
	diags.Append(machines.ElementsAs(ctx, &models, false)...)
	names := make([]string, 0, len(models))
	for name := range models {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]capi.StackMachine, 0, len(names))
	for _, name := range names {
		m := models[name]
		sm := capi.StackMachine{
			Name:       name,
			MAC:        m.MAC.ValueString(),
			IP:         m.IP.ValueString(),
			IPXEBinary: m.IPXEBinary.ValueString(),
			Disk:       m.Disk.ValueString(),
			Arch:       m.Arch.ValueString(),
			Variant:    m.Variant.ValueString(),
			Role:       role,
		}
		if sm.Variant == "" {
			sm.Variant = variant
		}
		if !m.BMC.IsNull() && !m.BMC.IsUnknown() {
			var b stackBMCModel
			diags.Append(m.BMC.As(ctx, &b, basetypes.ObjectAsOptions{})...)
			sm.BMC = &capi.StackBMC{
				Host:        b.Host.ValueString(),
				Port:        b.Port.ValueInt64(),
				Protocol:    b.Protocol.ValueString(),
				InsecureTLS: b.InsecureTLS.ValueBool(),
				BootMode:    b.BootMode.ValueString(),
				Username:    b.Username.ValueString(),
				Password:    passwords[name],
			}
		}
		out = append(out, sm)
	}
	return out, diags
}

// bmcPasswordsToSend are the write-only BMC passwords an apply sends: every
// machine's on create (prior is nil), and on update a machine's that is new
// or whose credentials_version changed. config holds the passwords; the
// plan and state never do.
func bmcPasswordsToSend(
	ctx context.Context,
	config types.Map,
	prior *types.Map,
) (map[string]string, diag.Diagnostics) {
	var diags diag.Diagnostics
	out := map[string]string{}
	if config.IsNull() || config.IsUnknown() {
		return out, diags
	}
	var configured map[string]stackMachineModel
	diags.Append(config.ElementsAs(ctx, &configured, false)...)
	var before map[string]stackMachineModel
	if prior != nil && !prior.IsNull() && !prior.IsUnknown() {
		diags.Append(prior.ElementsAs(ctx, &before, false)...)
	}
	for name, m := range configured {
		if m.BMC.IsNull() || m.BMC.IsUnknown() {
			continue
		}
		var b stackBMCModel
		diags.Append(m.BMC.As(ctx, &b, basetypes.ObjectAsOptions{})...)
		if b.PasswordWO.IsNull() || b.PasswordWO.IsUnknown() {
			continue
		}
		send := prior == nil
		if old, ok := before[name]; !ok {
			send = true
		} else if !send {
			var ob stackBMCModel
			if !old.BMC.IsNull() && !old.BMC.IsUnknown() {
				diags.Append(old.BMC.As(ctx, &ob, basetypes.ObjectAsOptions{})...)
			}
			send = old.BMC.IsNull() || !ob.CredentialsVersion.Equal(b.CredentialsVersion)
		}
		if send {
			out[name] = b.PasswordWO.ValueString()
		}
	}
	return out, diags
}

// readHealthCheck overrides the defaults in hc with what the model sets.
func readHealthCheck(ctx context.Context, obj types.Object, hc *capi.HealthCheck) diag.Diagnostics {
	var diags diag.Diagnostics
	if obj.IsNull() || obj.IsUnknown() {
		return diags
	}
	var m stackHealthCheckModel
	diags.Append(obj.As(ctx, &m, basetypes.ObjectAsOptions{})...)
	setDuration(&diags, m.NodeStartupTimeout, &hc.NodeStartupTimeout)
	setDuration(&diags, m.UnhealthyTimeout, &hc.UnhealthyTimeout)
	if !m.Remediation.IsNull() && !m.Remediation.IsUnknown() {
		var r stackRemediationModel
		diags.Append(m.Remediation.As(ctx, &r, basetypes.ObjectAsOptions{})...)
		if !r.Enabled.IsNull() {
			hc.Remediation.Enabled = r.Enabled.ValueBool()
		}
		if !r.MaxUnhealthy.IsNull() {
			hc.Remediation.MaxUnhealthy = new(r.MaxUnhealthy.ValueInt64())
		}
		if !r.MaxInFlight.IsNull() {
			hc.Remediation.MaxInFlight = new(r.MaxInFlight.ValueInt64())
		}
	}
	return diags
}

// readDeletion overrides the defaults in d with what the model sets.
func readDeletion(ctx context.Context, obj types.Object, d *capi.Deletion) diag.Diagnostics {
	var diags diag.Diagnostics
	if obj.IsNull() || obj.IsUnknown() {
		return diags
	}
	var m stackDeletionModel
	diags.Append(obj.As(ctx, &m, basetypes.ObjectAsOptions{})...)
	setDuration(&diags, m.DrainTimeout, &d.DrainTimeout)
	setDuration(&diags, m.VolumeDetachTimeout, &d.VolumeDetachTimeout)
	return diags
}

func setDuration(diags *diag.Diagnostics, v durationValue, out *time.Duration) {
	if v.IsNull() || v.IsUnknown() {
		return
	}
	d, err := time.ParseDuration(v.ValueString())
	if err != nil {
		diags.AddError("Invalid duration", err.Error())
		return
	}
	*out = d
}

// readPoolTalos reads a pool's Talos overrides.
func readPoolTalos(
	ctx context.Context,
	obj types.Object,
	out *capi.PoolOverrides,
) diag.Diagnostics {
	var diags diag.Diagnostics
	if obj.IsNull() || obj.IsUnknown() {
		return diags
	}
	var m poolTalosModel
	diags.Append(obj.As(ctx, &m, basetypes.ObjectAsOptions{})...)
	if !m.ConfigPatches.IsNull() && !m.ConfigPatches.IsUnknown() {
		diags.Append(m.ConfigPatches.ElementsAs(ctx, &out.ConfigPatches, false)...)
	}
	if !m.Image.IsNull() && !m.Image.IsUnknown() {
		img, d := readTalosImage(ctx, m.Image)
		diags.Append(d...)
		out.TalosImage = &img
	}
	return diags
}

// readTalosImage reads an Image Factory schematic.
func readTalosImage(ctx context.Context, obj types.Object) (capi.TalosImage, diag.Diagnostics) {
	var diags diag.Diagnostics
	var m talosImageModel
	diags.Append(obj.As(ctx, &m, basetypes.ObjectAsOptions{})...)
	img := capi.TalosImage{Bootloader: m.Bootloader.ValueString()}
	if !m.Extensions.IsNull() {
		diags.Append(m.Extensions.ElementsAs(ctx, &img.Extensions, false)...)
	}
	if !m.ExtraKernelArgs.IsNull() {
		diags.Append(m.ExtraKernelArgs.ElementsAs(ctx, &img.ExtraKernelArgs, false)...)
	}
	if !m.Overlay.IsNull() && !m.Overlay.IsUnknown() {
		var o talosOverlayModel
		diags.Append(m.Overlay.As(ctx, &o, basetypes.ObjectAsOptions{})...)
		img.Overlay = &capi.TalosOverlay{Name: o.Name.ValueString(), Image: o.Image.ValueString()}
	}
	return img, diags
}
