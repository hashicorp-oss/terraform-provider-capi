// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"sigs.k8s.io/yaml"
)

// Plan-time rules for capi_cluster: ValidateConfig and what it checks.

// ValidateConfig checks what the schema cannot express on one attribute
// (design §5.5): one stack, the install Task's actions, the CNI a pivot
// needs, the address range against the machines and the endpoint, and the
// bootstrap node against the rest of the configuration. The apply checks
// the rest (validateLifecycleConfig). A value not known yet is not checked.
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
	diags := &resp.Diagnostics
	validateStack(&data, diags)
	validateAddressRange(ctx, &data, diags)
	validateBootstrapV7(ctx, &data, diags)
	validateManagementV7(ctx, &data, diags)
}

// validateManagementV7 checks what a managed cluster needs: a docker_kubeadm
// cluster is always managed (the stack renders no CNI, and CAPD cannot run
// its controllers on the cluster it describes), and a managed cluster lives
// in its manager's namespace, where the manager's token may write.
func validateManagementV7(
	ctx context.Context,
	data *clusterResourceModel,
	diags *diag.Diagnostics,
) {
	if data.Management.IsUnknown() {
		return
	}
	if data.Management.IsNull() {
		if stack := objectAttrs(data.Stack); stack != nil {
			if d := stack["docker_kubeadm"]; d != nil && !d.IsNull() && !d.IsUnknown() {
				diags.AddAttributeError(
					path.Root("management"),
					"Missing management",
					"A docker_kubeadm cluster cannot host itself: the stack installs no CNI, and Cluster API's "+
						"Docker provider cannot run on the cluster it describes. Set management = { cluster = <a ref> }.",
				)
			}
		}
		return
	}
	var mgmt managementV7Model
	if d := data.Management.As(ctx, &mgmt, basetypes.ObjectAsOptions{}); d.HasError() {
		return
	}
	ref := objectAttrs(mgmt.Cluster)
	if ref == nil || data.Namespace.IsUnknown() {
		return
	}
	theirs, ok := ref["namespace"].(types.String)
	if !ok || theirs.IsUnknown() {
		return
	}
	ns, managerNS := data.Namespace.ValueString(), theirs.ValueString()
	if ns == "" {
		ns = "default"
	}
	if managerNS == "" {
		managerNS = "default"
	}
	if ns != managerNS {
		diags.AddAttributeError(
			path.Root("namespace"),
			"Cluster outside its manager's namespace",
			fmt.Sprintf(
				"The cluster is managed by a cluster in namespace %q, whose token writes only there: "+
					"set namespace = %q.",
				managerNS,
				managerNS,
			),
		)
	}
}

// validateStack checks that exactly one stack is set, and that a
// tinkerbell_talos stack names its install Task's actions: there is no
// default image repository.
func validateStack(data *clusterResourceModel, diags *diag.Diagnostics) {
	a := objectAttrs(data.Stack)
	if a == nil {
		return
	}
	set := 0
	for _, v := range a {
		if v.IsUnknown() {
			return
		}
		if !v.IsNull() {
			set++
		}
	}
	if set != 1 {
		diags.AddAttributeError(
			path.Root("stack"),
			"Invalid stack",
			"Set exactly one of stack.tinkerbell_talos and stack.docker_kubeadm.",
		)
		return
	}
	tt, _ := a["tinkerbell_talos"].(types.Object)
	if tt.IsNull() {
		return
	}
	tb, _ := objectAttrs(tt)["tinkerbell"].(types.Object)
	if tb.IsUnknown() {
		return
	}
	actionsPath := path.Root("stack").
		AtName("tinkerbell_talos").
		AtName("tinkerbell").
		AtName("actions")
	var actions types.Object
	if t := objectAttrs(tb); t != nil {
		actions, _ = t["actions"].(types.Object)
	}
	if actions.IsUnknown() {
		return
	}
	if aa := objectAttrs(actions); aa != nil {
		for _, field := range []string{"repository", "tag"} {
			if v, _ := aa[field].(types.String); v.IsUnknown() || v.ValueString() != "" {
				continue
			}
			diags.AddAttributeError(actionsPath.AtName(field), "Invalid stack",
				"stack.tinkerbell_talos.tinkerbell.actions."+field+" is required.")
		}
		return
	}
	diags.AddAttributeError(
		actionsPath,
		"Invalid stack",
		"stack.tinkerbell_talos.tinkerbell.actions (repository and tag) is required: the install Task runs the Talos actions from those images, and there is no default repository.",
	)
}

// validateAddressRange checks, with addresses.range, that every pinned
// control-plane address is inside it and the API endpoint outside it: the
// pool hands out the range, so an endpoint inside it could be handed to a
// machine.
func validateAddressRange(
	ctx context.Context,
	data *clusterResourceModel,
	diags *diag.Diagnostics,
) {
	a := addresses(ctx, data, diags)
	if a == nil || a.Range.IsNull() || a.Range.IsUnknown() {
		return
	}
	var rng addressRangeModel
	diags.Append(a.Range.As(ctx, &rng, basetypes.ObjectAsOptions{})...)
	start, errStart := netip.ParseAddr(rng.Start.ValueString())
	end, errEnd := netip.ParseAddr(rng.End.ValueString())
	if errStart != nil || errEnd != nil {
		return
	}
	span := rng.Start.ValueString() + "-" + rng.End.ValueString()
	inside := func(s types.String) (netip.Addr, bool, bool) {
		if s.IsNull() || s.IsUnknown() {
			return netip.Addr{}, false, false
		}
		ip, err := netip.ParseAddr(s.ValueString())
		if err != nil {
			return ip, false, false
		}
		return ip, start.Compare(ip) <= 0 && ip.Compare(end) <= 0, true
	}
	machines, d := controlPlaneMachinesMap(ctx, data)
	diags.Append(d...)
	if !machines.IsNull() && !machines.IsUnknown() {
		var m map[string]stackMachineModel
		diags.Append(machines.ElementsAs(ctx, &m, false)...)
		for _, name := range slices.Sorted(maps.Keys(m)) {
			if ip, in, known := inside(m[name].IP); known && !in {
				diags.AddAttributeError(
					path.Root("control_plane").AtName("machines").AtMapKey(name).AtName("ip"),
					"Invalid control-plane address",
					fmt.Sprintf(
						"control_plane.machines[%q].ip %s is outside addresses.range %s: the machines draw their addresses from that pool.",
						name,
						ip,
						span,
					),
				)
			}
		}
	}
	if n := objectAttrs(data.Network); n != nil {
		endpoint, _ := n["endpoint"].(types.Object)
		if ep := objectAttrs(endpoint); ep != nil {
			host, _ := ep["host"].(types.String)
			if ip, in, known := inside(host); known && in {
				diags.AddAttributeError(
					path.Root("network").AtName("endpoint").AtName("host"),
					"Invalid endpoint",
					fmt.Sprintf(
						"network.endpoint.host %s is inside addresses.range %s: the pool could hand the API endpoint to a machine.",
						ip,
						span,
					),
				)
			}
		}
	}
}

// validateBootstrapV7 checks bootstrap against the rest of the
// configuration: not with management, a CNI for the cluster it stands up,
// a BMC to boot the node through unless the boot is manual, an address of
// its own, a machine that is not the seed control plane (ruling 5), and
// the CoreOS block's own rules.
func validateBootstrapV7(
	ctx context.Context,
	data *clusterResourceModel,
	diags *diag.Diagnostics,
) {
	if data.Bootstrap.IsNull() || data.Bootstrap.IsUnknown() {
		return
	}
	if !data.Management.IsNull() {
		diags.AddAttributeError(
			path.Root("bootstrap"),
			"Invalid bootstrap",
			"bootstrap stands up a cluster that hosts itself, and management names the cluster that manages this one: set one of them.",
		)
	}
	if data.CNI.IsNull() {
		diags.AddAttributeError(
			path.Root("cni"),
			"Missing cni",
			"cni is required with bootstrap: the cluster a pivot stands up needs its network plugin before its nodes are Ready. (An imported cluster may leave its CNI to another owner.)",
		)
	}
	var bs bootstrapV7Model
	diags.Append(data.Bootstrap.As(ctx, &bs, basetypes.ObjectAsOptions{})...)
	if bs.CoreOS.IsNull() || bs.CoreOS.IsUnknown() {
		return
	}
	coreosPath := path.Root("bootstrap").AtName("coreos")
	var c bootstrapCoreOSModel
	diags.Append(bs.CoreOS.As(ctx, &c, basetypes.ObjectAsOptions{})...)
	if diags.HasError() {
		return
	}

	manual, bootKnown := false, !c.Boot.IsUnknown()
	if b := objectAttrs(c.Boot); b != nil {
		method, _ := b["method"].(types.String)
		bootKnown = !method.IsUnknown()
		manual = method.ValueString() == "manual"
	}
	var machine namedStackMachineModel
	if !c.Machine.IsNull() && !c.Machine.IsUnknown() {
		diags.Append(c.Machine.As(ctx, &machine, basetypes.ObjectAsOptions{})...)
		validateBootstrapBMC(ctx, machine, coreosPath, manual, bootKnown, diags)
	}

	if addr := c.Address; !addr.IsNull() && !addr.IsUnknown() {
		if tinkerbell := tinkerbellAddress(data); tinkerbell == addr.ValueString() {
			diags.AddAttributeError(
				coreosPath.AtName("address"),
				"Invalid bootstrap address",
				fmt.Sprintf(
					"bootstrap.coreos.address %s is stack.tinkerbell_talos.tinkerbell.address too: the bootstrap node and the cluster's Tinkerbell would answer on one address.",
					tinkerbell,
				),
			)
		}
	}

	if name := machine.Name; !name.IsNull() && !name.IsUnknown() {
		machines, d := controlPlaneMachinesMap(ctx, data)
		diags.Append(d...)
		if !machines.IsNull() && !machines.IsUnknown() && len(machines.Elements()) > 0 {
			seed := slices.Min(slices.Collect(maps.Keys(machines.Elements())))
			if seed == name.ValueString() {
				diags.AddAttributeError(
					coreosPath.AtName("machine").AtName("name"),
					"Invalid bootstrap machine",
					fmt.Sprintf(
						"bootstrap.coreos.machine %q is the seed control plane (the first of control_plane.machines by name), which the cluster is created on; the bootstrap node must be another machine.",
						seed,
					),
				)
			}
		}
	}

	validateCoreOSBlockV7(ctx, data, coreosPath, manual, diags)
}

// validateBootstrapBMC checks that the bootstrap machine has a BMC with
// credentials to boot it through, unless the boot is manual.
func validateBootstrapBMC(
	ctx context.Context,
	machine namedStackMachineModel,
	coreosPath path.Path,
	manual, bootKnown bool,
	diags *diag.Diagnostics,
) {
	if manual || !bootKnown || machine.BMC.IsUnknown() {
		return
	}
	bmcPath := coreosPath.AtName("machine").AtName("bmc")
	if machine.BMC.IsNull() {
		diags.AddAttributeError(
			bmcPath,
			"Missing bootstrap BMC",
			"bootstrap.coreos.machine.bmc is required unless boot.method = \"manual\": the provider powers the machine on and boots the live ISO through it.",
		)
		return
	}
	var bmc stackBMCModel
	diags.Append(machine.BMC.As(ctx, &bmc, basetypes.ObjectAsOptions{})...)
	var missing []string
	if !bmc.Username.IsUnknown() && bmc.Username.ValueString() == "" {
		missing = append(missing, "username")
	}
	if !bmc.PasswordWO.IsUnknown() && bmc.PasswordWO.ValueString() == "" {
		missing = append(missing, "password_wo")
	}
	if len(missing) > 0 {
		diags.AddAttributeError(bmcPath, "Missing bootstrap BMC credentials",
			fmt.Sprintf(
				"bootstrap.coreos.machine.bmc needs %s unless boot.method = \"manual\": the provider powers the machine on and boots the live ISO through it.",
				strings.Join(missing, " and "),
			))
	}
}

// tinkerbellAddress is stack.tinkerbell_talos.tinkerbell.address, "" when
// it is not set or not known.
func tinkerbellAddress(data *clusterResourceModel) string {
	tt, _ := objectAttrs(data.Stack)["tinkerbell_talos"].(types.Object)
	tb, _ := objectAttrs(tt)["tinkerbell"].(types.Object)
	addr, _ := objectAttrs(tb)["address"].(types.String)
	return addr.ValueString()
}

// validateCoreOSBlockV7 runs the CoreOS block's own rules
// (validateCoreOSBlock) on bootstrap.coreos, reported there and under
// schema 7's names.
func validateCoreOSBlockV7(
	ctx context.Context,
	data *clusterResourceModel,
	coreosPath path.Path,
	manual bool,
	diags *diag.Diagnostics,
) {
	v6, d := v6Bootstrap(data)
	diags.Append(d...)
	if v6.IsNull() || v6.IsUnknown() || d.HasError() {
		return
	}
	var bs managementBootstrapModel
	diags.Append(v6.As(ctx, &bs, basetypes.ObjectAsOptions{})...)
	var block diag.Diagnostics
	validateCoreOSBlock(ctx, &bs, manual, &block)
	for _, e := range block {
		detail := strings.ReplaceAll(e.Detail(), "management.bootstrap.", "bootstrap.")
		if e.Severity() == diag.SeverityError {
			diags.AddAttributeError(coreosPath, e.Summary(), detail)
		} else {
			diags.AddAttributeWarning(coreosPath, e.Summary(), detail)
		}
	}
}

// supportedInfrastructure lists the infrastructure providers the resource
// renders objects for.
var supportedInfrastructure = map[string]struct{}{
	"aws": {}, "azure": {}, "docker": {}, "openstack": {}, "tinkerbell": {}, "vsphere": {},
}

// validateLifecycleConfig validates a create (validateLifecycleConfigFor),
// whose bootstrap is ahead.
func (r *clusterResource) validateLifecycleConfig(
	ctx context.Context,
	data *clusterV6Model,
	diags *diag.Diagnostics,
) {
	r.validateLifecycleConfigFor(ctx, data, true, diags)
}

// bootstrapAhead reports that an apply over state may still bootstrap the
// cluster: a create (no state), or the resume of a self-managed create that
// stopped short of the pivot's tail. An imported self-hosted cluster, or one
// whose create finished, installs no providers again.
func bootstrapAhead(ctx context.Context, state *clusterV6Model) bool {
	return state == nil || !pivotComplete(extractStatus(ctx, state))
}

// validateLifecycleConfigFor checks what the schema cannot: the provider
// maps of a self-managed cluster, the infrastructure provider (only while
// its bootstrap is ahead: clusterctl installs it there), the inventory
// against the control plane size, and the bootstrap configuration.
func (r *clusterResource) validateLifecycleConfigFor(
	ctx context.Context,
	data *clusterV6Model,
	bootstrap bool,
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
	if selfManaged && bootstrap && providerInstallerKind(ctx, data) == capi.InstallerOperator {
		diags.AddAttributeError(
			path.Root("providers").AtName("installer"),
			"Invalid management configuration",
			"providers.installer = \"operator\" converges the providers of a running cluster; the create of a cluster "+
				"that hosts itself (or the resume of one) installs them with clusterctl, on its bootstrap and on the cluster "+
				"before the move. Leave installer unset until the create has finished.",
		)
		return
	}
	if selfManaged && bootstrap && data.Class.IsNull() &&
		len(names[capi.ProviderTypeInfrastructure]) != 1 {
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
	data *clusterV6Model,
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
	data *clusterV6Model,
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
func className(ctx context.Context, data *clusterV6Model) string {
	var m classModel
	if d := data.Class.As(ctx, &m, basetypes.ObjectAsOptions{}); d.HasError() {
		return ""
	}
	if n := m.Name.ValueString(); n != "" {
		return n
	}
	return data.Name.ValueString()
}
