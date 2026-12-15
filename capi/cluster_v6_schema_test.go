// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/dynamicplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/capi/validators"
)

// v6TestSchema is capi_cluster's schema 6, kept for the tests that build
// their clusters in the schema-6 shape (clusterV6Model, which the engine
// still runs on) and store them through v7Model. It goes with the v6 model.
func v6TestSchema(ctx context.Context) schema.Schema {
	return schema.Schema{
		Version:             6,
		MarkdownDescription: "A Cluster API cluster, the way `aws_eks_cluster` is an EKS cluster: identity, version, network, the control plane, and, for a cluster that manages itself, the create-only bootstrap that stands it up. On the management cluster `management` names (`kubeconfig`, `kubernetes`, or another `capi_cluster`'s `ref`), create applies the `Cluster`, the `<Infra>Cluster` and the `<CP>ControlPlane` (or a `Cluster` with a topology on `class`) and waits. With `management.self_managed`, create runs the pivot: a bootstrap cluster (kind on the runner, or a disposable Fedora CoreOS or Kairos live node), `management.providers`, the seed `inventory` and `manifests.management`, the first control plane, the Tinkerbell handover, `clusterctl move`, and the bootstrap's teardown; progress is recorded in `status.phase` (and, in finer detail, in private state) and a failed run resumes from it, skipping what must not run twice. Node groups are `capi_machine_deployment`, addons `capi_helm_chart_proxy` and `capi_cluster_resource_set`, machines `capi_hardware`. Every other resource builds from the cluster through its `ref`. Import with `[namespace/]name[@<context>]` (kubeconfig from `KUBE_CONFIG_PATH`, else `~/.kube/config`).",

		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "The name of the cluster. Must be a valid DNS-1123 subdomain.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"namespace": schema.StringAttribute{
				MarkdownDescription: "Namespace on the management cluster where the cluster's objects live. Default `default`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("default"),
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"kubernetes_version": schema.StringAttribute{
				MarkdownDescription: "Kubernetes version of the cluster (`v1.34.0`): the control plane's `version`, or `spec.topology.version` with a class, where it is required. Changed in place.",
				Optional:            true,
			},
			"network": schema.SingleNestedAttribute{
				MarkdownDescription: "Cluster networking, as in `Cluster.spec.clusterNetwork` and `Cluster.spec.controlPlaneEndpoint`. Omit for providers that fill the endpoint themselves (e.g. Docker).",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"control_plane_endpoint": schema.SingleNestedAttribute{
						MarkdownDescription: "API server endpoint (`Cluster.spec.controlPlaneEndpoint`); on bare metal, the control plane VIP.",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"host": schema.StringAttribute{
								MarkdownDescription: "Endpoint host or IP.",
								Required:            true,
							},
							"port": schema.Int64Attribute{
								MarkdownDescription: "Endpoint port (1-65535). Defaults to 6443.",
								Optional:            true,
								Validators: []validator.Int64{
									int64validator.Between(1, 65535),
								},
							},
						},
					},
					"pods": schema.SingleNestedAttribute{
						MarkdownDescription: "Pod network ranges (`clusterNetwork.pods`).",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"cidr_blocks": schema.ListAttribute{
								MarkdownDescription: "Pod CIDR blocks.",
								ElementType:         types.StringType,
								Optional:            true,
								Validators: []validator.List{
									listvalidator.ValueStringsAre(validators.CIDRValidator()),
								},
							},
						},
					},
					"services": schema.SingleNestedAttribute{
						MarkdownDescription: "Service network ranges (`clusterNetwork.services`).",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"cidr_blocks": schema.ListAttribute{
								MarkdownDescription: "Service CIDR blocks.",
								ElementType:         types.StringType,
								Optional:            true,
								Validators: []validator.List{
									listvalidator.ValueStringsAre(validators.CIDRValidator()),
								},
							},
						},
					},
					"service_domain": schema.StringAttribute{
						MarkdownDescription: "Cluster DNS domain (`clusterNetwork.serviceDomain`).",
						Optional:            true,
					},
				},
			},

			// --- direct mode: the infrastructure object and the control plane ---
			"infrastructure": schema.SingleNestedAttribute{
				MarkdownDescription: "The cluster's `<Infra>Cluster` (direct mode; exclusive with `class`). The kind comes from the provider's CRDs.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"provider": schema.StringAttribute{
						MarkdownDescription: "Infrastructure provider name as clusterctl knows it (`tinkerbell`, `docker`). Changing it replaces the cluster.",
						Required:            true,
						PlanModifiers: []planmodifier.String{
							stringRequiresReplaceIfRecorded(),
						},
					},
					"kind": schema.StringAttribute{
						MarkdownDescription: "The provider's cluster kind (`DevCluster` for CAPD's in-memory backend), when the kind the provider's CRDs resolve to by name is not the one wanted; the provider's other kinds follow its family (`DevMachineTemplate`). The kind in use is recorded at every apply, and a change of what the CRDs resolve to is refused until it is set. Changing it replaces the cluster.",
						Optional:            true,
					},
					"spec": schema.DynamicAttribute{
						MarkdownDescription: "The `<Infra>Cluster` spec as an object with the CRD's camelCase keys (Tinkerbell `templateInline`), merged over the provider's defaults and, for a self-managed cluster, over `management.providers.infrastructure.<name>.resource_config` (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes). Applied in place.",
						Optional:            true,
					},
				},
			},
			"control_plane": schema.SingleNestedAttribute{
				MarkdownDescription: "The control plane. With a `class` only `replicas` applies; otherwise `provider` and `infrastructure` are required and the `<CP>ControlPlane` is rendered from them.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"provider": schema.StringAttribute{
						MarkdownDescription: "Control-plane provider name (`talos`, `kubeadm`). Changing it replaces the cluster.",
						Optional:            true,
						PlanModifiers: []planmodifier.String{
							stringRequiresReplaceIfRecorded(),
						},
					},
					"kind": schema.StringAttribute{
						MarkdownDescription: "The provider's control-plane kind, when the kind the provider's CRDs resolve to by name is not the one wanted. Recorded at every apply like `infrastructure.kind`. Changing it replaces the cluster.",
						Optional:            true,
					},
					"replicas": schema.Int64Attribute{
						MarkdownDescription: "Number of control plane machines. Use an odd number for HA (1, 3, 5). Scaled in place.",
						Optional:            true,
					},
					"infrastructure": templateRefOptional(
						"The control-plane machines' `<Infra>MachineTemplate`, as a template ref (an existing template, e.g. one an import found). A new revision rolls the control plane. Exclusive with `machine_spec`.",
					),
					"machine_spec": schema.DynamicAttribute{
						MarkdownDescription: "The control-plane `<Infra>MachineTemplate` spec (Tinkerbell `hardwareAffinity`) as an object with the CRD's camelCase keys, for a cluster that renders its own template: a self-managed cluster, whose CRDs exist only once it is bootstrapped, so no template can precede it. The template is named `<name>-control-plane-<hash of the spec>`; a change is a new template and a control-plane rollout. Nothing is merged under it, so a `null` member is left out. Exclusive with `infrastructure`.",
						Optional:            true,
					},
					"spec": schema.DynamicAttribute{
						MarkdownDescription: "The `<CP>ControlPlane` spec as an object with the CRD's camelCase keys (Talos `controlPlaneConfig`, kubeadm `kubeadmConfigSpec`), merged over the provider's defaults and `management.providers.control_plane.<name>.resource_config` (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes). `version`, `replicas` and the machine template ref are set by the provider. Applied in place.",
						Optional:            true,
					},
				},
			},
			"class": schema.SingleNestedAttribute{
				MarkdownDescription: "Topology mode: the cluster generates its own ClusterClass and is a topology of it. The class's templates come from the same inputs as direct mode (`infrastructure.spec` is the infrastructure ClusterTemplate, `control_plane.spec` the ControlPlaneTemplate, `control_plane.machine_spec` its machine template) plus one worker class per `workers` entry. Templates are named `<cluster>[-<role>]-<8 hex of the spec>` (or keep the name an import recorded), so a spec change is a new template and a rollout, and old ones are deleted once nothing uses them. `kubernetes_version` is required. Switching between a class and direct mode, or renaming the class, replaces the cluster.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"name": schema.StringAttribute{
						MarkdownDescription: "ClusterClass name. Default the cluster's name; set it to adopt a live class of another name.",
						Optional:            true,
					},
					"variables": schema.DynamicAttribute{
						MarkdownDescription: "`ClusterClass.spec.variables`, a list as CAPI defines it.",
						Optional:            true,
					},
					"patches": schema.DynamicAttribute{
						MarkdownDescription: "`ClusterClass.spec.patches`, a list as CAPI defines it.",
						Optional:            true,
					},
					"workers": schema.DynamicAttribute{
						MarkdownDescription: "Worker classes, an object keyed by class name: `{ <class> = { machine_spec = {...}, bootstrap_spec = {...}, failure_domain, labels, annotations, deletion, health_check } }` (`deletion` and `health_check` as CAPI defines the worker class's). `machine_spec` is the infrastructure MachineTemplate spec, `bootstrap_spec` the bootstrap ConfigTemplate spec (a `null` member of either is left out). Node groups are `capi_machine_deployment` with `class = { name = \"<class>\" }`.",
						Optional:            true,
					},
					"control_plane": schema.SingleNestedAttribute{
						MarkdownDescription: "The class's control-plane machine lifecycle.",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"deletion": schema.DynamicAttribute{
								MarkdownDescription: "`ClusterClass.spec.controlPlane.deletion` (`nodeDrainTimeoutSeconds`, `nodeVolumeDetachTimeoutSeconds`, `nodeDeletionTimeoutSeconds`), as CAPI defines it.",
								Optional:            true,
							},
							"health_check": schema.DynamicAttribute{
								MarkdownDescription: "`ClusterClass.spec.controlPlane.healthCheck` (`checks`, `remediation`), as CAPI defines it.",
								Optional:            true,
							},
						},
					},
					"bootstrap": schema.SingleNestedAttribute{
						MarkdownDescription: "The worker classes' bootstrap provider.",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"provider": schema.StringAttribute{
								MarkdownDescription: "Bootstrap provider name. Default `control_plane.provider` (talos, kubeadm).",
								Optional:            true,
							},
							"kind": schema.StringAttribute{
								MarkdownDescription: "The bootstrap provider's ConfigTemplate kind, when the kind the provider's CRDs resolve to by name is not the one wanted. Changed in place: the worker classes' ConfigTemplates are re-rendered.",
								Optional:            true,
							},
						},
					},
				},
			},
			"variables": schema.DynamicAttribute{
				MarkdownDescription: "`Cluster.spec.topology.variables`, an object keyed by variable name. Requires `class`.",
				Optional:            true,
			},

			"ref": clusterRefComputedAttribute(
				"The cluster as other resources take it: `cluster = capi_cluster.<name>.ref`. Its `connection` reaches the cluster that manages this one: the configured management cluster, or, once a self-managed cluster has pivoted, the cluster itself through `endpoint` and its root `secrets`. Null while a self-managed create has not finished.",
			),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Cluster identifier.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"provider_secrets": schema.DynamicAttribute{
				MarkdownDescription: "The root credential of a self-managed cluster, captured after the pivot (the Talos machine-secrets bundle, or the kubeadm CA): what later runs derive their connection from, and what `ephemeral.capi_kubeconfig` takes as `secrets`. A cluster imported through its own kubeconfig that manages itself has it captured by the first refresh, once a certificate derived from it reached the cluster; `ref.connection` is then its endpoint and these secrets, and the kubeconfig is no longer needed. Until the pivot finishes, a `coreos` bootstrap keeps here the certificate authorities its node was started with (keys under `coreos/`), so a resumed apply reaches the same node; they are dropped once the node is gone. Computed and sensitive; never set by practitioners.",
				Computed:            true,
				Sensitive:           true,
				PlanModifiers: []planmodifier.Dynamic{
					dynamicplanmodifier.UseNonNullStateForUnknown(),
				},
			},

			// --- management ---
			"management": schema.SingleNestedAttribute{
				MarkdownDescription: "How the cluster is managed: on an existing management cluster named by exactly one of `kubeconfig`, `kubernetes` or `cluster`, or `self_managed`, standing up its own through a bootstrap cluster. `providers` are the CAPI providers this cluster needs on its management cluster.",
				Optional:            true,
				Computed:            true,
				Attributes: map[string]schema.Attribute{
					"kubeconfig": schema.StringAttribute{
						MarkdownDescription: "Kubeconfig content of an existing management cluster.",
						Optional:            true,
						Sensitive:           true,
					},
					"kubernetes": schema.SingleNestedAttribute{
						MarkdownDescription: "Kubernetes connection to an existing management cluster, with the attributes of the `kubernetes` provider: `config_path`/`config_paths` with `config_context*`, or `host` with a token, a client certificate or basic auth.",
						Optional:            true,
						Attributes:          kubernetesResourceAttributes(false),
					},
					"cluster": managementClusterAttribute(),
					"uninstall": schema.BoolAttribute{
						MarkdownDescription: "On destroy, remove the providers this cluster installed on an existing management cluster once the cluster is gone (`clusterctl delete`, keeping CRDs). Providers that were already installed are left. Default `false`: leave it so when the management cluster is shared.",
						Optional:            true,
						Computed:            true,
						Default:             booldefault.StaticBool(false),
					},
					"self_managed": schema.BoolAttribute{
						MarkdownDescription: "Stand the cluster up through a bootstrap cluster and pivot CAPI management into it (`clusterctl move`). Required for Tinkerbell. Immutable.",
						Optional:            true,
						Computed:            true,
						Default:             booldefault.StaticBool(false),
						PlanModifiers: []planmodifier.Bool{
							boolRequiresReplaceIfRecorded(),
						},
					},
					"providers": schema.SingleNestedAttribute{
						MarkdownDescription: "The CAPI providers this cluster needs, keyed by provider name per type (`clusterctl init`; changed entries are `clusterctl upgrade apply`). Self-managed: installed on the bootstrap cluster and again on the cluster before the move; a removed `ipam` or `addon` entry is deleted. On an existing management cluster: leave it out to keep hands off providers someone else manages (no clusterctl call at all); providers already installed are adopted; nothing is ever deleted except, with `uninstall`, what this cluster installed when it is destroyed.",
						Optional:            true,
						Attributes: map[string]schema.Attribute{
							"core": providerMapAttribute(
								"Core CAPI provider, keyed by name (`cluster-api`). Omit to let clusterctl install the default.",
								providerMapPinned,
							),
							"infrastructure": providerMapAttribute(
								"Infrastructure provider, keyed by name (`docker`, `tinkerbell`). Exactly one entry; it is the cluster's `infrastructure.provider` by default.",
								providerMapStructural,
							),
							"bootstrap": providerMapAttribute(
								"Bootstrap providers, keyed by name (`kubeadm`, `talos`).",
								providerMapStructural,
							),
							"control_plane": providerMapAttribute(
								"Control plane providers, keyed by name (`kubeadm`, `talos`).",
								providerMapStructural,
							),
							"ipam": providerMapAttribute(
								"IPAM providers, keyed by name (`in-cluster`, `unifi`).",
								providerMapConverged,
							),
							"addon": providerMapAttribute(
								"Addon providers, keyed by name (`helm`). An empty object installs the default release.",
								providerMapConverged,
							),
							"installer": schema.StringAttribute{
								MarkdownDescription: "What converges the providers: `clusterctl` or `operator`.",
								Optional:            true,
							},
						},
					},

					"bootstrap": schema.SingleNestedAttribute{
						MarkdownDescription: "Transient bootstrap cluster configuration, used once at create. `type = \"kind\"` (default) creates a kind cluster on the machine running Terraform, named `<name>-bootstrap` (`<namespace>-<name>-bootstrap` outside the default namespace). `type = \"coreos\"` boots one `inventory.machine` entry from the stock Fedora CoreOS live ISO, customized by the provider to run k3s from RAM (see `coreos`); `type = \"kairos\"` boots it from a user-built Kairos live ISO (see `kairos`). Nothing is written to a live node's disk, and after the self-managed pivot it is powered off and provisioned by CAPT as an ordinary cluster member. Beyond `status.bootstrap_cluster` while it is in use, only the progress record in private state remembers the bootstrap cluster (its type, name and, for kind, the machine it runs on), and for `coreos` `provider_secrets` the certificate authorities its node was started with. Create-only, changed in place: while a create is resuming, the resume uses the new values (a longer `boot.timeout`, another `boot.device`, a fixed `coreos.serve.url`); once the create has finished, the new values are recorded and nothing happens. Only `type` and `machine` changed while the bootstrap cluster is still in use replace the cluster: the resume finds the bootstrap by what was recorded.",
						Optional:            true,
						PlanModifiers: []planmodifier.Object{
							bootstrapRequiresReplace(),
						},
						Attributes: map[string]schema.Attribute{
							"type": schema.StringAttribute{
								MarkdownDescription: "Bootstrap cluster type: `kind`, `coreos` or `kairos`.",
								Optional:            true,
								Computed:            true,
								Default:             stringdefault.StaticString(bootstrapTypeKind),
								Validators: []validator.String{
									stringvalidator.OneOf(
										bootstrapTypeKind,
										bootstrapTypeCoreOS,
										bootstrapTypeKairos,
									),
								},
							},
							"machine": schema.StringAttribute{
								MarkdownDescription: "Hostname of the `inventory.machine` entry to boot the live image on. Its `bmc` and `network.ip_address` are used; a live node writes nothing to disk and needs no `disk`. Required when `type` is `coreos` or `kairos`.",
								Optional:            true,
							},
							"kind": schema.SingleNestedAttribute{
								MarkdownDescription: "The kind bootstrap cluster (`type = \"kind\"`). Create-only like the rest of the block: used when the bootstrap cluster is created.",
								Optional:            true,
								Attributes: map[string]schema.Attribute{
									"node_image": schema.StringAttribute{
										MarkdownDescription: "The node image kind runs (`kindest/node:v1.31.0`, or the same image in an air-gapped registry). Default: kind's own image for its release.",
										Optional:            true,
									},
								},
							},
							"on_failure": schema.StringAttribute{
								MarkdownDescription: "What a failed create does. `resume` (default): the resource is saved with the phase reached in `status.phase` and the error in `status.error`, nothing is torn down, and the next apply continues from there; `destroy` tears everything down at any phase. `fail`: the apply fails and nothing is saved (no taint, no destroy): the bootstrap cluster is removed and, if the cluster objects were already applied, the Cluster is deleted from it first so Cluster API powers off what it provisioned; a bootstrap that cannot be removed is reported in a warning. The next apply creates from scratch. `resume` is for an operator at the keyboard with hardware that takes long to come up; `fail` is for CI. Once CAPI management has moved to the cluster, a failure is always kept for the resume whatever this says: replacing the cluster then would provision its machines a second time. A resume or destroy that needs a kind bootstrap cluster stops at plan time when run on another machine than the one it lives on.",
								Optional:            true,
								Computed:            true,
								Default:             stringdefault.StaticString(onFailureResume),
								Validators: []validator.String{
									stringvalidator.OneOf(onFailureResume, onFailureFail),
								},
							},
							"boot": schema.SingleNestedAttribute{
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
							},
							"kairos": schema.SingleNestedAttribute{
								MarkdownDescription: "Disposable live node for `type = \"kairos\"`: a user-built Kairos ISO (AuroraBoot's `kairos.iso.custom.iso` with the cloud-config embedded: `k3s.enabled`, the SSH key, the node's static address, `kairos.ram` on the live command line) booted from virtual media through the machine's BMC, or by hand with `boot.method = \"manual\"`. The provider reads the k3s kubeconfig over SSH, uses the node as the management cluster until the pivot, then ejects the media and powers it off. Requires `management.self_managed = true`.",
								Optional:            true,
								Attributes: map[string]schema.Attribute{
									"iso": schema.StringAttribute{
										MarkdownDescription: "The live image: an `http(s)` URL the BMC fetches as virtual media, or with Intel AMT storage redirection also a local path. Informational with `boot.method = \"manual\"`.",
										Required:            true,
									},
									"address": schema.StringAttribute{
										MarkdownDescription: "Address the live node takes (SSH and the Kubernetes API). Defaults to the bootstrap machine's `network.ip_address`.",
										Optional:            true,
									},
									"ssh": schema.SingleNestedAttribute{
										MarkdownDescription: "How the live node is reached.",
										Required:            true,
										Attributes: map[string]schema.Attribute{
											"user": schema.StringAttribute{
												MarkdownDescription: "Login the cloud-config authorizes.",
												Optional:            true,
												Computed:            true,
												Default: stringdefault.StaticString(
													"kairos",
												),
											},
											"port": schema.Int64Attribute{
												MarkdownDescription: "SSH port.",
												Optional:            true,
												Computed:            true,
												Default:             int64default.StaticInt64(22),
											},
											"private_key": schema.StringAttribute{
												MarkdownDescription: "PEM-encoded private key whose public half is in the cloud-config's `ssh_authorized_keys`.",
												Required:            true,
												Sensitive:           true,
											},
											"host_key": schema.StringAttribute{
												MarkdownDescription: "The node's SSH host public key in `authorized_keys` format, when the ISO embeds one; any other host key is then refused. A live image that runs from RAM generates a new host key at every boot, so by default none is checked.",
												Optional:            true,
											},
										},
									},
									"workloads": bootstrapWorkloadsAttribute(
										"its cloud-config installs",
									),
								},
							},
							"coreos": coreosAttribute(),
							"addons": addonsAttribute(
								"The bootstrap cluster's own stack, installed right after its CAPI providers are initialized (`prerequisites`, `helm`, `manifests`, in that order) and uninstalled before management moves to the workload cluster: a Tinkerbell on host networking bound to the node's address, so the first control-plane machine can netboot. The workload cluster's own addons (its CNI, its Tinkerbell) are `HelmChartProxy` and `ClusterResourceSet` objects declared in `manifests.management`; CAAPH installs them once the control plane is initialized and they move with the cluster.",
							),
						},
					},
				},
			},

			// --- manifests ---
			"manifests": schema.SingleNestedAttribute{
				MarkdownDescription: "Raw Kubernetes manifests the provider applies for you.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"management": schema.ListAttribute{
						MarkdownDescription: "Objects that live on the management cluster (Hardware, rufio Machines and their BMC Secrets, IP pools, HelmChartProxies, ClusterResourceSets, any CR), as YAML or JSON documents (several per element allowed). Applied before the cluster objects, carried to the cluster itself by a self-managed pivot, and owned for the cluster's life: an edited object is re-applied, a removed one deleted from whichever cluster manages this one, and on an existing management cluster all of them are deleted after the cluster on destroy.",
						ElementType:         types.StringType,
						Optional:            true,
					},
					"secrets": schema.ListAttribute{
						MarkdownDescription: "Documents for the management cluster whose content is sensitive (BMC credentials, an IPAM provider's API key), handled exactly like `management` and applied ahead of it, so an object that reads a Secret finds it. Kept out of plans. On a self-managed cluster this is how credentials reach the bootstrap cluster, which no other resource can write to before the pivot.",
						ElementType:         types.StringType,
						Optional:            true,
						Sensitive:           true,
					},
				},
			},

			// --- inventory ---
			"inventory": schema.SingleNestedAttribute{
				MarkdownDescription: "The seed hardware inventory of a self-managed Tinkerbell cluster: each machine becomes a Tinkerbell Hardware, a rufio Machine and a BMC credentials Secret in the cluster namespace, applied to the bootstrap cluster before the cluster objects and again to the cluster after the pivot. The `management.bootstrap.machine` entry is left out while it hosts the bootstrap cluster and registered as a netboot target after the pivot. Machines added later are `capi_hardware` resources.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"manage": schema.BoolAttribute{
						MarkdownDescription: "Create the Tinkerbell Hardware, rufio Machine and Secret objects for the inventory. Set `false` when those objects are managed elsewhere.",
						Optional:            true,
						Computed:            true,
						Default:             booldefault.StaticBool(true),
					},
					"source": schema.StringAttribute{
						MarkdownDescription: "Path to a hardware inventory file (CSV or YAML).",
						Optional:            true,
					},
					"machine": schema.ListNestedAttribute{
						MarkdownDescription: "Inline machine definitions.",
						Optional:            true,
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"hostname": schema.StringAttribute{
									MarkdownDescription: "Machine hostname. Must be unique.",
									Required:            true,
								},
								"network": schema.SingleNestedAttribute{
									MarkdownDescription: "Network configuration.",
									Required:            true,
									Attributes: map[string]schema.Attribute{
										"ip_address": schema.StringAttribute{
											Required:            true,
											MarkdownDescription: "Primary IP address.",
										},
										"netmask": schema.StringAttribute{
											Required:            true,
											MarkdownDescription: "Network mask.",
										},
										"gateway": schema.StringAttribute{
											Required:            true,
											MarkdownDescription: "Default gateway.",
										},
										"mac_address": schema.StringAttribute{
											Required:            true,
											MarkdownDescription: "Primary NIC MAC address.",
										},
										"nameservers": schema.ListAttribute{
											Optional:            true,
											ElementType:         types.StringType,
											MarkdownDescription: "DNS nameservers.",
										},
										"vlan_id": schema.StringAttribute{
											Optional:            true,
											MarkdownDescription: "VLAN ID.",
										},
									},
								},
								"disk": schema.SingleNestedAttribute{
									MarkdownDescription: "Boot disk configuration.",
									Optional:            true,
									Attributes: map[string]schema.Attribute{
										"device": schema.StringAttribute{
											Required:            true,
											MarkdownDescription: "Disk device path.",
										},
									},
								},
								"bmc": schema.SingleNestedAttribute{
									MarkdownDescription: "BMC configuration.",
									Optional:            true,
									Attributes: map[string]schema.Attribute{
										"address": schema.StringAttribute{
											Required:            true,
											MarkdownDescription: "BMC endpoint: `host`, `host:port`, or `scheme://host:port`. A port applies to Redfish and Intel AMT; a scheme applies to Intel AMT (e.g. `https://10.0.0.160:16993` for TLS-only AMT).",
										},
										"username": schema.StringAttribute{
											Required:            true,
											MarkdownDescription: "BMC username.",
										},
										"password": schema.StringAttribute{
											Required:            true,
											Sensitive:           true,
											MarkdownDescription: "BMC password.",
										},
									},
								},
								"labels": schema.MapAttribute{
									Optional:            true,
									ElementType:         types.StringType,
									MarkdownDescription: "Labels. Use `type=cp` for control plane, `type=worker` for workers.",
								},
							},
						},
					},
				},
			},

			// --- wait ---
			"timeouts": timeouts.Attributes(
				ctx,
				timeouts.Opts{Create: true, Update: true, Delete: true},
			),
			"wait": schema.SingleNestedAttribute{
				MarkdownDescription: "What to wait for after an apply, within the operation's `timeouts` (create `2h`, update `60m`, delete `2h` by default). Unset, `{ conditions = [\"Available\"] }`.",
				Optional:            true,
				Computed:            true,
				Default:             objectdefault.StaticValue(defaultWaitValue()),
				Attributes: map[string]schema.Attribute{
					"conditions": schema.ListAttribute{
						MarkdownDescription: "Cluster conditions that must be True (`Available` is `Ready` on the legacy contract; `ControlPlaneInitialized`, `InfrastructureReady`, ...). Default `[\"Available\"]`; an empty list waits for nothing. A self-managed create always waits for the control plane before the pivot.",
						ElementType:         types.StringType,
						Optional:            true,
						Computed:            true,
						Default: listdefault.StaticValue(
							types.ListValueMust(
								types.StringType,
								[]attr.Value{types.StringValue(defaultWaitCondition)},
							),
						),
					},
				},
			},
			"deletion_protection": schema.BoolAttribute{
				MarkdownDescription: "Refuse to destroy or replace the cluster: a plan that would is an error, and so is a delete. `true` refuses every destroy and replacement, `false` none. Unset, a cluster that manages itself is refused: one whose management connection reaches the cluster it describes, as a self-hosting cluster imported with `management` naming its own kubeconfig does. Deleting its Cluster object would make Cluster API delete every Machine, the nodes running its controllers among them. The import and every refresh record whether a cluster manages itself. A `self_managed` cluster is not refused when unset: its destroy is the reverse pivot. Only the value in state counts, so apply `false` before a destroy or replacement it would refuse. A `removed` block with `destroy = false` stops managing a cluster without deleting anything.",
				Optional:            true,
			},

			// --- status ---
			"status": schema.SingleNestedAttribute{
				MarkdownDescription: "Computed cluster status: refreshed by every read, carried over unchanged by a plan, except one whose apply moves it itself (a create that stopped at a phase and resumes, or a status that still names a bootstrap cluster or an error), where it is unknown.",
				Computed:            true,
				PlanModifiers:       []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
				Attributes: map[string]schema.Attribute{
					"phase": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "How far the create workflow came: `bootstrapping`, `initialized`, `control_plane_initialized`, `paused`, `handed_over`, `moved` (the cluster holds its own CAPI objects; the bootstrap is still to be torn down), `pivoted`, `ready`. Anything but `ready` is resumed by the next apply. The finer progress a resume needs (which steps must not run twice, the bootstrap cluster's identity and the machine a kind bootstrap runs on, a kubeconfig for the cluster until its root credential is captured) is kept in the resource's private state, never shown in plans.",
					},
					"error": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "The error that stopped the last create, when `status.phase` is not `ready`.",
					},
					"endpoint": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "API server URL.",
					},
					"ca_certificate": schema.StringAttribute{
						Computed:            true,
						Sensitive:           true,
						MarkdownDescription: "CA certificate (PEM).",
					},
					"description": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "The cluster's object tree with conditions, as `clusterctl describe` renders it.",
					},
					"bootstrap_cluster": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "Name of the bootstrap cluster while it is in use (a self-managed create that has not pivoted yet).",
					},
					"conditions": schema.ListNestedAttribute{
						MarkdownDescription: "The Cluster's conditions.",
						Computed:            true,
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"type":    schema.StringAttribute{Computed: true},
								"status":  schema.StringAttribute{Computed: true},
								"reason":  schema.StringAttribute{Computed: true},
								"message": schema.StringAttribute{Computed: true},
							},
						},
					},
				},
			},
			"last_operation": lastOperationAttribute(),
		},
	}
}

// kubernetesField describes one attribute of the kubernetes connection
// block, shared by every schema package that renders it.
type kubernetesField struct {
	name, description string
	sensitive         bool
	kind              string // "string", "bool" or "list"
}

var kubernetesFields = []kubernetesField{
	{"host", "The hostname (in form of URI) of the Kubernetes API server.", false, "string"},
	{"username", "The username for HTTP basic authentication.", false, "string"},
	{"password", "The password for HTTP basic authentication.", true, "string"},
	{
		"insecure",
		"Whether the server is accessed without verifying its TLS certificate.",
		false,
		"bool",
	},
	{
		"tls_server_name",
		"Server name sent for SNI and checked against the server certificate.",
		false,
		"string",
	},
	{
		"client_certificate",
		"PEM-encoded client certificate for TLS authentication.",
		false,
		"string",
	},
	{"client_key", "PEM-encoded client certificate key for TLS authentication.", true, "string"},
	{
		"cluster_ca_certificate",
		"PEM-encoded root certificates bundle for TLS authentication.",
		false,
		"string",
	},
	{"config_paths", "Paths to kubeconfig files, merged in order.", false, "list"},
	{"config_path", "Path to a kubeconfig file (`~` is expanded).", false, "string"},
	{"config_context", "Context to choose from the kubeconfig.", false, "string"},
	{"config_context_auth_info", "Kubeconfig user to use with the context.", false, "string"},
	{"config_context_cluster", "Kubeconfig cluster to use with the context.", false, "string"},
	{"token", "Bearer token.", true, "string"},
	{"proxy_url", "URL of the proxy to reach the API server through.", false, "string"},
}

// kubernetesResourceAttributes renders kubernetesFields for a resource schema,
// optional inputs or computed outputs.
func kubernetesResourceAttributes(computed bool) map[string]schema.Attribute {
	out := make(map[string]schema.Attribute, len(kubernetesFields))
	for _, f := range kubernetesFields {
		switch f.kind {
		case "bool":
			out[f.name] = schema.BoolAttribute{
				MarkdownDescription: f.description,
				Optional:            !computed,
				Computed:            computed,
			}
		case "list":
			out[f.name] = schema.ListAttribute{
				MarkdownDescription: f.description,
				ElementType:         types.StringType,
				Optional:            !computed,
				Computed:            computed,
			}
		default:
			out[f.name] = schema.StringAttribute{
				MarkdownDescription: f.description,
				Optional:            !computed,
				Computed:            computed,
				Sensitive:           f.sensitive,
			}
		}
	}
	return out
}
