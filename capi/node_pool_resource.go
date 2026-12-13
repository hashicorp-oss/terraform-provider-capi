// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

var (
	_ resource.Resource                   = &nodePoolResource{}
	_ resource.ResourceWithIdentity       = &nodePoolResource{}
	_ resource.ResourceWithConfigure      = &nodePoolResource{}
	_ resource.ResourceWithValidateConfig = &nodePoolResource{}
)

// NewNodePoolResource returns the capi_node_pool resource.
func NewNodePoolResource() resource.Resource {
	return &nodePoolResource{}
}

// nodePoolResource is a pool of worker machines of a cluster the way
// aws_eks_node_group is one of an EKS cluster: its worker class on the
// cluster's ClusterClass, its templates, its machines' Hardware and BMC
// Secrets, and its topology entry, all under its own field manager.
type nodePoolResource struct {
	pd *providerData
}

func (r *nodePoolResource) Metadata(
	_ context.Context,
	req resource.MetadataRequest,
	resp *resource.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_node_pool"
}

// IdentitySchema implements [resource.ResourceWithIdentity].
func (r *nodePoolResource) IdentitySchema(
	_ context.Context,
	_ resource.IdentitySchemaRequest,
	resp *resource.IdentitySchemaResponse,
) {
	resp.IdentitySchema = nodeGroupIdentitySchema()
}

func (r *nodePoolResource) Schema(
	ctx context.Context,
	_ resource.SchemaRequest,
	resp *resource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		Version:             0,
		MarkdownDescription: "A pool of worker machines of a `capi_cluster`, the way `aws_eks_node_group` is one of an EKS cluster. The pool renders its worker class on the cluster's ClusterClass, its machine and bootstrap templates, the Hardware and BMC Secret of each of its `machines`, and its topology entry, each under the pool's own field manager, so the cluster and other pools never touch them. The cluster's stack decides what the class and templates are; the pool states only which boards it takes and how many. `replicas` and `autoscaling` are exclusive. Import with `namespace/cluster/entry[@<context>]`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"cluster": clusterRefInputAttribute(
				"The cluster the pool belongs to: `capi_cluster.<name>.ref`.",
			),
			"name": schema.StringAttribute{
				MarkdownDescription: "Pool name: the topology entry's.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"class": schema.StringAttribute{
				MarkdownDescription: "Worker class name on the cluster's ClusterClass; defaults to `name`. `" + capi.PlaceholderWorkerClass + "` is the stack's and is refused.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					classDefaultsToName(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"variant": schema.StringAttribute{
				MarkdownDescription: "Hardware variant the pool selects (`tinkerbell.org/variant`), and the default of its machines'.",
				Optional:            true,
			},
			"allow_discovered": schema.BoolAttribute{
				MarkdownDescription: "Also take auto-discovered Hardware that has no role yet.",
				Optional:            true,
			},
			"machines": machinesAttribute(
				"Machines the pool owns, by name: a Hardware and BMC Secret each, labelled for the pool's worker class.",
			),
			"talos": schema.SingleNestedAttribute{
				MarkdownDescription: "Talos overrides for this pool's machines, on its topology entry.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"image": talosImageAttribute(
						"Image Factory schematic for this pool, replacing the cluster's.",
					),
					"config_patches": schema.ListAttribute{
						MarkdownDescription: "Strategic merge patches of the workers' machine configuration, as YAML.",
						Optional:            true,
						ElementType:         types.StringType,
					},
				},
			},
			"replicas": schema.Int64Attribute{
				MarkdownDescription: "Desired machines. Exclusive with `autoscaling`.",
				Optional:            true,
			},
			"autoscaling": schema.SingleNestedAttribute{
				MarkdownDescription: "Let the cluster autoscaler own the count between `min` and `max`.",
				Optional:            true,
				Attributes: map[string]schema.Attribute{
					"min": schema.Int64Attribute{Required: true},
					"max": schema.Int64Attribute{Required: true},
				},
			},
			"rollout": schema.SingleNestedAttribute{
				MarkdownDescription: "Rollout strategy of the pool's MachineDeployment.",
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
			"health_check": healthCheckAttribute(
				"The pool's machine health check (defaults: 30m timeouts, one machine replaced at a time, none while more than one is unhealthy).",
			),
			"deletion": deletionAttribute("The pool's machine deletion bounds."),
			"overrides": schema.DynamicAttribute{
				MarkdownDescription: "RFC 7396 merge patches applied last to the pool's templates: `machine_template`, `config_template`.",
				Optional:            true,
			},
			"object_name": schema.StringAttribute{
				MarkdownDescription: "Name of the MachineDeployment the topology controller realised.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"timeouts": timeouts.Attributes(
				ctx,
				timeouts.Opts{Create: true, Update: true, Delete: true},
			),
		},
	}
}

// ValidateConfig refuses what the schema cannot: the placeholder worker
// class, and replicas with autoscaling.
func (r *nodePoolResource) ValidateConfig(
	ctx context.Context,
	req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse,
) {
	var m nodePoolResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	class, classPath := m.Class, path.Root("class")
	if class.IsNull() {
		class, classPath = m.Name, path.Root("name")
	}
	if !class.IsUnknown() && class.ValueString() == capi.PlaceholderWorkerClass {
		resp.Diagnostics.AddAttributeError(
			classPath,
			"Reserved worker class",
			fmt.Sprintf(
				"The worker class %q is the stack's placeholder, which keeps the class's worker patches valid while the cluster has no pool. Name the pool's class otherwise (class defaults to name).",
				capi.PlaceholderWorkerClass,
			),
		)
	}
	if !m.Autoscaling.IsNull() && !m.Autoscaling.IsUnknown() {
		if !m.Replicas.IsNull() {
			resp.Diagnostics.AddAttributeError(
				path.Root("autoscaling"),
				"Conflicting replica counts",
				"replicas and autoscaling are exclusive: with autoscaling the cluster autoscaler owns the count.",
			)
		}
		var a autoscalingModel
		resp.Diagnostics.Append(m.Autoscaling.As(ctx, &a, basetypes.ObjectAsOptions{})...)
		if !a.Min.IsUnknown() && !a.Max.IsUnknown() && a.Min.ValueInt64() > a.Max.ValueInt64() {
			resp.Diagnostics.AddAttributeError(
				path.Root("autoscaling").AtName("min"),
				"Invalid autoscaling range",
				fmt.Sprintf("min (%d) is above max (%d).", a.Min.ValueInt64(), a.Max.ValueInt64()),
			)
		}
	}
}

func (r *nodePoolResource) Configure(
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

// errPoolNotBuilt is the apply path until it is built (build plan Task 10).
const errPoolNotBuilt = "capi_node_pool cannot apply yet: this build has its schema only."

func (r *nodePoolResource) Create(
	_ context.Context,
	_ resource.CreateRequest,
	resp *resource.CreateResponse,
) {
	resp.Diagnostics.AddError("Not implemented", errPoolNotBuilt)
}

func (r *nodePoolResource) Read(
	_ context.Context,
	_ resource.ReadRequest,
	resp *resource.ReadResponse,
) {
	resp.Diagnostics.AddError("Not implemented", errPoolNotBuilt)
}

func (r *nodePoolResource) Update(
	_ context.Context,
	_ resource.UpdateRequest,
	resp *resource.UpdateResponse,
) {
	resp.Diagnostics.AddError("Not implemented", errPoolNotBuilt)
}

func (r *nodePoolResource) Delete(
	_ context.Context,
	_ resource.DeleteRequest,
	resp *resource.DeleteResponse,
) {
	resp.Diagnostics.AddError("Not implemented", errPoolNotBuilt)
}

// classDefaultsToName plans class as the configured name when the
// configuration sets none.
func classDefaultsToName() planmodifier.String { return classDefaultModifier{} }

type classDefaultModifier struct{}

func (classDefaultModifier) Description(context.Context) string {
	return "Defaults to name."
}

func (m classDefaultModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (classDefaultModifier) PlanModifyString(
	ctx context.Context,
	req planmodifier.StringRequest,
	resp *planmodifier.StringResponse,
) {
	if !req.ConfigValue.IsNull() {
		return
	}
	var name types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("name"), &name)...)
	resp.PlanValue = name
}
