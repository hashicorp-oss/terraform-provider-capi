// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

var (
	_ ephemeral.EphemeralResource              = &clusterSecretEphemeralResource{}
	_ ephemeral.EphemeralResourceWithConfigure = &clusterSecretEphemeralResource{}
)

// NewClusterSecretEphemeralResource returns the capi_cluster_secret ephemeral
// resource.
func NewClusterSecretEphemeralResource() ephemeral.EphemeralResource {
	return &clusterSecretEphemeralResource{}
}

// clusterSecretEphemeralResource hands out one of a cluster's Cluster API
// secrets (`<cluster>-<purpose>`, CAPI's util/secret.Purpose: `kubeconfig`,
// `ca`, a Talos cluster's `talos` and `talosconfig`) for the life of a run,
// without it entering state.
type clusterSecretEphemeralResource struct {
	pd *providerData
}

// clusterSecretEphemeralModel is the capi_cluster_secret model.
type clusterSecretEphemeralModel struct {
	Cluster types.Object `tfsdk:"cluster"` // clusterRefModel
	Purpose types.String `tfsdk:"purpose"`
	Name    types.String `tfsdk:"name"`
	Type    types.String `tfsdk:"type"`
	Data    types.Map    `tfsdk:"data"`
}

// clusterSecretPurpose is a suffix that keeps `<cluster>-<purpose>` a DNS
// subdomain: dot-separated labels of lowercase alphanumerics and hyphens,
// each starting and ending with an alphanumeric.
var clusterSecretPurpose = regexp.MustCompile(
	`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`,
)

func (e *clusterSecretEphemeralResource) Metadata(
	_ context.Context,
	req ephemeral.MetadataRequest,
	resp *ephemeral.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_cluster_secret"
}

func (e *clusterSecretEphemeralResource) Schema(
	_ context.Context,
	_ ephemeral.SchemaRequest,
	resp *ephemeral.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "One of a cluster's Cluster API secrets for the life of a Terraform run, never written to state: the Secret `<cluster>-<purpose>` in the cluster's namespace on the management cluster its `connection` opens, as Cluster API names them (`kubeconfig`, `ca`, `etcd`, `sa`, `proxy`; a Talos cluster's `talos` secrets bundle and `talosconfig`). Use it to hand a cluster's root credentials to other modules or providers without persisting them.",
		Attributes: map[string]schema.Attribute{
			"cluster": clusterRefEphemeralAttribute(clusterRefDescription),
			"purpose": schema.StringAttribute{
				MarkdownDescription: "The Secret name's suffix: the Secret read is `<cluster.name>-<purpose>`, such as `talos`, `talosconfig`, `kubeconfig` or `ca`.",
				Required:            true,
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 253),
					stringvalidator.RegexMatches(
						clusterSecretPurpose,
						"must be lowercase alphanumerics, '-' and '.', starting and ending with an alphanumeric, so that `<cluster>-<purpose>` is a valid Secret name",
					),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "The Secret's name.",
				Computed:            true,
			},
			"type": schema.StringAttribute{
				MarkdownDescription: "The Secret's `type`, such as `cluster.x-k8s.io/secret`.",
				Computed:            true,
			},
			"data": schema.MapAttribute{
				MarkdownDescription: "The Secret's data by key, base64-decoded.",
				Computed:            true,
				Sensitive:           true,
				ElementType:         types.StringType,
			},
		},
	}
}

func (e *clusterSecretEphemeralResource) Configure(
	_ context.Context,
	req ephemeral.ConfigureRequest,
	resp *ephemeral.ConfigureResponse,
) {
	if req.ProviderData == nil {
		return
	}
	pd, ok := req.ProviderData.(*providerData)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Ephemeral Resource Configure Type",
			fmt.Sprintf("Expected *providerData, got: %T.", req.ProviderData),
		)
		return
	}
	e.pd = pd
}

func (e *clusterSecretEphemeralResource) Open(
	ctx context.Context,
	req ephemeral.OpenRequest,
	resp *ephemeral.OpenResponse,
) {
	var data clusterSecretEphemeralModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ref, conn, d := readClusterRef(ctx, data.Cluster)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	cluster := ref.Name.ValueString()
	namespace := ref.Namespace.ValueString()
	if namespace == "" {
		namespace = "default"
	}
	name := cluster + "-" + data.Purpose.ValueString()

	opened, cleanup, err := conn.open(ctx, cluster, time.Hour)
	defer cleanup()
	if err != nil {
		resp.Diagnostics.AddError("Cluster connection", err.Error())
		return
	}
	secret, err := capi.NewDynamicApplier().GetSecret(ctx, opened.Cluster, namespace, name)
	if errors.Is(err, capi.ErrClusterNotFound) {
		resp.Diagnostics.AddError(
			"Secret not found",
			fmt.Sprintf(
				"Secret %s/%s does not exist on the management cluster: the cluster's providers have not created it yet, the cluster lives in another namespace, or its providers keep no %q secret.",
				namespace,
				name,
				data.Purpose.ValueString(),
			),
		)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading Secret "+namespace+"/"+name, err.Error())
		return
	}
	values, d := types.MapValueFrom(ctx, types.StringType, secret.Data)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	data.Name = types.StringValue(name)
	data.Type = types.StringValue(secret.Type)
	data.Data = values
	resp.Diagnostics.Append(resp.Result.Set(ctx, &data)...)
}
