// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"maps"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/capi/validators"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// The capi_cluster schema: its attributes, the provider maps and the plan
// modifiers that decide what replaces the cluster.

// Defaults the schema applies.
const (
	defaultWaitCondition = "Available"
	onFailureResume      = "resume"
	onFailureFail        = "fail"
)

func (r *clusterResource) Schema(
	ctx context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = clusterSchemaV7(ctx)
}

// bootAttribute is how a live bootstrap node is booted into its image.
func bootAttribute() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: "How the node is booted into the live image.",
		Optional:            true,
		Attributes: map[string]schema.Attribute{
			"method": schema.StringAttribute{
				MarkdownDescription: "`auto` or `virtual_media` attach the ISO through the BMC (Intel AMT storage redirection, or bmclib virtual media plus a one-shot boot override) and power the node on. `manual` drives no BMC: the node is booted by hand (a USB stick and a power button) and only waited for, and powered off by hand after the pivot.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("auto"),
				Validators: []validator.String{
					stringvalidator.OneOf(
						"auto",
						"virtual_media",
						"manual",
					),
				},
			},
			"timeout": schema.StringAttribute{
				MarkdownDescription: "Per-attempt wait for the node to answer after a boot (a CoreOS node's Kubernetes API, a Kairos node's SSH), as a Go duration (e.g. `15m`).",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("15m"),
				Validators: []validator.String{
					validators.DurationValidator(),
				},
			},
			"attempts": schema.Int64Attribute{
				MarkdownDescription: "Boot attempts before giving up, at least 1.",
				Optional:            true,
				Computed:            true,
				Default:             int64default.StaticInt64(3),
				Validators: []validator.Int64{
					int64validator.AtLeast(1),
				},
			},
			"device": schema.StringAttribute{
				MarkdownDescription: "Firmware boot target for attached virtual media: `cdrom` (default) or `usb`. Set `usb` for BMCs that expose virtual media as a USB device (many KVM-over-IP dongles such as NanoKVM), where a CD-ROM boot override never selects the media.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("cdrom"),
				Validators: []validator.String{
					stringvalidator.OneOf("cdrom", "usb"),
				},
			},
		},
	}
}

// providerMapLifecycle is how a provider map reacts to entries coming and going.
type providerMapLifecycle int

const (
	// providerMapStructural: the generated cluster objects follow the names,
	// so adding or removing one replaces the cluster.
	providerMapStructural providerMapLifecycle = iota
	// providerMapConverged: added entries are installed, removed ones deleted.
	providerMapConverged
	// providerMapPinned: there is only one provider; an entry pins its version.
	providerMapPinned
)

// providerMapAttribute builds one of the six provider maps. Every map shares
// providerNestedObject.
func providerMapAttribute(desc string, lifecycle providerMapLifecycle) schema.MapNestedAttribute {
	const owned = " Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`"
	var text string
	var modifiers []planmodifier.Map
	switch lifecycle {
	case providerMapStructural:
		text = owned + ". Adding or removing an entry changes the kinds of the generated cluster objects and recreates the cluster."
		modifiers = []planmodifier.Map{providerMapRequiresReplace()}
	case providerMapConverged:
		text = owned + ", an added entry is installed, and a removed entry is deleted from the management cluster (`clusterctl delete`, keeping its CRDs)."
	case providerMapPinned:
		text = owned + "; removing the entry only stops pinning the version."
	}
	return schema.MapNestedAttribute{
		MarkdownDescription: desc + " Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required." + text,
		Optional:            true,
		NestedObject:        providerNestedObject(),
		PlanModifiers:       modifiers,
	}
}

// addonsAttribute is the shape of management.bootstrap.addons: raw
// prerequisites, Helm releases, raw manifests.
func addonsAttribute(desc string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Optional:            true,
		Attributes: map[string]schema.Attribute{
			"prerequisites": schema.ListAttribute{
				MarkdownDescription: "Raw YAML manifests applied before the Helm releases, for objects the releases depend on.",
				ElementType:         types.StringType,
				Optional:            true,
			},
			"helm": schema.ListNestedAttribute{
				MarkdownDescription: "Helm releases installed in order.",
				Optional:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name": schema.StringAttribute{
							MarkdownDescription: "Release name.",
							Required:            true,
						},
						"namespace": schema.StringAttribute{
							MarkdownDescription: "Release namespace (created if missing).",
							Required:            true,
						},
						"chart": schema.StringAttribute{
							MarkdownDescription: "`oci://` chart reference, or a chart name used with `repository`.",
							Required:            true,
						},
						"repository": schema.StringAttribute{
							MarkdownDescription: "HTTP chart repository URL. Ignored for `oci://` charts.",
							Optional:            true,
						},
						"version": schema.StringAttribute{
							MarkdownDescription: "Chart version. Latest when empty.",
							Optional:            true,
						},
						"values": schema.StringAttribute{
							MarkdownDescription: "Chart values as a YAML string.",
							Optional:            true,
						},
						"timeout": schema.StringAttribute{
							MarkdownDescription: "Install timeout as a Go duration.",
							Optional:            true,
							Computed:            true,
							Default:             stringdefault.StaticString("10m"),
						},
					},
				},
			},
			"manifests": schema.ListAttribute{
				MarkdownDescription: "Raw YAML manifests applied after the Helm releases.",
				ElementType:         types.StringType,
				Optional:            true,
			},
		},
	}
}

// providerMapRequiresReplace replaces the cluster when the set of provider
// names in a map changes, since the generated cluster objects depend on
// which providers exist. Changes inside an entry are applied in place: a
// resource_config change re-applies the cluster objects, anything else is a
// provider upgrade.
func providerMapRequiresReplace() planmodifier.Map {
	return mapplanmodifier.RequiresReplaceIf(
		func(ctx context.Context, req planmodifier.MapRequest, resp *mapplanmodifier.RequiresReplaceIfFuncResponse) {
			// Only a self-managed cluster's providers are its own; on an
			// existing management cluster the listing changes in place.
			var selfManaged types.Bool
			resp.Diagnostics.Append(req.Plan.GetAttribute(
				ctx,
				path.Root("management").AtName("self_managed"),
				&selfManaged,
			)...)
			if !selfManaged.IsUnknown() && !selfManaged.ValueBool() {
				return
			}
			if req.PlanValue.IsUnknown() || req.StateValue.IsUnknown() {
				resp.RequiresReplace = true
				return
			}
			resp.RequiresReplace = !sameKeys(req.StateValue, req.PlanValue)
		},
		"Adding or removing a provider of a self-managed cluster requires replacing it.",
		"Adding or removing a provider of a self-managed cluster requires replacing it.",
	)
}

// bootstrapRequiresReplace replaces the cluster when the bootstrap cluster's
// identity (`type`, `machine`) changes while a bootstrap is still in use:
// the resume finds it by the recorded type and name, and a kind cluster
// cannot become a live node halfway. Every other change is in place: a
// create that stopped at a phase resumes with the new values (run builds
// its options from the plan), and once the bootstrap is gone nothing reads
// them (the reverse pivot always runs kind).
func bootstrapRequiresReplace() planmodifier.Object {
	return objectplanmodifier.RequiresReplaceIf(
		func(ctx context.Context, req planmodifier.ObjectRequest, resp *objectplanmodifier.RequiresReplaceIfFuncResponse) {
			if sameBootstrapIdentity(req.StateValue, req.PlanValue) {
				return
			}
			var status types.Object
			resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("status"), &status)...)
			cp, d := loadCheckpoint(ctx, req.Private)
			resp.Diagnostics.Append(d...)
			if resp.Diagnostics.HasError() {
				return
			}
			resp.RequiresReplace = bootstrapInUse(ctx, status, cp)
		},
		"Changing the type or machine of a bootstrap cluster still in use requires replacing the cluster.",
		"Changing the type or machine of a bootstrap cluster still in use requires replacing the cluster.",
	)
}

// bootstrapIdentity is a bootstrap block's type and machine; a null block
// is the default kind bootstrap. Not known while either is unknown.
func bootstrapIdentity(obj types.Object) (typ, machine string, known bool) {
	if obj.IsNull() {
		return bootstrapTypeKind, "", true
	}
	if obj.IsUnknown() {
		return "", "", false
	}
	attrs := obj.Attributes()
	t, _ := attrs["type"].(types.String)
	m, _ := attrs["machine"].(types.String)
	if t.IsUnknown() || m.IsUnknown() {
		return "", "", false
	}
	typ = t.ValueString()
	if typ == "" {
		typ = bootstrapTypeKind
	}
	return typ, m.ValueString(), true
}

// sameBootstrapIdentity reports whether two bootstrap blocks name the same
// bootstrap cluster: the same type and machine, both known.
func sameBootstrapIdentity(a, b types.Object) bool {
	at, am, aok := bootstrapIdentity(a)
	bt, bm, bok := bootstrapIdentity(b)
	return aok && bok && at == bt && am == bm
}

// bootstrapInUse reports whether the state still has a bootstrap cluster:
// status names one, or the create stopped at a phase before the checkpoint
// recorded the bootstrap deleted.
func bootstrapInUse(ctx context.Context, status types.Object, cp *capi.Checkpoint) bool {
	if status.IsNull() || status.IsUnknown() {
		return false
	}
	var st statusModel
	if d := status.As(ctx, &st, basetypes.ObjectAsOptions{}); d.HasError() {
		return false
	}
	if !st.BootstrapCluster.IsNull() && !st.BootstrapCluster.IsUnknown() &&
		st.BootstrapCluster.ValueString() != "" {
		return true
	}
	return stoppedAtPhase(&st) && !cp.Done(capi.StepBootstrapDeleted)
}

// sameKeys reports whether two maps have the same keys.
func sameKeys(a, b types.Map) bool {
	ea, eb := a.Elements(), b.Elements()
	if len(ea) != len(eb) {
		return false
	}
	for k := range ea {
		if _, ok := eb[k]; !ok {
			return false
		}
	}
	return true
}

// withoutResourceConfig returns the provider map with every entry's
// resource_config nulled, for change comparison.
func withoutResourceConfig(ctx context.Context, m types.Map) types.Map {
	elems := map[string]attr.Value{}
	for name, el := range m.Elements() {
		obj, ok := el.(types.Object)
		if !ok {
			elems[name] = el
			continue
		}
		attrs := maps.Clone(obj.Attributes())
		attrs["resource_config"] = types.StringNull()
		stripped, d := types.ObjectValue(obj.AttributeTypes(ctx), attrs)
		if d.HasError() {
			elems[name] = el
			continue
		}
		elems[name] = stripped
	}
	out, d := types.MapValue(m.ElementType(ctx), elems)
	if d.HasError() {
		return m
	}
	return out
}

// providerNestedObject is the provider object shared by every provider map.
func providerNestedObject() schema.NestedAttributeObject {
	return schema.NestedAttributeObject{
		Attributes: map[string]schema.Attribute{
			"resource_config": schema.StringAttribute{
				MarkdownDescription: "Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.",
				Optional:            true,
			},
			"version": schema.StringAttribute{
				MarkdownDescription: "Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.",
				Optional:            true,
			},
			"fetch_config": schema.SingleNestedAttribute{
				MarkdownDescription: "Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"owner": schema.StringAttribute{
						MarkdownDescription: "GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.",
						Optional:            true,
					},
					"repository": schema.StringAttribute{
						MarkdownDescription: "GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.",
						Optional:            true,
					},
					"url": schema.StringAttribute{
						MarkdownDescription: "Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).",
						Optional:            true,
					},
					"oci": schema.StringAttribute{
						MarkdownDescription: "OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).",
						Optional:            true,
					},
				},
			},
			"config_variables": schema.MapAttribute{
				MarkdownDescription: "Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.",
				ElementType:         types.StringType,
				Optional:            true,
			},
			"secret_config_variables": schema.MapAttribute{
				MarkdownDescription: "Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.",
				ElementType:         types.StringType,
				Optional:            true,
				Sensitive:           true,
			},
			"deployment": schema.SingleNestedAttribute{
				MarkdownDescription: "Deployment customization for the provider controller.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"replicas": schema.Int64Attribute{
						MarkdownDescription: "Number of desired pods. Defaults to 1.",
						Optional:            true,
					},
					"node_selector": schema.MapAttribute{
						MarkdownDescription: "Node selector labels for pod scheduling.",
						ElementType:         types.StringType,
						Optional:            true,
					},
					"service_account_name": schema.StringAttribute{
						MarkdownDescription: "Service account name for the provider pod.",
						Optional:            true,
					},
					"containers": schema.ListNestedAttribute{
						MarkdownDescription: "Container overrides for the provider deployment.",
						Optional:            true,
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"name": schema.StringAttribute{
									MarkdownDescription: "Container name. Must match an existing container in the deployment.",
									Required:            true,
								},
								"image_url": schema.StringAttribute{
									MarkdownDescription: "Container image URL override.",
									Optional:            true,
								},
								"args": schema.MapAttribute{
									MarkdownDescription: "Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.",
									ElementType:         types.StringType,
									Optional:            true,
								},
								"command": schema.ListAttribute{
									MarkdownDescription: "Override for the container entrypoint command.",
									ElementType:         types.StringType,
									Optional:            true,
								},
							},
						},
					},
				},
			},
			"manager": schema.SingleNestedAttribute{
				MarkdownDescription: "Controller manager configuration for the provider.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"profiler_address": schema.StringAttribute{
						MarkdownDescription: "Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.",
						Optional:            true,
					},
					"max_concurrent_reconciles": schema.Int64Attribute{
						MarkdownDescription: "Maximum number of concurrent reconciles.",
						Optional:            true,
					},
					"verbosity": schema.Int64Attribute{
						MarkdownDescription: "Log verbosity level. Defaults to 1.",
						Optional:            true,
					},
					"feature_gates": schema.MapAttribute{
						MarkdownDescription: "Provider-specific feature gates passed as `--feature-gates` to the controller manager.",
						ElementType:         types.BoolType,
						Optional:            true,
					},
					"additional_args": schema.MapAttribute{
						MarkdownDescription: "Additional arguments passed as container args to the controller manager.",
						ElementType:         types.StringType,
						Optional:            true,
					},
				},
			},
			"additional_manifests": schema.StringAttribute{
				MarkdownDescription: "Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).",
				Optional:            true,
			},
			"namespace": schema.StringAttribute{
				MarkdownDescription: "Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with \"target namespace can't be defaulted\" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.",
				Optional:            true,
			},
			"manifest_patches": schema.ListAttribute{
				MarkdownDescription: "JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.",
				ElementType:         types.StringType,
				Optional:            true,
			},
			"patches": schema.ListNestedAttribute{
				MarkdownDescription: "Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`.",
				Optional:            true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"patch": schema.StringAttribute{
							MarkdownDescription: "Inline YAML/JSON patch content.",
							Optional:            true,
						},
						"target": schema.SingleNestedAttribute{
							MarkdownDescription: "Target object selector for the patch.",
							Optional:            true,
							Attributes: map[string]schema.Attribute{
								"group": schema.StringAttribute{
									Optional:            true,
									MarkdownDescription: "API group of the target.",
								},
								"version": schema.StringAttribute{
									Optional:            true,
									MarkdownDescription: "API version of the target.",
								},
								"kind": schema.StringAttribute{
									Optional:            true,
									MarkdownDescription: "Kind of the target.",
								},
								"name": schema.StringAttribute{
									Optional:            true,
									MarkdownDescription: "Name of the target.",
								},
								"namespace": schema.StringAttribute{
									Optional:            true,
									MarkdownDescription: "Namespace of the target.",
								},
								"label_selector": schema.StringAttribute{
									Optional:            true,
									MarkdownDescription: "Label selector expression.",
								},
							},
						},
					},
				},
			},
		},
	}
}
