// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/capi/validators"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	_ resource.Resource                 = &machineDeploymentResource{}
	_ resource.ResourceWithIdentity     = &machineDeploymentResource{}
	_ resource.ResourceWithUpgradeState = &machineDeploymentResource{}
	_ resource.ResourceWithConfigure    = &machineDeploymentResource{}
	_ resource.ResourceWithImportState  = &machineDeploymentResource{}
)

// NewMachineDeploymentResource returns the capi_machine_deployment resource.
func NewMachineDeploymentResource() resource.Resource {
	return &machineDeploymentResource{}
}

// machineDeploymentResource is a cluster's node group: a MachineDeployment
// in direct mode, or one entry of the Cluster's topology workers when the
// cluster uses a ClusterClass. It takes the cluster's own values (API
// version, Kubernetes version, failure domains, worker classes) from the
// live Cluster, so the configuration states only what the group is.
type machineDeploymentResource struct {
	pd *providerData
}

// The connections capi_machine_deployment opens, as variables so tests can
// serve them from a fake cluster.
var (
	nodeGroupClient       = objectClientFor
	nodeGroupImportClient = importClient
)

// machineDeploymentResourceModel is the capi_machine_deployment model.
type machineDeploymentResourceModel struct {
	ID             types.String   `tfsdk:"id"`
	Cluster        types.Object   `tfsdk:"cluster"` // clusterRefModel
	Namespace      types.String   `tfsdk:"namespace"`
	Name           types.String   `tfsdk:"name"`
	Replicas       types.Int64    `tfsdk:"replicas"`
	Autoscaling    types.Object   `tfsdk:"autoscaling"`
	Version        types.String   `tfsdk:"version"`
	Infrastructure types.Object   `tfsdk:"infrastructure"` // nodeGroupSpecModel
	Bootstrap      types.Object   `tfsdk:"bootstrap"`      // nodeGroupSpecModel
	Class          types.Object   `tfsdk:"class"`
	FailureDomain  types.String   `tfsdk:"failure_domain"`
	Labels         types.Map      `tfsdk:"labels"`
	Annotations    types.Map      `tfsdk:"annotations"`
	Rollout        types.Object   `tfsdk:"rollout"`
	Deletion       types.Object   `tfsdk:"deletion"`
	Wait           types.Object   `tfsdk:"wait"`
	ScaleToZero    types.Bool     `tfsdk:"scale_to_zero_on_delete"`
	ObjectName     types.String   `tfsdk:"object_name"`
	Manifest       types.String   `tfsdk:"manifest"`
	Status         types.Object   `tfsdk:"status"`
	Conditions     types.List     `tfsdk:"conditions"`
	LastOperation  types.Object   `tfsdk:"last_operation"` // lastOperationModel
	Timeouts       timeouts.Value `tfsdk:"timeouts"`
}

// nodeGroupObservations are the capi_machine_deployment attributes an
// update returns as planned (observations.go).
var nodeGroupObservations = []string{"object_name", "manifest", "status", "conditions"}

// nodeGroupManifestInputs are what a node group's manifest renders from:
// `version` only without a class (a topology entry carries none; the
// Cluster's topology version applies).
func nodeGroupManifestInputs(ctx context.Context, plan tfsdk.Plan) []path.Path {
	inputs := []path.Path{
		path.Root("cluster").AtName("name"),
		path.Root("cluster").AtName("namespace"),
		path.Root("name"),
		path.Root("replicas"),
		path.Root("autoscaling"),
		path.Root("infrastructure"),
		path.Root("bootstrap"),
		path.Root("class"),
		path.Root("failure_domain"),
		path.Root("labels"),
		path.Root("annotations"),
		path.Root("rollout"),
		path.Root("deletion"),
	}
	var class types.Object
	if d := plan.GetAttribute(ctx, path.Root("class"), &class); d.HasError() || class.IsNull() {
		inputs = append(inputs, path.Root("version"))
	}
	return inputs
}

// autoscalingModel is the autoscaling block.
type autoscalingModel struct {
	Min types.Int64 `tfsdk:"min"`
	Max types.Int64 `tfsdk:"max"`
}

// nodeGroupSpecModel is the infrastructure or bootstrap block of direct
// mode: the provider and the spec of the group's own template.
type nodeGroupSpecModel struct {
	Provider types.String  `tfsdk:"provider"`
	Spec     types.Dynamic `tfsdk:"spec"`
}

// templateRefModel is a reference exported by the template resources.
type templateRefModel struct {
	APIGroup   types.String `tfsdk:"api_group"`
	APIVersion types.String `tfsdk:"api_version"`
	Kind       types.String `tfsdk:"kind"`
	Name       types.String `tfsdk:"name"`
	Namespace  types.String `tfsdk:"namespace"`
}

// nodeGroupClassModel is the class block of topology mode.
type nodeGroupClassModel struct {
	Name      types.String  `tfsdk:"name"`
	Variables types.Dynamic `tfsdk:"variables"`
}

// rolloutModel is the rollout block.
type rolloutModel struct {
	Strategy       types.String `tfsdk:"strategy"`
	MaxSurge       types.Int64  `tfsdk:"max_surge"`
	MaxUnavailable types.Int64  `tfsdk:"max_unavailable"`
}

// nodeDeletionModel is the deletion block: the node lifecycle timeouts of
// spec.template.spec.deletion (v1beta2) or the flat legacy fields.
type nodeDeletionModel struct {
	NodeDrainTimeout        types.String `tfsdk:"node_drain_timeout"`
	NodeVolumeDetachTimeout types.String `tfsdk:"node_volume_detach_timeout"`
	NodeDeletionTimeout     types.String `tfsdk:"node_deletion_timeout"`
}

// nodeGroupStatusModel is the status block.
type nodeGroupStatusModel struct {
	Phase             types.String `tfsdk:"phase"`
	Replicas          types.Int64  `tfsdk:"replicas"`
	ReadyReplicas     types.Int64  `tfsdk:"ready_replicas"`
	AvailableReplicas types.Int64  `tfsdk:"available_replicas"`
	UpToDateReplicas  types.Int64  `tfsdk:"up_to_date_replicas"`
}

func autoscalingAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"min": types.Int64Type, "max": types.Int64Type}
}

func nodeGroupSpecAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"provider": types.StringType, "spec": types.DynamicType}
}

func nodeGroupClassAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{"name": types.StringType, "variables": types.DynamicType}
}

func rolloutAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"strategy":        types.StringType,
		"max_surge":       types.Int64Type,
		"max_unavailable": types.Int64Type,
	}
}

func nodeDeletionAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"node_drain_timeout":         types.StringType,
		"node_volume_detach_timeout": types.StringType,
		"node_deletion_timeout":      types.StringType,
	}
}

func nodeGroupStatusAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"phase": types.StringType, "replicas": types.Int64Type, "ready_replicas": types.Int64Type,
		"available_replicas": types.Int64Type, "up_to_date_replicas": types.Int64Type,
	}
}

// templateRefSchema is a template reference attribute.
func templateRefSchema(desc string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Required:            true,
		Attributes: map[string]schema.Attribute{
			"api_group": schema.StringAttribute{
				MarkdownDescription: "API group.",
				Required:            true,
			},
			"api_version": schema.StringAttribute{
				MarkdownDescription: "`group/version`.",
				Required:            true,
			},
			"kind": schema.StringAttribute{MarkdownDescription: "Kind.", Required: true},
			"name": schema.StringAttribute{
				MarkdownDescription: "Object name.",
				Required:            true,
			},
			"namespace": schema.StringAttribute{
				MarkdownDescription: "Namespace.",
				Optional:            true,
			},
		},
	}
}

// nodeGroupWaitDefaults are the conditions a group is waited for by default.
var nodeGroupWaitDefaults = []string{"Available", "MachinesUpToDate"}

func (r *machineDeploymentResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_machine_deployment"
}

// IdentitySchema implements [resource.ResourceWithIdentity].
func (r *machineDeploymentResource) IdentitySchema(
	_ context.Context,
	_ resource.IdentitySchemaRequest,
	resp *resource.IdentitySchemaResponse,
) {
	resp.IdentitySchema = nodeGroupIdentitySchema()
}

func (r *machineDeploymentResource) Schema(
	ctx context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		Version:             1,
		MarkdownDescription: "A node group of a cluster, on its management cluster, the way `aws_eks_node_group` is one of an EKS cluster: a `MachineDeployment` (`template`), or one entry of the Cluster's topology workers when the cluster uses a ClusterClass (`class`), owned by this resource's own field manager so `capi_cluster` and other groups never touch it. The API version, the default Kubernetes version, the failure domains and the worker classes come from the live Cluster; the configuration states only what the group is. `replicas` and `autoscaling` are exclusive: with autoscaling the cluster autoscaler owns the count and it never shows as drift. Import with `namespace/cluster/name[@<context>]`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"cluster": clusterRefInputAttribute("The Cluster the node group belongs to."),
			"namespace": schema.StringAttribute{
				MarkdownDescription: "Namespace of the node group: the Cluster's (`cluster.namespace`).",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					namespaceFromClusterRef(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Group name: the MachineDeployment's name, or the topology entry's.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"replicas": schema.Int64Attribute{
				MarkdownDescription: "Desired machines. Exclusive with `autoscaling`.",
				Optional:            true,
			},
			"autoscaling": schema.SingleNestedAttribute{
				MarkdownDescription: "Let the cluster autoscaler own the count between `min` and `max` (the `cluster.x-k8s.io/cluster-api-autoscaler-node-group-*` annotations).",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"min": schema.Int64Attribute{Required: true},
					"max": schema.Int64Attribute{Required: true},
				},
			},
			"version": schema.StringAttribute{
				MarkdownDescription: "Kubernetes version of the machines (`v1.34.0`). Defaults to the cluster's topology version; required without a ClusterClass.",
				Optional:            true,
				Computed:            true,
			},
			"infrastructure": nodeGroupSpecAttribute(
				"Direct mode: the group's `<Infra>MachineTemplate`, rendered as `<cluster>-<name>-<8 hex of the spec>`: a spec change is a new template and rolls the group out; the old one is deleted once nothing uses it. Exclusive with `class`.",
				"Infrastructure provider (`tinkerbell`, `docker`).",
				"The MachineTemplate's `spec.template.spec`, with the CRD's camelCase keys. A `null` member is left out.",
			),
			"bootstrap": nodeGroupSpecAttribute(
				"Direct mode: the group's `<Bootstrap>ConfigTemplate`, rendered like `infrastructure` over the provider's defaults (talos: `generateType = worker`). Exclusive with `class`.",
				"Bootstrap provider (`talos`, `kubeadm`).",
				"The ConfigTemplate's `spec.template.spec`, with the CRD's camelCase keys, merged over the provider's defaults (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes).",
			),
			"class": schema.SingleNestedAttribute{
				MarkdownDescription: "Topology mode: the ClusterClass worker class the group instantiates, with variable overrides. Exclusive with `template`.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"name": schema.StringAttribute{
						MarkdownDescription: "Worker class name, validated against the ClusterClass.",
						Required:            true,
					},
					"variables": schema.DynamicAttribute{
						MarkdownDescription: "Variable overrides for this group, as an object of variable name to value.",
						Optional:            true,
					},
				},
			},
			"failure_domain": schema.StringAttribute{
				MarkdownDescription: "Failure domain, validated against the Cluster's `status.failureDomains`.",
				Optional:            true,
			},
			"labels":      metadataMapAttribute("Labels on the machines (and their nodes)."),
			"annotations": metadataMapAttribute("Annotations on the machines."),
			"rollout": schema.SingleNestedAttribute{
				MarkdownDescription: "Rollout strategy.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"strategy": schema.StringAttribute{
						MarkdownDescription: "`RollingUpdate` (default) or `OnDelete`.",
						Optional:            true,
						Validators: []validator.String{
							stringvalidator.OneOf("RollingUpdate", "OnDelete"),
						},
					},
					"max_surge": schema.Int64Attribute{
						MarkdownDescription: "Machines above the desired count during a rollout.",
						Optional:            true,
					},
					"max_unavailable": schema.Int64Attribute{
						MarkdownDescription: "Machines below the desired count during a rollout.",
						Optional:            true,
					},
				},
			},
			"deletion": schema.SingleNestedAttribute{
				MarkdownDescription: "Node lifecycle timeouts, as Go durations.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"node_drain_timeout": schema.StringAttribute{
						MarkdownDescription: "How long to drain a node before deleting its machine, as a Go duration.",
						Optional:            true,
						Validators:          []validator.String{validators.DurationValidator()},
					},
					"node_volume_detach_timeout": schema.StringAttribute{
						MarkdownDescription: "How long to wait for volumes to detach, as a Go duration.",
						Optional:            true,
						Validators:          []validator.String{validators.DurationValidator()},
					},
					"node_deletion_timeout": schema.StringAttribute{
						MarkdownDescription: "How long to wait for the node object to be deleted, as a Go duration.",
						Optional:            true,
						Validators:          []validator.String{validators.DurationValidator()},
					},
				},
			},
			"timeouts": timeouts.Attributes(
				ctx,
				timeouts.Opts{Create: true, Update: true, Delete: true},
			),
			"wait": objectWaitAttribute(nodeGroupWaitDefaults),
			"scale_to_zero_on_delete": schema.BoolAttribute{
				MarkdownDescription: "Scale the group to zero and wait for its machines to drain before deleting the object, for providers that release hardware slowly.",
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
			},
			"object_name": schema.StringAttribute{
				MarkdownDescription: "Name of the realised MachineDeployment (generated by the topology controller in topology mode).",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"manifest": schema.StringAttribute{
				MarkdownDescription: "What was applied: the MachineDeployment, or the Cluster patch carrying the topology entry. Kept as it is by an update that changes nothing it renders from.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					useStateForUnknownUnlessChangedFunc(nodeGroupManifestInputs),
				},
			},
			"status": schema.SingleNestedAttribute{
				MarkdownDescription: "The MachineDeployment's status: refreshed by every read, carried over unchanged by a plan.",
				Computed:            true,
				PlanModifiers:       []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
				Attributes: map[string]schema.Attribute{
					"phase":               schema.StringAttribute{Computed: true},
					"replicas":            schema.Int64Attribute{Computed: true},
					"ready_replicas":      schema.Int64Attribute{Computed: true},
					"available_replicas":  schema.Int64Attribute{Computed: true},
					"up_to_date_replicas": schema.Int64Attribute{Computed: true},
				},
			},
			"conditions": schema.ListNestedAttribute{
				MarkdownDescription: "The MachineDeployment's conditions: refreshed by every read, carried over unchanged by a plan.",
				Computed:            true,
				PlanModifiers:       []planmodifier.List{listplanmodifier.UseStateForUnknown()},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"type":    schema.StringAttribute{Computed: true},
						"status":  schema.StringAttribute{Computed: true},
						"reason":  schema.StringAttribute{Computed: true},
						"message": schema.StringAttribute{Computed: true},
					},
				},
			},
			"last_operation": lastOperationAttribute(),
		},
	}
}

func (r *machineDeploymentResource) Configure(
	_ context.Context,
	req resource.ConfigureRequest,
	resp *resource.ConfigureResponse,
) {
	if req.ProviderData == nil {
		return
	}
	pd, ok := req.ProviderData.(*providerData)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf("Expected *providerData, got: %T.", req.ProviderData),
		)
		return
	}
	r.pd = pd
}

// inputs converts the model to render inputs; cluster facts fill defaults.
func (r *machineDeploymentResource) inputs(
	ctx context.Context,
	data *machineDeploymentResourceModel,
	facts clusterFacts,
) (nodeGroupInputs, diag.Diagnostics) {
	var diags diag.Diagnostics
	in := nodeGroupInputs{
		Cluster:       clusterRefName(ctx, data.Cluster),
		Namespace:     clusterRefNamespace(ctx, data.Cluster),
		Name:          data.Name.ValueString(),
		CoreVersion:   facts.CoreVersion,
		FailureDomain: data.FailureDomain.ValueString(),
	}
	if !data.Replicas.IsNull() && !data.Replicas.IsUnknown() {
		v := data.Replicas.ValueInt64()
		in.Replicas = &v
	}
	if !data.Autoscaling.IsNull() && !data.Autoscaling.IsUnknown() {
		var a autoscalingModel
		diags.Append(data.Autoscaling.As(ctx, &a, basetypes.ObjectAsOptions{})...)
		mn, mx := a.Min.ValueInt64(), a.Max.ValueInt64()
		in.AutoscalingMin, in.AutoscalingMax = &mn, &mx
	}
	in.Version = data.Version.ValueString()
	if data.Version.IsUnknown() || in.Version == "" {
		in.Version = facts.Version
	}
	// The bootstrap spec is merged over the provider's defaults, where a
	// null member deletes; the infrastructure spec is the template's as is.
	for _, b := range []struct {
		obj      types.Object
		provider *string
		spec     *map[string]any
		read     func(types.Dynamic) (map[string]any, diag.Diagnostics)
	}{
		{data.Infrastructure, &in.InfrastructureProvider, &in.InfrastructureSpec, dynamicToMap},
		{data.Bootstrap, &in.BootstrapProvider, &in.BootstrapSpec, dynamicToPatch},
	} {
		if b.obj.IsNull() || b.obj.IsUnknown() {
			continue
		}
		var m nodeGroupSpecModel
		diags.Append(b.obj.As(ctx, &m, basetypes.ObjectAsOptions{})...)
		*b.provider = m.Provider.ValueString()
		spec, d := b.read(m.Spec)
		diags.Append(d...)
		*b.spec = spec
	}
	if !data.Class.IsNull() && !data.Class.IsUnknown() {
		var c nodeGroupClassModel
		diags.Append(data.Class.As(ctx, &c, basetypes.ObjectAsOptions{})...)
		in.Class = c.Name.ValueString()
		vars, d := dynamicToMap(c.Variables)
		diags.Append(d...)
		in.Variables = vars
	}
	var d diag.Diagnostics
	in.Labels, d = stringMap(ctx, data.Labels)
	diags.Append(d...)
	in.Annotations, d = stringMap(ctx, data.Annotations)
	diags.Append(d...)
	if !data.Rollout.IsNull() && !data.Rollout.IsUnknown() {
		var ro rolloutModel
		diags.Append(data.Rollout.As(ctx, &ro, basetypes.ObjectAsOptions{})...)
		in.Strategy = ro.Strategy.ValueString()
		if !ro.MaxSurge.IsNull() {
			v := ro.MaxSurge.ValueInt64()
			in.MaxSurge = &v
		}
		if !ro.MaxUnavailable.IsNull() {
			v := ro.MaxUnavailable.ValueInt64()
			in.MaxUnavailable = &v
		}
	}
	if !data.Deletion.IsNull() && !data.Deletion.IsUnknown() {
		var to nodeDeletionModel
		diags.Append(data.Deletion.As(ctx, &to, basetypes.ObjectAsOptions{})...)
		in.NodeDrain = durationOrNil(to.NodeDrainTimeout, "deletion.node_drain_timeout", &diags)
		in.NodeVolumeDetach = durationOrNil(
			to.NodeVolumeDetachTimeout,
			"deletion.node_volume_detach_timeout",
			&diags,
		)
		in.NodeDeletion = durationOrNil(
			to.NodeDeletionTimeout,
			"deletion.node_deletion_timeout",
			&diags,
		)
	}
	return in, diags
}

func refFromModel(ctx context.Context, obj types.Object, diags *diag.Diagnostics) *objectRef {
	if obj.IsNull() || obj.IsUnknown() {
		return nil
	}
	var m templateRefModel
	diags.Append(obj.As(ctx, &m, basetypes.ObjectAsOptions{})...)
	return &objectRef{
		APIGroup:   m.APIGroup.ValueString(),
		APIVersion: m.APIVersion.ValueString(),
		Kind:       m.Kind.ValueString(),
		Name:       m.Name.ValueString(),
		Namespace:  m.Namespace.ValueString(),
	}
}

func durationOrNil(s types.String, where string, diags *diag.Diagnostics) *time.Duration {
	if s.IsNull() || s.IsUnknown() || s.ValueString() == "" {
		return nil
	}
	d, err := time.ParseDuration(s.ValueString())
	if err != nil {
		diags.AddError(
			"Invalid "+where,
			fmt.Sprintf("%q is not a Go duration: %s.", s.ValueString(), err),
		)
		return nil
	}
	return &d
}

// facts reads the Cluster (and its ClusterClass) the group belongs to.
func (r *machineDeploymentResource) facts(
	ctx context.Context,
	client *capi.ObjectClient,
	namespace, name string,
) (clusterFacts, *unstructured.Unstructured, error) {
	catalog, err := client.Catalog(ctx)
	if err != nil {
		return clusterFacts{}, nil, err
	}
	core, err := catalog.CoreVersion()
	if err != nil {
		return clusterFacts{}, nil, err
	}
	clusterGVK := k8sschema.GroupVersionKind{
		Group:   "cluster.x-k8s.io",
		Version: core,
		Kind:    "Cluster",
	}
	cluster, err := client.Get(ctx, clusterGVK, namespace, name)
	if err != nil {
		return clusterFacts{}, nil, fmt.Errorf("reading Cluster %s/%s: %w", namespace, name, err)
	}
	var class *unstructured.Unstructured
	className, classNamespace := clusterClassRef(cluster)
	if className != "" {
		if classNamespace == "" {
			classNamespace = namespace
		}
		class, err = client.Get(
			ctx,
			k8sschema.GroupVersionKind{
				Group:   "cluster.x-k8s.io",
				Version: core,
				Kind:    "ClusterClass",
			},
			classNamespace,
			className,
		)
		if err != nil && !errors.Is(err, capi.ErrObjectNotFound) {
			return clusterFacts{}, nil, fmt.Errorf(
				"reading ClusterClass %s/%s: %w",
				classNamespace,
				className,
				err,
			)
		}
	}
	facts := readClusterFacts(cluster, class)
	facts.Catalog = catalog
	return facts, cluster, nil
}

func (r *machineDeploymentResource) Create(
	ctx context.Context,
	req resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	var data machineDeploymentResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, op := startOperation(ctx, operationCreate)
	op.subject = nodeGroupSubject(ctx, &data)

	createTimeout, timeoutDiags := data.Timeouts.Create(ctx, defaultTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	r.apply(ctx, &data, resp.Private, nil, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	lo, d := op.value(ctx, "", resp.Diagnostics)
	resp.Diagnostics.Append(d...)
	data.LastOperation = lo
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(
		setIdentity(
			ctx,
			resp.Identity,
			nodeGroupIdentity(
				data.Namespace,
				types.StringValue(clusterRefName(ctx, data.Cluster)),
				data.Name,
			),
		)...)
}

func (r *machineDeploymentResource) Update(
	ctx context.Context,
	req resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	var data machineDeploymentResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// The first update after an import takes the group's fields over from
	// the manager that applied it before (import_takeover.go).
	takeOver, d := takeOverAfterImport(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, op := startOperation(ctx, updateAction(takeOver))
	op.subject = nodeGroupSubject(ctx, &data)
	defer op.finishFailedUpdate(ctx, req, resp)

	updateTimeout, timeoutDiags := data.Timeouts.Update(ctx, defaultTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()
	if takeOver != nil {
		var state machineDeploymentResourceModel
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() {
			return
		}
		r.adoptImported(ctx, &state, req.Private, takeOver, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	r.apply(ctx, &data, resp.Private, takeOver, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if takeOver != nil {
		addTakeOverWarning(ctx, &resp.Diagnostics, takeOver)
		resp.Diagnostics.Append(clearImportMarker(ctx, resp.Private)...)
	}
	lo, d := op.value(ctx, "", resp.Diagnostics)
	resp.Diagnostics.Append(d...)
	data.LastOperation = lo
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(
		keepPlannedObservations(ctx, req.Plan, &resp.State, nodeGroupObservations...)...)
	resp.Diagnostics.Append(
		setIdentity(
			ctx,
			resp.Identity,
			nodeGroupIdentity(
				data.Namespace,
				types.StringValue(clusterRefName(ctx, data.Cluster)),
				data.Name,
			),
		)...)
}

// nodeGroupSubject names a node group for its last_operation.
func nodeGroupSubject(ctx context.Context, data *machineDeploymentResourceModel) string {
	return fmt.Sprintf(
		"node group %s/%s/%s",
		clusterRefNamespace(ctx, data.Cluster),
		clusterRefName(ctx, data.Cluster),
		data.Name.ValueString(),
	)
}

// apply renders and applies the group, waits for its rollout and fills the
// computed attributes. A takeOver report (the first update after an import)
// applies in take-over mode.
func (r *machineDeploymentResource) apply(
	ctx context.Context,
	data *machineDeploymentResourceModel,
	private privateReadWriter,
	takeOver *capi.TakeOverReport,
	diags *diag.Diagnostics,
) {
	client, cleanup, d := nodeGroupClient(ctx, data.Cluster)
	defer cleanup()
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	if takeOver != nil {
		client = client.WithTakeOver(takeOver)
	}
	facts, _, err := r.facts(
		ctx,
		client,
		data.Namespace.ValueString(),
		clusterRefName(ctx, data.Cluster),
	)
	if err != nil {
		diags.AddError("Reading cluster", err.Error())
		return
	}
	in, d := r.inputs(ctx, data, facts)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	if err := errors.Join(in.validate(), in.checkAgainstCluster(facts)); err != nil {
		diags.AddError("Invalid machine deployment", err.Error())
		return
	}
	conditions, timeout, d := objectWaitFromModel(ctx, data.Wait, nodeGroupWaitDefaults)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	data.Version = stringOrNull(in.Version)

	var md *unstructured.Unstructured
	if in.topologyMode() {
		_, patch := renderTopologyEntry(in)
		groupClient := client.WithFieldManager(nodeGroupFieldManager(in.Name))
		if _, err := groupClient.Apply(ctx, patch, true); err != nil {
			diags.AddError("Applying topology entry", err.Error())
			return
		}
		data.Manifest = types.StringValue(manifestYAML(patch))
		md, err = r.waitRealised(ctx, client, in, conditions, timeout)
		if err != nil {
			diags.AddError(
				"Waiting for machine deployment",
				r.withMachineFailures(ctx, client, in, md, err),
			)
			return
		}
	} else {
		// The group's own templates first, under their recorded names
		// while their specs hash the same.
		rec, d := loadTemplateRecord(ctx, private)
		diags.Append(d...)
		catalog := facts.Catalog
		infra, boot, used, err := nodeGroupTemplates(catalog, &in, rec.Current)
		if err != nil {
			diags.AddError("Rendering the group's templates", err.Error())
			return
		}
		for _, t := range []*unstructured.Unstructured{&infra, &boot} {
			if _, err := client.Apply(ctx, t, false); err != nil {
				diags.AddError("Applying "+t.GetKind(), err.Error())
				return
			}
		}
		rec.apply(used)
		diags.Append(saveTemplateRecord(ctx, private, rec)...)
		obj := renderMachineDeployment(in)
		data.Manifest = types.StringValue(manifestYAML(obj))
		if _, err := client.Apply(ctx, obj, false); err != nil {
			diags.AddError("Applying MachineDeployment", err.Error())
			return
		}
		defer func() {
			// Replaced templates go once the rollout no longer uses them.
			if len(rec.Retired) == 0 {
				return
			}
			kept, err := capi.CollectRetiredTemplates(
				ctx,
				client,
				catalog,
				in.Namespace,
				rec.Retired,
			)
			if err != nil {
				diags.AddWarning("Old templates left in place", err.Error())
			}
			rec.Retired = kept
			diags.Append(saveTemplateRecord(ctx, private, rec)...)
		}()
		gvk := obj.GroupVersionKind()
		if len(conditions) > 0 {
			if err := client.WaitForConditions(
				ctx,
				gvk,
				in.Namespace,
				in.Name,
				conditions,
				capi.WaitOptions{Timeout: timeout},
			); err != nil {
				diags.AddError(
					"Waiting for machine deployment",
					r.withMachineFailures(ctx, client, in, obj, err),
				)
				return
			}
		}
		md, err = client.Get(ctx, gvk, in.Namespace, in.Name)
		if err != nil {
			diags.AddError("Reading machine deployment", err.Error())
			return
		}
	}
	data.ID = types.StringValue(fmt.Sprintf("%s/%s/%s", in.Namespace, in.Cluster, in.Name))
	diags.Append(r.fill(ctx, data, md)...)
}

// waitRealised waits for the topology controller to create the group's
// MachineDeployment, then for its conditions.
func (r *machineDeploymentResource) waitRealised(
	ctx context.Context,
	client *capi.ObjectClient,
	in nodeGroupInputs,
	conditions []string,
	timeout time.Duration,
) (*unstructured.Unstructured, error) {
	gvk := k8sschema.GroupVersionKind{
		Group:   "cluster.x-k8s.io",
		Version: in.CoreVersion,
		Kind:    "MachineDeployment",
	}
	selector := fmt.Sprintf(
		"%s=%s,%s=%s",
		clusterNameLabel,
		in.Cluster,
		topologyDeploymentLabel,
		in.Name,
	)
	deadline := capi.WaitDeadline(ctx, timeout)
	md, err := waitTopologyDeployment(ctx, client, gvk, in, selector, deadline, timeout)
	if err != nil {
		return nil, err
	}
	if len(conditions) == 0 {
		return md, nil
	}
	if err := client.WaitForConditions(
		ctx,
		gvk,
		in.Namespace,
		md.GetName(),
		conditions,
		capi.WaitOptions{Timeout: time.Until(deadline)},
	); err != nil {
		return md, err
	}
	return client.Get(ctx, gvk, in.Namespace, md.GetName())
}

// waitTopologyDeployment waits for the topology controller to create the
// MachineDeployment of a topology entry, recorded as a wait of the
// context's operation.
func waitTopologyDeployment(
	ctx context.Context,
	client *capi.ObjectClient,
	gvk k8sschema.GroupVersionKind,
	in nodeGroupInputs,
	selector string,
	deadline time.Time,
	timeout time.Duration,
) (md *unstructured.Unstructured, err error) {
	wait := capi.OperationFrom(ctx).StartWait(
		fmt.Sprintf("MachineDeployment of topology entry %s/%s", in.Cluster, in.Name),
		"created",
	)
	defer func() { wait.Done(err) }()
	for {
		list, err := client.List(ctx, gvk, in.Namespace, selector)
		if err != nil {
			return nil, err
		}
		if len(list) > 0 {
			return &list[0], nil
		}
		if time.Now().After(deadline) {
			return nil, capi.MarkTimedOut(fmt.Errorf(
				"the topology controller created no MachineDeployment for %s within %v",
				in.Name,
				timeout,
			))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(capi.PollDelay(5*time.Second, deadline)):
		}
	}
}

// withMachineFailures appends to a wait error what each machine of the
// group reports, so a stuck rollout names the machine, its failing
// condition and the timeout that bounds its deletion; each machine is a
// failure of the context's operation too.
func (r *machineDeploymentResource) withMachineFailures(
	ctx context.Context,
	client *capi.ObjectClient,
	in nodeGroupInputs,
	md *unstructured.Unstructured,
	err error,
) string {
	if md == nil {
		return err.Error()
	}
	gvk := k8sschema.GroupVersionKind{
		Group:   "cluster.x-k8s.io",
		Version: in.CoreVersion,
		Kind:    "Machine",
	}
	machines, listErr := client.List(
		ctx,
		gvk,
		in.Namespace,
		fmt.Sprintf("%s=%s", deploymentNameLabel, md.GetName()),
	)
	if listErr != nil {
		return err.Error()
	}
	failures := readMachineFailures(machines)
	recordMachineFailures(ctx, in.Namespace, failures)
	if desc := describeMachineFailures(failures); desc != "" {
		return err.Error() + "\n" + desc
	}
	return err.Error()
}

// recordMachineFailures records each machine that is not ready as a failure
// of the context's operation: its phase and first failing condition as the
// reason, everything readMachineFailures found as the message.
func recordMachineFailures(ctx context.Context, namespace string, failures []machineFailure) {
	op := capi.OperationFrom(ctx)
	for _, f := range failures {
		reason := ""
		if f.Phase != "" {
			reason = "phase=" + f.Phase
		}
		if len(f.Conditions) > 0 {
			c := f.Conditions[0]
			r := c.Type + "=" + c.Status
			if c.Reason != "" {
				r += " (" + c.Reason + ")"
			}
			reason = strings.TrimSpace(reason + " " + r)
		}
		op.Failure("Machine "+capi.ObjectKey(namespace, f.Name), reason, f.String())
	}
}

// fill writes the computed attributes from the realised MachineDeployment.
func (r *machineDeploymentResource) fill(
	ctx context.Context,
	data *machineDeploymentResourceModel,
	md *unstructured.Unstructured,
) diag.Diagnostics {
	var diags diag.Diagnostics
	if md == nil {
		data.ObjectName = types.StringNull()
		data.Status = types.ObjectNull(nodeGroupStatusAttrTypes())
		data.Conditions = types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()})
		return diags
	}
	st := readNodeGroupStatus(md)
	data.ObjectName = types.StringValue(st.ObjectName)
	statusVal, d := types.ObjectValueFrom(ctx, nodeGroupStatusAttrTypes(), nodeGroupStatusModel{
		Phase: stringOrNull(
			st.Phase,
		),
		Replicas:      types.Int64Value(st.Replicas),
		ReadyReplicas: types.Int64Value(st.ReadyReplicas),
		AvailableReplicas: types.Int64Value(
			st.AvailableReplicas,
		),
		UpToDateReplicas: types.Int64Value(st.UpToDateReplicas),
	})
	diags.Append(d...)
	data.Status = statusVal
	conds := make([]conditionModel, 0, len(st.Conditions))
	for _, c := range st.Conditions {
		conds = append(
			conds,
			conditionModel{
				Type:    types.StringValue(c.Type),
				Status:  types.StringValue(c.Status),
				Reason:  stringOrNull(c.Reason),
				Message: stringOrNull(c.Message),
			},
		)
	}
	list, d := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: conditionAttrTypes()}, conds)
	diags.Append(d...)
	data.Conditions = list
	return diags
}

// sameVariables reports whether the live variable overrides equal the prior
// value. Read rebuilds the overrides from the object, where every list
// becomes a tuple: a dynamic value of another type is a change Terraform
// plans as an update that shows nothing, after every apply of a group whose
// overrides hold a list(string). Equal values keep the prior one.
func sameVariables(prior types.Dynamic, live map[string]any) bool {
	p, d := dynamicToMap(prior)
	if d.HasError() || p == nil {
		return false
	}
	return subsetEqual(p, live) && subsetEqual(live, p)
}

// drift copies the live values of the configured fields into the model.
func (r *machineDeploymentResource) drift(
	ctx context.Context,
	data *machineDeploymentResourceModel,
	live liveNodeGroup,
) diag.Diagnostics {
	var diags diag.Diagnostics
	if data.Autoscaling.IsNull() && live.Replicas != nil {
		data.Replicas = types.Int64Value(*live.Replicas)
	}
	if live.Version != "" {
		data.Version = types.StringValue(live.Version)
	}
	data.FailureDomain = stringOrNull(live.FailureDomain)
	// Topology entries carry the autoscaler bounds and the rollout too.
	if !data.Autoscaling.IsNull() && live.AutoscalingMin != nil && live.AutoscalingMax != nil {
		av, d := types.ObjectValueFrom(ctx, autoscalingAttrTypes(), autoscalingModel{
			Min: types.Int64Value(*live.AutoscalingMin),
			Max: types.Int64Value(*live.AutoscalingMax),
		})
		diags.Append(d...)
		data.Autoscaling = av
	}
	if !data.Rollout.IsNull() && live.Strategy != "" {
		var r rolloutModel
		diags.Append(data.Rollout.As(ctx, &r, basetypes.ObjectAsOptions{})...)
		r.Strategy = types.StringValue(live.Strategy)
		if live.MaxSurge != nil {
			r.MaxSurge = types.Int64Value(*live.MaxSurge)
		}
		if live.MaxUnavailable != nil {
			r.MaxUnavailable = types.Int64Value(*live.MaxUnavailable)
		}
		rv, d := types.ObjectValueFrom(ctx, rolloutAttrTypes(), r)
		diags.Append(d...)
		data.Rollout = rv
	}
	if !data.Class.IsNull() && live.Class != "" {
		var c nodeGroupClassModel
		diags.Append(data.Class.As(ctx, &c, basetypes.ObjectAsOptions{})...)
		c.Name = types.StringValue(live.Class)
		if !c.Variables.IsNull() && live.Variables != nil &&
			!sameVariables(c.Variables, live.Variables) {
			v, d := dynamicFromMap(live.Variables)
			diags.Append(d...)
			c.Variables = v
		}
		cv, d := types.ObjectValueFrom(ctx, nodeGroupClassAttrTypes(), c)
		diags.Append(d...)
		data.Class = cv
	}
	return diags
}

func (r *machineDeploymentResource) Read(
	ctx context.Context,
	req resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	var data machineDeploymentResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// The identity follows from the state, whatever the read finds.
	resp.Diagnostics.Append(
		setIdentity(
			ctx,
			resp.Identity,
			nodeGroupIdentity(
				data.Namespace,
				types.StringValue(clusterRefName(ctx, data.Cluster)),
				data.Name,
			),
		)...)
	if refConnectionMissing(
		ctx,
		data.Cluster,
		"capi_machine_deployment "+data.ID.ValueString(),
		&resp.Diagnostics,
	) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
		return
	}
	client, cleanup, d := nodeGroupClient(ctx, data.Cluster)
	defer cleanup()
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	facts, cluster, err := r.facts(
		ctx,
		client,
		data.Namespace.ValueString(),
		clusterRefName(ctx, data.Cluster),
	)
	if errors.Is(err, capi.ErrObjectNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading cluster", err.Error())
		return
	}
	mdGVK := k8sschema.GroupVersionKind{
		Group:   "cluster.x-k8s.io",
		Version: facts.CoreVersion,
		Kind:    "MachineDeployment",
	}
	if !data.Class.IsNull() {
		entry := findTopologyEntry(cluster, data.Name.ValueString())
		if entry == nil {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.Append(r.drift(ctx, &data, readLiveTopologyEntry(entry))...)
		list, err := client.List(
			ctx,
			mdGVK,
			data.Namespace.ValueString(),
			fmt.Sprintf(
				"%s=%s,%s=%s",
				clusterNameLabel,
				clusterRefName(ctx, data.Cluster),
				topologyDeploymentLabel,
				data.Name.ValueString(),
			),
		)
		if err != nil {
			resp.Diagnostics.AddError("Reading machine deployment", err.Error())
			return
		}
		var md *unstructured.Unstructured
		if len(list) > 0 {
			md = &list[0]
			live := readLiveMachineDeployment(md)
			if live.Version != "" {
				data.Version = types.StringValue(live.Version)
			}
		}
		resp.Diagnostics.Append(r.fill(ctx, &data, md)...)
	} else {
		md, found, d := readLive(
			ctx,
			client,
			mdGVK,
			data.Namespace.ValueString(),
			data.Name.ValueString(),
		)
		resp.Diagnostics.Append(d...)
		if d.HasError() {
			return
		}
		if !found {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.Append(r.drift(ctx, &data, readLiveMachineDeployment(md))...)
		resp.Diagnostics.Append(r.fill(ctx, &data, md)...)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(
		setIdentity(
			ctx,
			resp.Identity,
			nodeGroupIdentity(
				data.Namespace,
				types.StringValue(clusterRefName(ctx, data.Cluster)),
				data.Name,
			),
		)...)
}

func (r *machineDeploymentResource) Delete(
	ctx context.Context,
	req resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	var data machineDeploymentResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	deleteTimeout, timeoutDiags := data.Timeouts.Delete(ctx, defaultTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
	defer cancel()
	// Deleting a group no update touched since its import: the old manager
	// still owns the topology entry, and removing it would leave it there.
	takeOver, d := takeOverAfterImport(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	if takeOver != nil {
		r.adoptImported(ctx, &data, req.Private, takeOver, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	client, cleanup, d := nodeGroupClient(ctx, data.Cluster)
	defer cleanup()
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	_, timeout, d := objectWaitFromModel(ctx, data.Wait, nodeGroupWaitDefaults)
	resp.Diagnostics.Append(d...)
	facts, _, err := r.facts(
		ctx,
		client,
		data.Namespace.ValueString(),
		clusterRefName(ctx, data.Cluster),
	)
	if errors.Is(err, capi.ErrObjectNotFound) {
		return // the cluster is gone, and the group with it
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading cluster", err.Error())
		return
	}
	in, d := r.inputs(ctx, &data, facts)
	resp.Diagnostics.Append(d...)
	mdGVK := k8sschema.GroupVersionKind{
		Group:   "cluster.x-k8s.io",
		Version: facts.CoreVersion,
		Kind:    "MachineDeployment",
	}
	name := data.Name.ValueString()
	if in.topologyMode() {
		name = data.ObjectName.ValueString()
	}
	if data.ScaleToZero.ValueBool() && name != "" {
		zero := int64(0)
		scaled := in
		scaled.Replicas = &zero
		scaled.AutoscalingMin, scaled.AutoscalingMax = nil, nil
		if in.topologyMode() {
			_, patch := renderTopologyEntry(scaled)
			if _, err := client.WithFieldManager(nodeGroupFieldManager(in.Name)).
				Apply(ctx, patch, true); err != nil {
				resp.Diagnostics.AddError("Scaling to zero", err.Error())
				return
			}
		} else if _, err := client.Apply(ctx, renderMachineDeployment(scaled), false); err != nil {
			resp.Diagnostics.AddError("Scaling to zero", err.Error())
			return
		}
		if err := r.waitZero(ctx, client, mdGVK, in.Namespace, name, timeout); err != nil {
			resp.Diagnostics.AddError("Scaling to zero", err.Error())
			return
		}
	}
	if in.topologyMode() {
		// The topology controller owns the realised MachineDeployment and
		// deletes it once the entry is gone; deleting it here would race a
		// re-creation.
		if _, err := client.WithFieldManager(nodeGroupFieldManager(in.Name)).
			Apply(ctx, renderTopologyRemoval(in), true); err != nil {
			resp.Diagnostics.AddError("Removing topology entry", err.Error())
			return
		}
		if name == "" {
			return
		}
		if err := client.WaitForDeletion(
			ctx,
			mdGVK,
			in.Namespace,
			name,
			capi.WaitOptions{Timeout: timeout},
		); err != nil {
			resp.Diagnostics.AddError("Waiting for machine deployment deletion", err.Error())
		}
		return
	}
	resp.Diagnostics.Append(deleteAndWait(ctx, client, mdGVK, in.Namespace, name, timeout)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// The group's own templates go with it, unless something else still
	// references one (an imported group may share live templates).
	rec, d := loadTemplateRecord(ctx, req.Private)
	resp.Diagnostics.Append(d...)
	templates := append(recordedTemplates(rec.Current), rec.Retired...)
	if len(templates) == 0 {
		return
	}
	kept, err := capi.CollectRetiredTemplates(
		ctx,
		client,
		facts.Catalog,
		in.Namespace,
		templates,
	)
	for _, t := range kept {
		resp.Diagnostics.AddWarning("Template left in place", fmt.Sprintf(
			"%s %s is still referenced by another object.", t.Kind, t.Name))
	}
	if err != nil {
		resp.Diagnostics.AddWarning("Templates left in place", err.Error())
	}
}

// recordedTemplates lists a record's templates in role order.
func recordedTemplates(m map[string]capi.RecordedTemplate) []capi.RecordedTemplate {
	out := make([]capi.RecordedTemplate, 0, len(m))
	for _, role := range sortedKeys(m) {
		out = append(out, m[role])
	}
	return out
}

// waitZero waits for a MachineDeployment to report no replicas.
func (r *machineDeploymentResource) waitZero(
	ctx context.Context,
	client *capi.ObjectClient,
	gvk k8sschema.GroupVersionKind,
	namespace, name string,
	timeout time.Duration,
) error {
	deadline := capi.WaitDeadline(ctx, timeout)
	for {
		md, err := client.Get(ctx, gvk, namespace, name)
		if errors.Is(err, capi.ErrObjectNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if replicas, _, _ := unstructured.NestedInt64(
			md.Object,
			"status",
			"replicas",
		); replicas == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s/%s still has machines after %v", namespace, name, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(capi.PollDelay(5*time.Second, deadline)):
		}
	}
}

// ImportState takes `namespace/cluster/name`.
func (r *machineDeploymentResource) ImportState(
	ctx context.Context,
	req resource.ImportStateRequest,
	resp *resource.ImportStateResponse,
) {
	importedID, d := importID(ctx, req, nodeGroupImportID)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	namespace, clusterName, name, conn, err := parseNodeGroupImportID(importedID)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	parts := []string{namespace, clusterName, name}
	client, cleanup, d := nodeGroupImportClient(ctx, conn, clusterName)
	defer cleanup()
	resp.Diagnostics.Append(d...)
	if d.HasError() {
		return
	}
	ref, d := buildClusterRef(ctx, types.StringValue(clusterName), namespace, conn)
	resp.Diagnostics.Append(d...)
	facts, cluster, err := r.facts(ctx, client, parts[0], parts[1])
	if err != nil {
		resp.Diagnostics.AddError("Reading cluster", err.Error())
		return
	}
	data := machineDeploymentResourceModel{
		ID: types.StringValue(
			strings.Join(parts, "/"),
		),
		Cluster:        ref,
		Namespace:      types.StringValue(parts[0]),
		Name:           types.StringValue(parts[2]),
		Replicas:       types.Int64Null(),
		Autoscaling:    types.ObjectNull(autoscalingAttrTypes()),
		Version:        types.StringNull(),
		Infrastructure: types.ObjectNull(nodeGroupSpecAttrTypes()),
		Bootstrap:      types.ObjectNull(nodeGroupSpecAttrTypes()),
		Class:          types.ObjectNull(nodeGroupClassAttrTypes()),
		FailureDomain:  types.StringNull(),
		Labels:         types.MapNull(types.StringType),
		Annotations:    types.MapNull(types.StringType),
		Rollout: types.ObjectNull(
			rolloutAttrTypes(),
		),
		Deletion:      types.ObjectNull(nodeDeletionAttrTypes()),
		Timeouts:      timeoutsNullValue(),
		Wait:          types.ObjectNull(objectWaitAttrTypes()),
		ScaleToZero:   types.BoolValue(false),
		Manifest:      types.StringNull(),
		LastOperation: lastOperationNull(),
	}
	mdGVK := k8sschema.GroupVersionKind{
		Group:   "cluster.x-k8s.io",
		Version: facts.CoreVersion,
		Kind:    "MachineDeployment",
	}
	if facts.TopologyMode {
		entry := findTopologyEntry(cluster, parts[2])
		if entry == nil {
			resp.Diagnostics.AddError(
				"Machine deployment not found",
				fmt.Sprintf(
					"Cluster %s/%s has no topology entry %q.",
					parts[0],
					parts[1],
					parts[2],
				),
			)
			return
		}
		live := readLiveTopologyEntry(entry)
		resp.Diagnostics.Append(setTopologyImportFields(ctx, &data, live)...)
		// No realised MachineDeployment yet is a state; a failed list (no
		// permission, a timeout) is not, and would import a wrong picture.
		list, err := client.List(
			ctx,
			mdGVK,
			parts[0],
			fmt.Sprintf(
				"%s=%s,%s=%s",
				clusterNameLabel,
				parts[1],
				topologyDeploymentLabel,
				parts[2],
			),
		)
		if err != nil {
			resp.Diagnostics.AddError("Reading machine deployment", err.Error())
			return
		}
		var md *unstructured.Unstructured
		if len(list) > 0 {
			md = &list[0]
			data.Version = stringOrNull(readLiveMachineDeployment(md).Version)
		}
		resp.Diagnostics.Append(r.fill(ctx, &data, md)...)
	} else {
		md, err := client.Get(ctx, mdGVK, parts[0], parts[2])
		if err != nil {
			resp.Diagnostics.AddError("Machine deployment not found", err.Error())
			return
		}
		live := readLiveMachineDeployment(md)
		if live.Replicas != nil {
			data.Replicas = types.Int64Value(*live.Replicas)
		}
		data.Version = stringOrNull(live.Version)
		data.FailureDomain = stringOrNull(live.FailureDomain)
		// The group's templates become its specs, under their live names.
		catalog := facts.Catalog
		rec := &templateRecord{Current: map[string]capi.RecordedTemplate{}}
		for _, t := range []struct {
			role string
			path []string
			into *types.Object
			typ  capi.ProviderType
		}{
			{nodeGroupRoleMachine, []string{"spec", "template", "spec", "infrastructureRef"}, &data.Infrastructure, capi.ProviderTypeInfrastructure},
			{nodeGroupRoleBootstrap, []string{"spec", "template", "spec", "bootstrap", "configRef"}, &data.Bootstrap, capi.ProviderTypeBootstrap},
		} {
			spec, recorded, provider, err := liveTemplate(
				ctx,
				client,
				catalog,
				md,
				parts[0],
				t.path...)
			if err != nil {
				resp.Diagnostics.AddError("Reading the group's templates", err.Error())
				return
			}
			if provider.Type != t.typ {
				resp.Diagnostics.AddError("Reading the group's templates", fmt.Sprintf(
					"%s %s belongs to the %s provider %s, not a %s provider",
					recorded.Kind,
					recorded.Name,
					provider.Type,
					provider.Name,
					t.typ,
				))
				return
			}
			specVal, d := dynamicFromMap(spec)
			resp.Diagnostics.Append(d...)
			v, d := types.ObjectValueFrom(ctx, nodeGroupSpecAttrTypes(), nodeGroupSpecModel{
				Provider: types.StringValue(provider.Name),
				Spec:     specVal,
			})
			resp.Diagnostics.Append(d...)
			*t.into = v
			rec.Current[t.role] = recorded
		}
		resp.Diagnostics.Append(saveTemplateRecord(ctx, resp.Private, rec)...)
		resp.Diagnostics.Append(r.fill(ctx, &data, md)...)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	resp.Diagnostics.Append(
		setIdentity(
			ctx,
			resp.Identity,
			nodeGroupIdentity(
				data.Namespace,
				types.StringValue(clusterRefName(ctx, data.Cluster)),
				data.Name,
			),
		)...)
	resp.Diagnostics.Append(markImported(ctx, resp.Private)...)
}

// adoptImported re-applies the group as the import read it (state) in
// take-over mode: what the update after it drops from the group is then
// removed instead of staying with the manager that applied it before. A
// cluster that is gone leaves nothing to adopt.
func (r *machineDeploymentResource) adoptImported(
	ctx context.Context,
	state *machineDeploymentResourceModel,
	private privateReader,
	takeOver *capi.TakeOverReport,
	diags *diag.Diagnostics,
) {
	client, cleanup, d := nodeGroupClient(ctx, state.Cluster)
	defer cleanup()
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	facts, _, err := r.facts(
		ctx,
		client,
		state.Namespace.ValueString(),
		clusterRefName(ctx, state.Cluster),
	)
	if errors.Is(err, capi.ErrObjectNotFound) {
		return
	}
	if err != nil {
		diags.AddError("Reading cluster", err.Error())
		return
	}
	in, d := r.inputs(ctx, state, facts)
	diags.Append(d...)
	rec, d := loadTemplateRecord(ctx, private)
	diags.Append(d...)
	if diags.HasError() {
		return
	}
	if err := adoptNodeGroup(
		ctx,
		client.WithTakeOver(takeOver),
		facts.Catalog,
		in,
		rec.Current,
	); err != nil {
		diags.AddError("Taking over the imported node group", err.Error())
	}
}

// adoptNodeGroup applies what the group in renders, without forcing: its
// topology entry under the group's own manager, or its templates (under
// their recorded names, resolved through catalog) and MachineDeployment.
func adoptNodeGroup(
	ctx context.Context,
	client *capi.ObjectClient,
	catalog *capi.KindCatalog,
	in nodeGroupInputs,
	recorded map[string]capi.RecordedTemplate,
) error {
	if in.topologyMode() {
		_, entry := renderTopologyEntry(in)
		return reapplyImported(ctx, client.WithFieldManager(nodeGroupFieldManager(in.Name)), entry)
	}
	infra, boot, _, err := nodeGroupTemplates(catalog, &in, recorded)
	if err != nil {
		return fmt.Errorf("rendering the group's templates: %w", err)
	}
	for _, obj := range []*unstructured.Unstructured{&infra, &boot, renderMachineDeployment(in)} {
		if err := reapplyImported(ctx, client, obj); err != nil {
			return err
		}
	}
	return nil
}

// reapplyImported applies an object as an import read it, without forcing:
// a field another manager holds at a different value means the state no
// longer describes the live object.
func reapplyImported(
	ctx context.Context,
	client *capi.ObjectClient,
	obj *unstructured.Unstructured,
) error {
	if _, err := client.Apply(ctx, obj, false); err != nil {
		var status *apierrors.StatusError
		if apierrors.IsConflict(err) && errors.As(err, &status) {
			err = fmt.Errorf(
				"it no longer matches the live object, where other field managers own the "+
					"fields that differ; refresh the state or import it again: %s",
				status.ErrStatus.Message,
			)
		}
		return fmt.Errorf("re-applying the imported %s %s: %w", obj.GetKind(), obj.GetName(), err)
	}
	return nil
}

// UpgradeState takes a node group to version 2: a cluster reference, and
// its own template specs.
func (r *machineDeploymentResource) UpgradeState(context.Context) map[int64]resource.StateUpgrader {
	return nodeGroupUpgraders()
}

// parseNodeGroupImportID parses `namespace/cluster/name[@<context>]`.
func parseNodeGroupImportID(
	id string,
) (namespace, cluster, name string, conn connectionModel, err error) {
	rest, conn, err := splitImportConnection(id)
	if err != nil {
		return "", "", "", conn, err
	}
	parts := strings.Split(strings.TrimSpace(rest), "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", conn, fmt.Errorf(
			"expected namespace/cluster/name[@<context>], got %q",
			id,
		)
	}
	return parts[0], parts[1], parts[2], conn, nil
}

// nodeGroupSpecAttribute is the infrastructure or bootstrap block of a
// direct-mode node group.
func nodeGroupSpecAttribute(desc, providerDesc, specDesc string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Optional:            true,
		Attributes: map[string]schema.Attribute{
			"provider": schema.StringAttribute{MarkdownDescription: providerDesc, Required: true},
			"spec":     schema.DynamicAttribute{MarkdownDescription: specDesc, Optional: true},
		},
	}
}

// setTopologyImportFields fills what an import of a topology entry reads:
// the class with its variable overrides, the autoscaler bounds (replicas
// otherwise), the rollout and the entry's metadata.
func setTopologyImportFields(
	ctx context.Context,
	data *machineDeploymentResourceModel,
	live liveNodeGroup,
) diag.Diagnostics {
	var diags diag.Diagnostics
	vars := types.DynamicNull()
	if len(live.Variables) > 0 {
		v, d := dynamicFromMap(live.Variables)
		diags.Append(d...)
		vars = v
	}
	cv, d := types.ObjectValueFrom(ctx, nodeGroupClassAttrTypes(), nodeGroupClassModel{
		Name:      types.StringValue(live.Class),
		Variables: vars,
	})
	diags.Append(d...)
	data.Class = cv
	switch {
	case live.AutoscalingMin != nil && live.AutoscalingMax != nil:
		av, d := types.ObjectValueFrom(ctx, autoscalingAttrTypes(), autoscalingModel{
			Min: types.Int64Value(*live.AutoscalingMin),
			Max: types.Int64Value(*live.AutoscalingMax),
		})
		diags.Append(d...)
		data.Autoscaling = av
		data.Replicas = types.Int64Null()
	case live.Replicas != nil:
		data.Replicas = types.Int64Value(*live.Replicas)
	}
	if live.Strategy != "" || live.MaxSurge != nil || live.MaxUnavailable != nil {
		r := rolloutModel{
			Strategy:       stringOrNull(live.Strategy),
			MaxSurge:       types.Int64Null(),
			MaxUnavailable: types.Int64Null(),
		}
		if live.MaxSurge != nil {
			r.MaxSurge = types.Int64Value(*live.MaxSurge)
		}
		if live.MaxUnavailable != nil {
			r.MaxUnavailable = types.Int64Value(*live.MaxUnavailable)
		}
		rv, d := types.ObjectValueFrom(ctx, rolloutAttrTypes(), r)
		diags.Append(d...)
		data.Rollout = rv
	}
	if len(live.Labels) > 0 {
		lv, d := types.MapValueFrom(ctx, types.StringType, live.Labels)
		diags.Append(d...)
		data.Labels = lv
	}
	if len(live.Annotations) > 0 {
		av, d := types.MapValueFrom(ctx, types.StringType, live.Annotations)
		diags.Append(d...)
		data.Annotations = av
	}
	data.FailureDomain = stringOrNull(live.FailureDomain)
	return diags
}
