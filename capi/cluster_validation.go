// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"sigs.k8s.io/yaml"
)

// Plan-time rules for capi_cluster: ValidateConfig and what it checks.

// ValidateConfig refuses the combinations the schema cannot express.
func (r *clusterResource) ValidateConfig(
	ctx context.Context,
	req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse,
) {
	var data clusterResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateClusterShape(ctx, &data, &resp.Diagnostics)
	mgmt, d := extractManagement(ctx, &data)
	resp.Diagnostics.Append(d...)
	validateManagementConnection(&data, mgmt, &resp.Diagnostics)
	validateCoreOSConfig(ctx, mgmt, &resp.Diagnostics)
	if mgmt != nil && !mgmt.Bootstrap.IsNull() && !mgmt.SelfManaged.IsUnknown() &&
		!mgmt.SelfManaged.ValueBool() {
		resp.Diagnostics.AddAttributeError(
			path.Root("management").AtName("bootstrap"),
			"Invalid cluster configuration",
			"management.bootstrap needs management.self_managed = true: a bootstrap cluster only exists to pivot from.",
		)
	}
}

// validateClusterShape checks the combinations of infrastructure,
// control_plane, class and variables the schema cannot express.
func validateClusterShape(
	ctx context.Context,
	data *clusterResourceModel,
	diags *diag.Diagnostics,
) {
	invalid := func(p path.Path, msg string) {
		diags.AddAttributeError(p, "Invalid cluster configuration", msg)
	}
	hasClass := !data.Class.IsNull() && !data.Class.IsUnknown()
	if data.Class.IsNull() && !data.Variables.IsNull() {
		invalid(path.Root("variables"), "variables sets spec.topology.variables and needs class.")
	}
	if !data.Class.IsUnknown() && data.Infrastructure.IsNull() {
		invalid(
			path.Root("infrastructure"),
			"infrastructure is required: it names the infrastructure provider (and, with a class, the ClusterTemplate's spec).",
		)
	}
	if hasClass && data.KubernetesVersion.IsNull() {
		invalid(
			path.Root("kubernetes_version"),
			"kubernetes_version is required with a class (Cluster.spec.topology.version).",
		)
	}
	if hasClass {
		var m classModel
		diags.Append(data.Class.As(ctx, &m, basetypes.ObjectAsOptions{})...)
		if !m.Workers.IsUnknown() {
			_, d := classWorkers(m.Workers)
			diags.Append(d...)
		}
	}
	cp, d := extractControlPlane(ctx, data)
	diags.Append(d...)
	if cp == nil {
		if !data.Class.IsUnknown() && !data.ControlPlane.IsUnknown() {
			invalid(path.Root("control_plane"), "control_plane is required.")
		}
		return
	}
	if cp.Provider.IsNull() && !cp.Provider.IsUnknown() {
		invalid(
			path.Root("control_plane").AtName("provider"),
			"control_plane.provider is required.",
		)
	}
	if hasClass {
		if !cp.Infrastructure.IsNull() {
			invalid(
				path.Root("control_plane").AtName("infrastructure"),
				"control_plane.infrastructure (a template ref) is for direct mode; with a class the control plane's machine template comes from control_plane.machine_spec.",
			)
		}
		if cp.MachineSpec.IsNull() && !cp.MachineSpec.IsUnknown() {
			invalid(
				path.Root("control_plane").AtName("machine_spec"),
				"control_plane.machine_spec is required with a class.",
			)
		}
		return
	}
	if data.Class.IsUnknown() {
		return
	}
	if cp.Infrastructure.IsNull() && !cp.Infrastructure.IsUnknown() &&
		cp.MachineSpec.IsNull() && !cp.MachineSpec.IsUnknown() {
		invalid(
			path.Root("control_plane").AtName("infrastructure"),
			"control_plane.infrastructure (a template ref) or control_plane.machine_spec is required without a class.",
		)
	}
	if !cp.Infrastructure.IsNull() && !cp.MachineSpec.IsNull() {
		invalid(path.Root("control_plane").AtName("machine_spec"),
			"control_plane.infrastructure and control_plane.machine_spec are exclusive.")
	}
}

// validateManagementConnection requires exactly one management connection
// for a cluster on an existing management cluster, and none for a
// self-managed one.
func validateManagementConnection(
	data *clusterResourceModel,
	mgmt *managementModel,
	diags *diag.Diagnostics,
) {
	at := path.Root("management")
	if data.Management.IsUnknown() {
		return
	}
	if mgmt == nil {
		diags.AddAttributeError(at, "Invalid cluster configuration", managementRequired)
		return
	}
	set, unknown := 0, false
	for _, v := range []attr.Value{mgmt.Kubeconfig, mgmt.Kubernetes, mgmt.Cluster} {
		switch {
		case v.IsUnknown():
			unknown = true
		case !v.IsNull():
			set++
		}
	}
	if set > 1 {
		diags.AddAttributeError(
			at,
			"Invalid cluster configuration",
			"Set at most one of management.kubeconfig, management.kubernetes and management.cluster.",
		)
	}
	if mgmt.SelfManaged.IsUnknown() {
		return
	}
	if mgmt.SelfManaged.ValueBool() {
		if set > 0 {
			diags.AddAttributeError(
				at.AtName("self_managed"),
				"Invalid cluster configuration",
				"A cluster with management.self_managed = true is its own management cluster: drop management.kubeconfig, management.kubernetes and management.cluster.",
			)
		}
		return
	}
	if set == 0 && !unknown {
		diags.AddAttributeError(at, "Invalid cluster configuration", managementRequired)
	}
}

const managementRequired = "management cluster required: set management.kubeconfig, management.kubernetes or management.cluster, or management.self_managed = true"

// supportedInfrastructure lists the infrastructure providers the resource
// renders objects for.
var supportedInfrastructure = map[string]struct{}{
	"aws": {}, "azure": {}, "docker": {}, "openstack": {}, "tinkerbell": {}, "vsphere": {},
}

// validateLifecycleConfig checks what the schema cannot: the provider maps
// of a self-managed cluster, the infrastructure provider, the inventory
// against the control plane size, and the bootstrap configuration.
func (r *clusterResource) validateLifecycleConfig(
	ctx context.Context,
	data *clusterResourceModel,
	diags *diag.Diagnostics,
) {
	names := map[capi.ProviderType][]string{}
	for _, pm := range data.providerMaps(ctx) {
		entries, d := extractProviders(ctx, pm.Map)
		diags.Append(d...)
		for _, name := range sortedProviderNames(entries) {
			names[pm.Type] = append(names[pm.Type], name)
			validateProviderEntry(ctx, pm.Type, name, entries[name], diags)
		}
	}
	if diags.HasError() {
		return
	}
	mgmt, d := extractManagement(ctx, data)
	diags.Append(d...)
	selfManaged := mgmt != nil && mgmt.SelfManaged.ValueBool()
	if selfManaged && data.Class.IsNull() && len(names[capi.ProviderTypeInfrastructure]) != 1 {
		diags.AddError(
			"Invalid management configuration",
			fmt.Sprintf(
				"management.providers.infrastructure must contain exactly one provider for a self-managed cluster, got %d.",
				len(names[capi.ProviderTypeInfrastructure]),
			),
		)
		return
	}

	infra := ""
	if spec, _ := extractInfrastructure(
		ctx,
		data,
	); spec != nil && !spec.Provider.IsNull() &&
		!spec.Provider.IsUnknown() {
		infra = strings.ToLower(spec.Provider.ValueString())
	} else if n := names[capi.ProviderTypeInfrastructure]; len(
		n,
	) == 1 {
		infra = strings.ToLower(n[0])
	}
	if infra != "" {
		if _, ok := supportedInfrastructure[infra]; !ok {
			diags.AddError(
				"Unsupported infrastructure provider",
				fmt.Sprintf(
					"infrastructure provider %q is not supported. Supported: aws, azure, docker, openstack, tinkerbell, vsphere",
					infra,
				),
			)
		}
		if n := names[capi.ProviderTypeInfrastructure]; len(n) == 1 &&
			!strings.EqualFold(n[0], infra) {
			diags.AddError(
				"Invalid infrastructure configuration",
				fmt.Sprintf(
					"infrastructure.provider %q is not the provider management.providers.infrastructure installs (%q).",
					infra,
					n[0],
				),
			)
		}
	}
	cp, d := extractControlPlane(ctx, data)
	diags.Append(d...)
	if cp != nil && !cp.Provider.IsNull() && !cp.Provider.IsUnknown() {
		if n := names[capi.ProviderTypeControlPlane]; len(n) > 0 &&
			!contains(n, cp.Provider.ValueString()) {
			diags.AddError(
				"Invalid control plane configuration",
				fmt.Sprintf(
					"control_plane.provider %q is not one of the providers management.providers.control_plane installs (%s).",
					cp.Provider.ValueString(),
					strings.Join(n, ", "),
				),
			)
		}
	}
	if infra == "tinkerbell" {
		for _, n := range names[capi.ProviderTypeBootstrap] {
			if l := strings.ToLower(n); l != "kubeadm" && l != "talos" {
				diags.AddError(
					"Invalid bootstrap provider for Tinkerbell",
					fmt.Sprintf(
						"Tinkerbell supports bootstrap providers kubeadm or talos, got %q.",
						n,
					),
				)
			}
		}
		for _, n := range names[capi.ProviderTypeControlPlane] {
			if l := strings.ToLower(n); l != "kubeadm" && l != "talos" {
				diags.AddError(
					"Invalid control plane provider for Tinkerbell",
					fmt.Sprintf(
						"Tinkerbell supports control_plane providers kubeadm or talos, got %q.",
						n,
					),
				)
			}
		}
	}

	// The inventory must seat the control plane; node groups are checked
	// against the hardware by CAPT as they come.
	inv, d := extractInventory(ctx, data)
	diags.Append(d...)
	if inv != nil {
		var replicas int64
		if cp != nil && !cp.Replicas.IsNull() && !cp.Replicas.IsUnknown() {
			replicas = cp.Replicas.ValueInt64()
		}
		validateInventory(ctx, inv, replicas, diags)
	}

	// Validate the bootstrap cluster configuration
	validateManagementBootstrap(ctx, data, diags)
}

// validateManagementBootstrap checks management.bootstrap: the type, the
// machine a live node boots on, the boot settings, the coreos or kairos
// block and the bootstrap addons.
func validateManagementBootstrap(
	ctx context.Context,
	data *clusterResourceModel,
	diags *diag.Diagnostics,
) {
	const summary = "Invalid bootstrap configuration"

	mgmt, d := extractManagement(ctx, data)
	diags.Append(d...)
	bs, d := extractManagementBootstrap(ctx, mgmt)
	diags.Append(d...)
	if bs == nil {
		return
	}

	typ := bootstrapTypeKind
	if !bs.Type.IsNull() && !bs.Type.IsUnknown() {
		typ = bs.Type.ValueString()
	}
	switch typ {
	case bootstrapTypeKind:
		return
	case bootstrapTypeCoreOS, bootstrapTypeKairos:
	default:
		diags.AddError(
			summary,
			fmt.Sprintf(
				"management.bootstrap.type %q is not supported. Supported: kind, coreos, kairos.",
				typ,
			),
		)
		return
	}

	boot, d := extractBoot(ctx, bs)
	diags.Append(d...)
	manual := false
	if boot != nil {
		if !boot.Method.IsNull() && !boot.Method.IsUnknown() {
			switch boot.Method.ValueString() {
			case "auto", "virtual_media":
			case "manual":
				manual = true
			case "http":
				diags.AddError(
					summary,
					"management.bootstrap.boot.method \"http\" boots a UKI over UEFI HTTP boot; a live ISO boots from virtual media (auto or virtual_media) or by hand (manual).",
				)
			default:
				diags.AddError(
					summary,
					fmt.Sprintf(
						"management.bootstrap.boot.method %q is not supported. Supported: auto, virtual_media, manual.",
						boot.Method.ValueString(),
					),
				)
			}
		}
		if !boot.Timeout.IsNull() && !boot.Timeout.IsUnknown() {
			if _, err := time.ParseDuration(boot.Timeout.ValueString()); err != nil {
				diags.AddError(
					summary,
					fmt.Sprintf(
						"management.bootstrap.boot.timeout %q is not a valid duration: %v",
						boot.Timeout.ValueString(),
						err,
					),
				)
			}
		}
		if !boot.Attempts.IsNull() && !boot.Attempts.IsUnknown() && boot.Attempts.ValueInt64() < 1 {
			diags.AddError(summary, "management.bootstrap.boot.attempts must be at least 1.")
		}
	}

	if bs.Machine.IsNull() || bs.Machine.ValueString() == "" {
		diags.AddError(
			summary,
			fmt.Sprintf("management.bootstrap.machine is required when type = %q.", typ),
		)
	} else {
		m, d := findInventoryMachine(ctx, data, bs.Machine.ValueString())
		diags.Append(d...)
		if m == nil {
			diags.AddError(
				summary,
				fmt.Sprintf(
					"management.bootstrap.machine %q does not match any inventory.machine hostname.",
					bs.Machine.ValueString(),
				),
			)
		} else {
			if !manual && (m.BMC.IsNull() || m.BMC.IsUnknown()) {
				diags.AddError(
					summary,
					fmt.Sprintf(
						"inventory machine %q must define bmc to be used as the bootstrap node (or set boot.method = \"manual\").",
						bs.Machine.ValueString(),
					),
				)
			}
			var n networkModel
			diags.Append(m.Network.As(ctx, &n, basetypes.ObjectAsOptions{})...)
			if n.IPAddress.IsNull() || n.IPAddress.ValueString() == "" {
				diags.AddError(
					summary,
					fmt.Sprintf(
						"inventory machine %q must define network.ip_address to be used as the bootstrap node.",
						bs.Machine.ValueString(),
					),
				)
			}
		}
	}

	if typ == bootstrapTypeCoreOS {
		validateCoreOSBootstrap(ctx, data, bs, manual, diags)
	} else {
		validateKairosBootstrap(ctx, data, bs, diags)
	}
	ad, d := extractBootstrapAddons(ctx, bs)
	diags.Append(d...)
	validateAddonsModel(ctx, "management.bootstrap.addons", ad, diags)
}

// validateKairosBootstrap checks management.bootstrap.kairos and what a
// disposable node requires of the rest of the configuration: the live node is
// powered off after the pivot, so there must be one.
func validateKairosBootstrap(
	ctx context.Context,
	data *clusterResourceModel,
	bs *managementBootstrapModel,
	diags *diag.Diagnostics,
) {
	const summary = "Invalid bootstrap configuration"
	mgmt, d := extractManagement(ctx, data)
	diags.Append(d...)
	if mgmt == nil || (!mgmt.SelfManaged.IsUnknown() && !mgmt.SelfManaged.ValueBool()) {
		diags.AddError(
			summary,
			"management.bootstrap.type = \"kairos\" requires management.self_managed = true: the live node is disposable, so CAPI must pivot to the workload cluster before it is powered off.",
		)
	}
	k, d := extractKairos(ctx, bs)
	diags.Append(d...)
	if k == nil {
		diags.AddError(summary, "management.bootstrap.kairos is required when type = \"kairos\".")
		return
	}
	if !k.ISO.IsUnknown() && k.ISO.ValueString() == "" {
		diags.AddError(summary, "management.bootstrap.kairos.iso is required.")
	}
	s, d := extractKairosSSH(ctx, k)
	diags.Append(d...)
	if s == nil {
		diags.AddError(summary, "management.bootstrap.kairos.ssh is required.")
		return
	}
	if !s.PrivateKey.IsUnknown() && s.PrivateKey.ValueString() == "" {
		diags.AddError(summary, "management.bootstrap.kairos.ssh.private_key is required.")
	}
	if !s.Port.IsNull() && !s.Port.IsUnknown() &&
		(s.Port.ValueInt64() < 1 || s.Port.ValueInt64() > 65535) {
		diags.AddError(summary, "management.bootstrap.kairos.ssh.port must be between 1 and 65535.")
	}
	validateWorkloadSelectors(ctx, "management.bootstrap.kairos.workloads", k.Workloads, diags)
}

// validateAddonsModel checks an addons block: unique releases, parseable
// timeouts, YAML values and manifests.
func validateAddonsModel(
	ctx context.Context,
	where string,
	ad *bootstrapAddonsModel,
	diags *diag.Diagnostics,
) {
	const summary = "Invalid addons configuration"
	if ad == nil {
		return
	}
	var rels []helmReleaseModel
	if !ad.Helm.IsNull() && !ad.Helm.IsUnknown() {
		diags.Append(ad.Helm.ElementsAs(ctx, &rels, false)...)
	}
	seen := map[string]bool{}
	for i, rel := range rels {
		key := rel.Namespace.ValueString() + "/" + rel.Name.ValueString()
		if seen[key] {
			diags.AddError(
				summary,
				fmt.Sprintf("%s.helm[%d] is a duplicate release %q.", where, i, key),
			)
		}
		seen[key] = true
		if !rel.Timeout.IsNull() && !rel.Timeout.IsUnknown() && rel.Timeout.ValueString() != "" {
			if _, err := time.ParseDuration(rel.Timeout.ValueString()); err != nil {
				diags.AddError(
					summary,
					fmt.Sprintf(
						"%s.helm[%d].timeout %q is not a valid duration: %v",
						where,
						i,
						rel.Timeout.ValueString(),
						err,
					),
				)
			}
		}
		if !rel.Values.IsNull() && !rel.Values.IsUnknown() && rel.Values.ValueString() != "" {
			var v any
			if err := yaml.Unmarshal([]byte(rel.Values.ValueString()), &v); err != nil {
				diags.AddError(
					summary,
					fmt.Sprintf("%s.helm[%d].values is not valid YAML: %v", where, i, err),
				)
			}
		}
	}
	for _, list := range []struct {
		name string
		l    types.List
	}{{"prerequisites", ad.Prerequisites}, {"manifests", ad.Manifests}} {
		docs, d := stringList(ctx, list.l)
		diags.Append(d...)
		for i, doc := range docs {
			var v any
			if err := yaml.Unmarshal([]byte(doc), &v); err != nil {
				diags.AddError(
					summary,
					fmt.Sprintf("%s.%s[%d] is not valid YAML: %v", where, list.name, i, err),
				)
			}
		}
	}
}

// className is the generated ClusterClass's name: class.name, or the
// cluster's.
func className(ctx context.Context, data *clusterResourceModel) string {
	var m classModel
	if d := data.Class.As(ctx, &m, basetypes.ObjectAsOptions{}); d.HasError() {
		return ""
	}
	if n := m.Name.ValueString(); n != "" {
		return n
	}
	return data.Name.ValueString()
}
