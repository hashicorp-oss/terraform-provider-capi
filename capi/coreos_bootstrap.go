// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/capi/validators"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/bmc"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/coreos"
	"k8s.io/apimachinery/pkg/labels"
)

// coreosAttribute is management.bootstrap.coreos.
func coreosAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: "Disposable live node for `type = \"coreos\"`: the stock Fedora CoreOS live ISO, customized by the provider in place (no external tools) with an Ignition config that runs k3s entirely from RAM and the kernel arguments `coreos.liveiso.fromram` (the root image is copied to RAM, so the media is not read after boot) and `enforcing=0` (SELinux permissive: k3s runs without its SELinux policy on a node that is thrown away after the pivot), booted from virtual media through the machine's BMC or by hand with `boot.method = \"manual\"`. Nothing is written to its disk. The provider generates the k3s certificate authorities and reaches the node over the Kubernetes API with its own admin certificate; there is no SSH. Until the pivot the authorities are kept in `provider_secrets` (keys under `coreos/`), so a resumed apply reaches the same node. The media is ejected as soon as the node answers (the customized ISO holds the authorities' keys, and nothing reads it once the root image is in RAM). The provider uses the node as the management cluster until the pivot, then powers it off. Requires `management.self_managed = true`.",
		Optional:            true,
		Attributes: map[string]schema.Attribute{
			"iso": schema.SingleNestedAttribute{
				MarkdownDescription: "The stock Fedora CoreOS live ISO (`fedora-coreos-<version>-live-iso.x86_64.iso`).",
				Required:            true,
				Attributes: map[string]schema.Attribute{
					"url": schema.StringAttribute{
						MarkdownDescription: "An `http(s)` URL, downloaded once into `<user cache dir>/terraform-provider-capi/iso/<sha256>.iso`, or a local path.",
						Required:            true,
					},
					"sha256": schema.StringAttribute{
						MarkdownDescription: "The image's SHA-256, in hex. Required for a URL; checked on download and on every cached copy, and for a local path when set.",
						Optional:            true,
						Validators:          []validator.String{validators.SHA256Validator()},
					},
					"output": schema.StringAttribute{
						MarkdownDescription: "Also write the customized ISO to this path (mode 0600): the image to boot by hand with `boot.method = \"manual\"`, where it is required, or to inspect. It holds the cluster's CA keys.",
						Optional:            true,
					},
				},
			},
			"address": schema.StringAttribute{
				MarkdownDescription: "Where the node's Kubernetes API answers (port 6443); also a SAN of its serving certificate. Defaults to the bootstrap machine's `network.ip_address`. The node takes its address from DHCP: reserve it for the machine's MAC address, or set it with `kernel_args` (`ip=<address>::<gateway>:<netmask>:<hostname>:<interface>:none`) or a NetworkManager keyfile in `ignition`.",
				Optional:            true,
			},
			"k3s": schema.SingleNestedAttribute{
				MarkdownDescription: "The k3s server the node runs.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"url": schema.StringAttribute{
						MarkdownDescription: "The k3s binary, fetched and verified by Ignition at boot (it does not fit the ISO's embed area), so the node needs to reach it. Defaults to the pinned `v1.37.1+k3s1` amd64 release; set it together with `sha256`.",
						Optional:            true,
						Validators:          []validator.String{validators.HTTPURLValidator()},
					},
					"sha256": schema.StringAttribute{
						MarkdownDescription: "SHA-256 of `url`, in hex; defaults to the pinned release's.",
						Optional:            true,
						Validators:          []validator.String{validators.SHA256Validator()},
					},
					"args": schema.ListAttribute{
						MarkdownDescription: "Extra `k3s server` arguments, after the provider's own (`--disable=traefik --write-kubeconfig-mode=644 --snapshotter=native --tls-san=<address>`; the native snapshotter because the live root is overlayfs).",
						ElementType:         types.StringType,
						Optional:            true,
					},
				},
			},
			"ignition": schema.StringAttribute{
				MarkdownDescription: "An extra Ignition config (JSON, spec 3.x: `jsonencode(...)` or a Butane translation) merged over the provider's through `ignition.config.merge`: users and SSH keys for debugging, k3s auto-deploy manifests under `/var/lib/rancher/k3s/server/manifests` (see `workloads`), NetworkManager keyfiles, units. It is embedded in the ISO whole (the area holds 256 KiB compressed on Fedora CoreOS 44): fetch large files with `storage.files[].contents.source`.",
				Optional:            true,
				Validators:          []validator.String{validators.IgnitionValidator()},
			},
			"kernel_args": schema.ListAttribute{
				MarkdownDescription: "Extra kernel arguments, after `coreos.liveiso.fromram enforcing=0` (e.g. `ip=...` or `console=ttyS0,115200n8`).",
				ElementType:         types.StringType,
				Optional:            true,
				Validators: []validator.List{
					listvalidator.ValueStringsAre(validators.KernelArgValidator()),
				},
			},
			"serve": schema.SingleNestedAttribute{
				MarkdownDescription: "How a BMC fetches the customized ISO: an HTTP server (with range requests) on the machine running Terraform, up only while the node boots. A BMC that fetches virtual media over HTTP (Redfish) needs this or `upload = true`, not both; Intel AMT streams the local copy over storage redirection without either, and a manual boot uses neither. A create on another BMC with neither fails naming them. The ISO holds the cluster's CA keys: serve it on a network only the BMC reaches.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"listen": schema.StringAttribute{
						MarkdownDescription: "Address the server binds, e.g. `0.0.0.0:8087`.",
						Required:            true,
						Validators:          []validator.String{validators.HostPortValidator()},
					},
					"url": schema.StringAttribute{
						MarkdownDescription: "Base URL the BMC reaches the server at, e.g. `http://10.1.40.5:8087`; the ISO is `<url>/<name>-bootstrap.iso`.",
						Required:            true,
						Validators:          []validator.String{validators.HTTPURLValidator()},
					},
				},
			},
			"upload": schema.BoolAttribute{
				MarkdownDescription: "Push the customized ISO to the BMC with Redfish `VirtualMedia.InsertMedia` (`TransferMethod = Upload`, a multipart POST to the CD virtual media) instead of serving it: the BMC never has to reach the machine running Terraform, and `serve` is not set (one of the two is, unless `boot.method = \"manual\"`). It uses the machine's `bmc` address and credentials (HTTP basic auth, https with the BMC's self-signed certificate accepted). An upload takes minutes on a slow BMC (about 2.7 MB/s on a NanoKVM, so 6 minutes for a live ISO); it gets 30 minutes, more for a larger image, and each attempt's `boot.timeout` starts after it; a retry boots the image the BMC still holds instead of uploading it again. The ISO holds the cluster's CA keys: it is ejected as soon as the node answers, and on BMCs that stage uploads (NanoKVM) `VirtualMedia.EjectMedia` deletes it. Intel AMT streams the local copy over storage redirection either way.",
				Optional:            true,
			},
			"workloads": bootstrapWorkloadsAttribute("its extra Ignition config installs"),
		},
	}
}

// bootstrapWorkloadsAttribute is the workloads list of a live node
// (management.bootstrap.kairos.workloads, ...coreos.workloads); installer
// says what writes the node's HelmChart manifests.
func bootstrapWorkloadsAttribute(installer string) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		MarkdownDescription: "Workloads the node starts itself: the releases " + installer + " as k3s `HelmChart` manifests (its Tinkerbell on host networking, a load balancer for its address). Each entry names a namespace and a label selector, `app.kubernetes.io/instance=<release>` for a Helm chart. The provider waits until every entry matches at least one ready Deployment, StatefulSet or DaemonSet before it applies the cluster objects, and in the handover, where it uninstalls `addons`, stops them: Deployments and StatefulSets are scaled to zero and DaemonSets given a node selector no node carries, then it waits until no pod matches. k3s runs Helm again only when a `HelmChart` changes, so nothing restarts them before the node is powered off. Use it for a stack the node brings up without the provider; `addons` for one the provider installs.",
		Optional:            true,
		NestedObject: schema.NestedAttributeObject{
			Attributes: map[string]schema.Attribute{
				"namespace": schema.StringAttribute{
					MarkdownDescription: "Namespace of the workloads.",
					Required:            true,
				},
				"selector": schema.StringAttribute{
					MarkdownDescription: "Label selector of the workloads and their pods, e.g. `app.kubernetes.io/instance=tinkerbell`.",
					Required:            true,
				},
			},
		},
	}
}

// buildCoreOSBootstrapConfig assembles the CoreOS bootstrapper
// configuration from management.bootstrap, the referenced inventory machine
// and the PKI persisted in provider_secrets. It returns nil when the
// bootstrap type is not "coreos". Field validity is checked by
// validateManagementBootstrap, which runs first.
func buildCoreOSBootstrapConfig(
	ctx context.Context,
	data *clusterResourceModel,
) (*coreos.Config, diag.Diagnostics) {
	const summary = "Invalid bootstrap configuration"
	var diags diag.Diagnostics

	mgmt, d := extractManagement(ctx, data)
	diags.Append(d...)
	bs, d := extractManagementBootstrap(ctx, mgmt)
	diags.Append(d...)
	if bs == nil || bs.Type.IsNull() || bs.Type.IsUnknown() ||
		bs.Type.ValueString() != bootstrapTypeCoreOS {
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

	c, d := extractCoreOS(ctx, bs)
	diags.Append(d...)
	if c == nil {
		diags.AddError(summary, "management.bootstrap.coreos is required when type = \"coreos\".")
		return nil, diags
	}
	iso, k3s, serve, d := extractCoreOSParts(ctx, c)
	diags.Append(d...)
	if iso == nil {
		diags.AddError(summary, "management.bootstrap.coreos.iso is required.")
		return nil, diags
	}
	if diags.HasError() {
		return nil, diags
	}

	cfg := &coreos.Config{
		Machine: coreos.Machine{
			Hostname: m.Hostname.ValueString(),
			Address:  network.IPAddress.ValueString(),
			BMC: bmc.Credentials{
				Address:  controller.Address.ValueString(),
				Username: controller.Username.ValueString(),
				Password: controller.Password.ValueString(),
			},
		},
		ISO: coreos.ISO{
			URL:    iso.URL.ValueString(),
			SHA256: iso.SHA256.ValueString(),
			Output: iso.Output.ValueString(),
		},
		Ignition: c.Ignition.ValueString(),
	}
	if a := c.Address.ValueString(); a != "" {
		cfg.Machine.Address = a
	}
	if k3s != nil {
		cfg.K3s.URL, cfg.K3s.SHA256 = k3s.URL.ValueString(), k3s.SHA256.ValueString()
		cfg.K3s.Args, d = stringList(ctx, k3s.Args)
		diags.Append(d...)
	}
	cfg.KernelArgs, d = stringList(ctx, c.KernelArgs)
	diags.Append(d...)
	if serve != nil {
		cfg.Serve = coreos.Serve{Listen: serve.Listen.ValueString(), URL: serve.URL.ValueString()}
	}
	cfg.Upload = c.Upload.ValueBool()
	cfg.Boot, d = bootConfigFromModel(ctx, bs)
	diags.Append(d...)

	ad, d := extractBootstrapAddons(ctx, bs)
	diags.Append(d...)
	cfg.Addons, d = addonSetFromModel(ctx, ad)
	diags.Append(d...)

	// The PKI a node was started with, for Exists; Create gets it through
	// the manager as well.
	secrets, d := providerSecretsFromDynamic(ctx, data.ProviderSecrets)
	diags.Append(d...)
	cfg.Secrets = bootstrapSecrets(secrets)
	return cfg, diags
}

// bootstrapSecrets is the part of provider_secrets a bootstrapper keeps for
// its own node (the CoreOS PKI), nil when there is none.
func bootstrapSecrets(secrets map[string]string) map[string]string {
	var out map[string]string
	for k, v := range secrets {
		if strings.HasPrefix(k, coreos.SecretPrefix) {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

// rootSecrets is provider_secrets without what a bootstrapper keeps for its
// own node: the cluster's root credential, which reaches the cluster once
// it manages itself. Nil when nothing is left.
func rootSecrets(secrets map[string]string) map[string]string {
	var out map[string]string
	for k, v := range secrets {
		if !strings.HasPrefix(k, coreos.SecretPrefix) {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

// validateCoreOSBootstrap checks management.bootstrap.coreos and what a
// disposable node requires of the rest of the configuration. Values
// checkable on their own (SHA-256s, URLs, the Ignition config, kernel
// arguments) are checked by attribute validators.
func validateCoreOSBootstrap(
	ctx context.Context,
	data *clusterResourceModel,
	bs *managementBootstrapModel,
	manual bool,
	diags *diag.Diagnostics,
) {
	const summary = "Invalid bootstrap configuration"
	mgmt, d := extractManagement(ctx, data)
	diags.Append(d...)
	if mgmt == nil || (!mgmt.SelfManaged.IsUnknown() && !mgmt.SelfManaged.ValueBool()) {
		diags.AddError(
			summary,
			"management.bootstrap.type = \"coreos\" requires management.self_managed = true: the live node is disposable, so CAPI must pivot to the workload cluster before it is powered off.",
		)
	}
	validateCoreOSBlock(ctx, bs, manual, diags)
}

// validateCoreOSBlock checks the coreos block on its own: what ValidateConfig
// can report at plan time, and validateCoreOSBootstrap again at apply.
func validateCoreOSBlock(
	ctx context.Context,
	bs *managementBootstrapModel,
	manual bool,
	diags *diag.Diagnostics,
) {
	const summary = "Invalid bootstrap configuration"
	c, d := extractCoreOS(ctx, bs)
	diags.Append(d...)
	if c == nil {
		if !bs.CoreOS.IsUnknown() {
			diags.AddError(
				summary,
				"management.bootstrap.coreos is required when type = \"coreos\".",
			)
		}
		return
	}
	iso, k3s, _, d := extractCoreOSParts(ctx, c)
	diags.Append(d...)
	if iso == nil {
		if !c.ISO.IsUnknown() {
			diags.AddError(summary, "management.bootstrap.coreos.iso is required.")
		}
	} else {
		url := iso.URL.ValueString()
		if !iso.URL.IsUnknown() && url == "" {
			diags.AddError(summary, "management.bootstrap.coreos.iso.url is required.")
		}
		if !iso.URL.IsUnknown() && !iso.SHA256.IsUnknown() &&
			(strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://")) &&
			iso.SHA256.ValueString() == "" {
			diags.AddError(
				summary,
				"management.bootstrap.coreos.iso.sha256 is required for an http(s) iso.url: the download, and every cached copy, is checked against it.",
			)
		}
		if manual && !iso.Output.IsUnknown() && iso.Output.ValueString() == "" {
			diags.AddError(
				summary,
				"management.bootstrap.coreos.iso.output is required with boot.method = \"manual\": it is the customized image to boot the machine from.",
			)
		}
	}
	if k3s != nil && !k3s.URL.IsUnknown() && !k3s.SHA256.IsUnknown() &&
		(k3s.URL.ValueString() == "") != (k3s.SHA256.ValueString() == "") {
		diags.AddError(
			summary,
			"management.bootstrap.coreos.k3s.url and sha256 are set together: Ignition verifies the binary against the hash.",
		)
	}
	validateCoreOSDelivery(ctx, bs, c, manual, diags)
	validateWorkloadSelectors(ctx, "management.bootstrap.coreos.workloads", c.Workloads, diags)
}

// validateCoreOSDelivery checks how the BMC gets the customized ISO: serve
// and upload = true are exclusive unless the boot is manual (which uses
// neither). Having neither is left to the boot, where only a BMC that
// fetches over HTTP needs one (Intel AMT streams the local copy).
func validateCoreOSDelivery(
	ctx context.Context,
	bs *managementBootstrapModel,
	c *coreosModel,
	manual bool,
	diags *diag.Diagnostics,
) {
	if manual || c.Serve.IsNull() || c.Serve.IsUnknown() || c.Upload.IsUnknown() ||
		!c.Upload.ValueBool() {
		return
	}
	if bs.Boot.IsUnknown() {
		return
	}
	if boot, d := extractBoot(ctx, bs); d.HasError() || boot != nil && boot.Method.IsUnknown() {
		diags.Append(d...)
		return
	}
	diags.AddError(
		"Invalid bootstrap configuration",
		"management.bootstrap.coreos.serve and upload = true are exclusive: the BMC either fetches the customized ISO from the server or receives it in the upload. Set one.",
	)
}

// validateCoreOSConfig is the plan-time part of the coreos checks, for
// ValidateConfig: the block of a known type = "coreos".
func validateCoreOSConfig(ctx context.Context, mgmt *managementModel, diags *diag.Diagnostics) {
	bs, d := extractManagementBootstrap(ctx, mgmt)
	diags.Append(d...)
	if bs == nil || bs.Type.IsUnknown() || bs.Type.ValueString() != bootstrapTypeCoreOS {
		return
	}
	boot, d := extractBoot(ctx, bs)
	diags.Append(d...)
	manual := boot != nil && !boot.Method.IsUnknown() &&
		boot.Method.ValueString() == string(bmc.BootMethodManual)
	validateCoreOSBlock(ctx, bs, manual, diags)
}

// validateWorkloadSelectors checks a live node's workloads: every selector
// parses and selects something narrower than the whole namespace.
func validateWorkloadSelectors(
	ctx context.Context,
	where string,
	list types.List,
	diags *diag.Diagnostics,
) {
	if list.IsNull() || list.IsUnknown() {
		return
	}
	var workloads []workloadSelectorModel
	diags.Append(list.ElementsAs(ctx, &workloads, false)...)
	for i, w := range workloads {
		if w.Selector.IsUnknown() {
			continue
		}
		sel := strings.TrimSpace(w.Selector.ValueString())
		_, err := labels.Parse(sel)
		if sel == "" {
			err = errors.New("empty: it would match every workload in the namespace")
		}
		if err != nil {
			diags.AddError(
				"Invalid bootstrap configuration",
				fmt.Sprintf(
					"%s[%d].selector %q is not a usable label selector: %v",
					where,
					i,
					w.Selector.ValueString(),
					err,
				),
			)
		}
	}
}
