// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/dynamicplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/capi/validators"
)

// clusterSchemaVersion is capi_cluster's schema version.
const clusterSchemaVersion = 7

// clusterSchemaV7 is capi_cluster's schema 7 (design §5.1): a typed stack,
// the control plane's machines, and intent-only state.
func clusterSchemaV7(ctx context.Context) schema.Schema {
	computedString := func(desc string) schema.StringAttribute {
		return schema.StringAttribute{
			MarkdownDescription: desc,
			Computed:            true,
			PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		}
	}
	strings := func(desc string, modifiers ...planmodifier.List) schema.ListAttribute {
		return schema.ListAttribute{
			MarkdownDescription: desc,
			Optional:            true,
			ElementType:         types.StringType,
			PlanModifiers:       modifiers,
		}
	}
	coreos := coreosAttribute()
	coreos.MarkdownDescription = "A disposable Fedora CoreOS live node the cluster starts from: the stock live ISO, customized by the provider to run k3s from RAM, booted through `machine`'s BMC (or by hand with `boot.method = \"manual\"`). Nothing is written to its disk; after the pivot it is powered off. `tinkerbell_talos` only."
	coreos.Attributes["machine"] = schema.SingleNestedAttribute{
		MarkdownDescription: "The machine the live node boots on. It is not a control-plane machine: after the pivot, nothing provisions it.",
		Required:            true,
		Attributes:          machineAttributes(true),
	}
	coreos.Attributes["boot"] = bootAttribute()

	return schema.Schema{
		Version:             clusterSchemaVersion,
		MarkdownDescription: "A Cluster API cluster built from a typed `stack`, the way `aws_eks_cluster` is an EKS cluster. It renders its ClusterClass (with one placeholder worker class), its templates, its control plane's machines and the stack's own objects, and owns them; node pools are `capi_node_pool`. Absent `management`, the cluster hosts itself: create stands up a `bootstrap` node, pivots into the cluster and powers the node off. With `management = { cluster = capi_cluster.<other>.ref }` it is created on that cluster. State holds the configuration plus `id`, `endpoint`, `ca_certificate`, `phase`, `ref` and `provider_secrets`; what the cluster is doing is `data.capi_cluster`'s. Import with `namespace/name[@<context>]`.",
		Attributes: map[string]schema.Attribute{
			"id": computedString("`namespace/name`."),
			"name": schema.StringAttribute{
				MarkdownDescription: "The Cluster's name.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"namespace": schema.StringAttribute{
				MarkdownDescription: "The Cluster's namespace on its management cluster. Default `default`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("default"),
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"kubernetes_version": schema.StringAttribute{
				MarkdownDescription: "Kubernetes version (`v1.35.0`). A change rolls the control plane, then every pool.",
				Optional:            true,
			},
			"stack": schema.SingleNestedAttribute{
				MarkdownDescription: "What the cluster is built from: exactly one of `tinkerbell_talos` and `docker_kubeadm`. Switching between them replaces the cluster; their attributes change in place.",
				Required:            true,
				PlanModifiers:       []planmodifier.Object{stackVariantRequiresReplace()},
				Attributes: map[string]schema.Attribute{
					"tinkerbell_talos": schema.SingleNestedAttribute{
						MarkdownDescription: "Bare metal provisioned by Tinkerbell (CAPT), running Talos (CABPT, CACPPT).",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"talos": schema.SingleNestedAttribute{
								MarkdownDescription: "The Talos every machine runs, unless its pool overrides the image or adds patches.",
								Optional:            true,
								Attributes: map[string]schema.Attribute{
									"version": schema.StringAttribute{
										MarkdownDescription: "Talos version (`v1.13`).",
										Optional:            true,
									},
									"image": talosImageAttribute(
										"Image Factory schematic: extensions, kernel arguments, overlay, bootloader.",
									),
									"config_patches": strings(
										"Strategic merge patches of every machine's configuration, as YAML.",
									),
								},
							},
							"tinkerbell": schema.SingleNestedAttribute{
								MarkdownDescription: "The Tinkerbell side of the stack.",
								Optional:            true,
								Attributes: map[string]schema.Attribute{
									"address": schema.StringAttribute{
										MarkdownDescription: "The address smee and the Tinkerbell services answer on.",
										Optional:            true,
										Validators: []validator.String{
											validators.IPAddressValidator(),
										},
									},
									"actions": schema.SingleNestedAttribute{
										MarkdownDescription: "Where the install Task's action images come from.",
										Optional:            true,
										Attributes: map[string]schema.Attribute{
											"repository": schema.StringAttribute{
												Optional:            true,
												MarkdownDescription: "Image repository of the actions.",
											},
											"tag": schema.StringAttribute{
												Optional:            true,
												MarkdownDescription: "Tag of the actions.",
											},
										},
									},
								},
							},
						},
					},
					"docker_kubeadm": schema.SingleNestedAttribute{
						MarkdownDescription: "Docker machines (CAPD) running kubeadm: for tests and development.",
						Optional:            true,
						Attributes:          map[string]schema.Attribute{},
					},
				},
			},
			"network": schema.SingleNestedAttribute{
				MarkdownDescription: "The cluster's network. `endpoint`, `pods` and `services` replace the cluster; `nodes` changes in place.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"endpoint": schema.SingleNestedAttribute{
						MarkdownDescription: "The control plane's endpoint (a VIP on bare metal).",
						Optional:            true,
						PlanModifiers: []planmodifier.Object{
							objectplanmodifier.RequiresReplace(),
						},
						Attributes: map[string]schema.Attribute{
							"host": schema.StringAttribute{
								Required:            true,
								MarkdownDescription: "Host or address.",
							},
							"port": schema.Int64Attribute{
								Optional:            true,
								MarkdownDescription: "Port. Default the stack's.",
								Validators: []validator.Int64{
									int64validator.Between(1, 65535),
								},
							},
						},
					},
					"pods": strings(
						"Pod CIDR blocks.",
						listplanmodifier.RequiresReplace(),
					),
					"services": strings(
						"Service CIDR blocks.",
						listplanmodifier.RequiresReplace(),
					),
					"nodes": schema.SingleNestedAttribute{
						MarkdownDescription: "What a new machine's Hardware is seeded with: the prefix and gateway of a pinned address, nameservers, routes. Create-only per machine: an existing Hardware is never re-seeded.",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"prefix": schema.Int64Attribute{
								Optional:            true,
								MarkdownDescription: "Prefix length of the node network.",
							},
							"gateway": schema.StringAttribute{
								Optional:            true,
								MarkdownDescription: "Default gateway.",
								Validators: []validator.String{
									validators.IPAddressValidator(),
								},
							},
							"nameservers": schema.ListAttribute{
								MarkdownDescription: "Nameservers.",
								Optional:            true,
								ElementType:         types.StringType,
								Validators: []validator.List{
									listvalidator.ValueStringsAre(validators.IPAddressValidator()),
								},
							},
							"routes": schema.ListNestedAttribute{
								MarkdownDescription: "Classless static routes.",
								Optional:            true,
								NestedObject: schema.NestedAttributeObject{
									Attributes: map[string]schema.Attribute{
										"destination": schema.StringAttribute{
											Required:            true,
											MarkdownDescription: "Destination CIDR.",
											Validators: []validator.String{
												validators.CIDRValidator(),
											},
										},
										"gateway": schema.StringAttribute{
											Required:            true,
											MarkdownDescription: "Router.",
											Validators: []validator.String{
												validators.IPAddressValidator(),
											},
										},
									},
								},
							},
						},
					},
				},
			},
			"addresses": schema.SingleNestedAttribute{
				MarkdownDescription: "Where machines take their addresses from: an existing pool (`pool`) or a range the stack renders an in-cluster pool for (`range`).",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"pool": schema.SingleNestedAttribute{
						MarkdownDescription: "An existing IPAM pool.",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"api_group": schema.StringAttribute{
								Required:            true,
								MarkdownDescription: "The pool's API group.",
							},
							"kind": schema.StringAttribute{
								Required:            true,
								MarkdownDescription: "The pool's kind.",
							},
							"name": schema.StringAttribute{
								Required:            true,
								MarkdownDescription: "The pool's name.",
							},
						},
					},
					"range": schema.SingleNestedAttribute{
						MarkdownDescription: "A range of node addresses, rendered as an `InClusterIPPool`.",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"start": schema.StringAttribute{
								Required:            true,
								MarkdownDescription: "First address.",
								Validators: []validator.String{
									validators.IPAddressValidator(),
								},
							},
							"end": schema.StringAttribute{
								Required:            true,
								MarkdownDescription: "Last address.",
								Validators: []validator.String{
									validators.IPAddressValidator(),
								},
							},
						},
					},
				},
			},
			"cni": schema.SingleNestedAttribute{
				MarkdownDescription: "The CNI the stack installs.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"cilium": schema.SingleNestedAttribute{
						MarkdownDescription: "Cilium, as a `HelmChartProxy` with the values the stack requires under `values`.",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"version": schema.StringAttribute{
								Required:            true,
								MarkdownDescription: "Chart version.",
							},
							"repository": schema.StringAttribute{
								Optional:            true,
								MarkdownDescription: "Chart repository. Default `https://helm.cilium.io/`.",
							},
							"values": schema.StringAttribute{
								Optional:            true,
								MarkdownDescription: "Values as YAML; a top-level key replaces the stack's.",
							},
						},
					},
				},
			},
			"control_plane": schema.SingleNestedAttribute{
				MarkdownDescription: "The control plane: its machines, size, rollout, health check and deletion bounds.",
				Required:            true,
				Attributes: map[string]schema.Attribute{
					"machines": machinesAttribute(
						"Control-plane machines, by name: a Hardware and BMC Secret each. The first by sorted name is the seed a self-hosted create starts with.",
					),
					"replicas": schema.Int64Attribute{
						MarkdownDescription: "Control-plane replicas. Default the number of `machines`, else 1.",
						Optional:            true,
						Computed:            true,
						PlanModifiers: []planmodifier.Int64{
							replicasFromMachines(),
							int64planmodifier.UseStateForUnknown(),
						},
					},
					"rollout": schema.SingleNestedAttribute{
						MarkdownDescription: "How the control plane rolls. It never surges: one VIP, no spare boards.",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"strategy": schema.StringAttribute{
								MarkdownDescription: "`RollingUpdate` (default) or `OnDelete`.",
								Optional:            true,
								Validators: []validator.String{
									stringvalidator.OneOf("RollingUpdate", "OnDelete"),
								},
							},
						},
					},
					"health_check": healthCheckAttribute(
						"The control plane's machine health check.",
					),
					"deletion": deletionAttribute(
						"The control plane's machine deletion bounds.",
					),
				},
			},
			"providers": schema.SingleNestedAttribute{
				MarkdownDescription: "Cluster API providers by role, installed with clusterctl. Absent on a created cluster, the stack's; absent on an imported one, never touched.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"core": providerMapAttribute(
						"The core provider (`cluster-api`).",
						providerMapPinned,
					),
					"infrastructure": providerMapAttribute(
						"Infrastructure providers.",
						providerMapConverged,
					),
					"bootstrap": providerMapAttribute(
						"Bootstrap providers.",
						providerMapConverged,
					),
					"control_plane": providerMapAttribute(
						"Control-plane providers.",
						providerMapConverged,
					),
					"ipam": providerMapAttribute("IPAM providers.", providerMapConverged),
					"addon": providerMapAttribute(
						"Addon providers.",
						providerMapConverged,
					),
					"installer": schema.StringAttribute{
						MarkdownDescription: "What installs, upgrades and removes the providers on a running management cluster. `clusterctl` (the default): clusterctl init, upgrade apply and delete. `operator`: each entry becomes a Cluster API Operator provider object (`CoreProvider`, `BootstrapProvider`, ...: `operator.cluster.x-k8s.io/v1alpha2`) in the entry's `namespace` (default `capi-system` for the core provider, `<name>-<type>-system` for the others, the operator chart's convention), applied with server-side apply; the operator installs it and the apply waits until it reports the entry's version installed and `Ready`. The operator must already run on the cluster. `config_variables` and `secret_config_variables` go to a `<name>-<type>-variables` Secret (`configSecret`), `additional_manifests` to a ConfigMap (`additionalManifests`); clusterctl's global variables are not passed, so set feature gates through `manager.feature_gates`. A removed `ipam` or `addon` entry deletes its object, and the operator removes the provider. An imported cluster whose providers the operator runs adopts their objects on the first apply: an entry matching its object changes nothing. A create (or the resume of one) of a cluster that hosts itself installs with clusterctl and does not take `operator` yet. Changing the installer of a cluster whose providers are already listed is refused.",
						Optional:            true,
						Validators: []validator.String{
							stringvalidator.OneOf("clusterctl", "operator"),
						},
					},
				},
			},
			"management": schema.SingleNestedAttribute{
				MarkdownDescription: "The cluster that manages this one. Absent, the cluster hosts itself. Adding or removing it, or naming another cluster, replaces the cluster; a change of the managing cluster's endpoint, CA certificate or token is applied in place.",
				Optional:            true,
				PlanModifiers:       []planmodifier.Object{managementPresenceReplace()},
				Attributes: map[string]schema.Attribute{
					"cluster": managementClusterAttribute(),
				},
			},
			"bootstrap": schema.SingleNestedAttribute{
				MarkdownDescription: "How a self-hosted cluster starts: create-only. A change after the create is recorded and does nothing, except while a create is resuming, which uses the new values.",
				Optional:            true,
				PlanModifiers:       []planmodifier.Object{bootstrapV7RequiresReplace()},
				Attributes: map[string]schema.Attribute{
					"on_failure": schema.StringAttribute{
						MarkdownDescription: "What a failed create does. `resume` (default): the resource is saved at the phase reached and the next apply continues from there. `fail`: the apply fails, nothing is saved and the bootstrap is torn down. After the move a failure is always kept for the resume.",
						Optional:            true,
						Computed:            true,
						Default:             stringdefault.StaticString(onFailureResume),
						Validators: []validator.String{
							stringvalidator.OneOf(onFailureResume, onFailureFail),
						},
					},
					"coreos": coreos,
				},
			},
			"manifests": schema.SingleNestedAttribute{
				MarkdownDescription: "Environment objects on the management cluster, owned for the cluster's life: applied before the cluster objects, carried by the pivot, pruned when removed.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"management": schema.ListAttribute{
						MarkdownDescription: "YAML or JSON documents (several per element allowed).",
						ElementType:         types.StringType,
						Optional:            true,
					},
					"secrets": schema.ListAttribute{
						MarkdownDescription: "Documents whose content is sensitive, applied ahead of `management`.",
						ElementType:         types.StringType,
						Optional:            true,
						Sensitive:           true,
					},
				},
			},
			"overrides": schema.DynamicAttribute{
				MarkdownDescription: "RFC 7396 merge patches over what the stack renders, by template: `cluster_template`, `control_plane_template`, `machine_template`, `config_template`.",
				Optional:            true,
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Refuse to destroy or replace the cluster. Unset, a cluster that hosts itself is refused once it has finished its create.",
				Optional:            true,
			},
			"timeouts": timeouts.Attributes(
				ctx,
				timeouts.Opts{Create: true, Update: true, Delete: true},
			),
			"endpoint":       computedString("The API server's URL."),
			"ca_certificate": computedString("The cluster's CA certificate, PEM."),
			"phase": computedString(
				"How far the create got: `ready` once it finished; any other phase is resumed by the next apply.",
			),
			"ref": clusterRefComputedAttribute(
				"What every other resource takes as `cluster`: `cluster = capi_cluster.<name>.ref`.",
			),
			"provider_secrets": schema.DynamicAttribute{
				MarkdownDescription: "The root credential of a self-hosted cluster, captured after the pivot (or by the import): what later runs connect with. Until the pivot finishes, a `coreos` bootstrap keeps its node's certificate authorities here (keys under `coreos/`).",
				Computed:            true,
				Sensitive:           true,
				PlanModifiers: []planmodifier.Dynamic{
					dynamicplanmodifier.UseNonNullStateForUnknown(),
				},
			},
		},
	}
}
