// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"maps"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/dynamicplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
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
	req resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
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
