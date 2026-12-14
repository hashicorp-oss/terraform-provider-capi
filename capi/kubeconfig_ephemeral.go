// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	_ ephemeral.EphemeralResource              = &kubeconfigEphemeralResource{}
	_ ephemeral.EphemeralResourceWithConfigure = &kubeconfigEphemeralResource{}
)

// NewKubeconfigEphemeralResource returns the capi_kubeconfig ephemeral resource.
func NewKubeconfigEphemeralResource() ephemeral.EphemeralResource {
	return &kubeconfigEphemeralResource{}
}

// kubeconfigEphemeralResource hands out a workload cluster's kubeconfig for
// the life of a run, without it entering state: the `<name>-kubeconfig`
// Secret Cluster API writes, read through the reference's scoped token.
type kubeconfigEphemeralResource struct {
	pd *providerData
}

// kubeconfigEphemeralModel is the capi_kubeconfig model.
type kubeconfigEphemeralModel struct {
	Cluster              types.Object `tfsdk:"cluster"` // clusterRefModel
	Raw                  types.String `tfsdk:"raw"`
	Host                 types.String `tfsdk:"host"`
	ClusterCACertificate types.String `tfsdk:"cluster_ca_certificate"`
	ClientCertificate    types.String `tfsdk:"client_certificate"`
	ClientKey            types.String `tfsdk:"client_key"`
	Token                types.String `tfsdk:"token"`
}

func (e *kubeconfigEphemeralResource) Metadata(
	_ context.Context,
	req ephemeral.MetadataRequest,
	resp *ephemeral.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_kubeconfig"
}

func (e *kubeconfigEphemeralResource) Schema(
	_ context.Context,
	_ ephemeral.SchemaRequest,
	resp *ephemeral.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A cluster's kubeconfig for the life of a Terraform run, never written to state. `cluster` is a `capi_cluster`'s `ref`. It is read through the reference's scoped token from the `<cluster>-kubeconfig` Secret Cluster API writes, the way `clusterctl get kubeconfig` reads it. Feed `raw` (or `host` and the credentials) to the `kubernetes` or `helm` provider blocks.",
		Attributes: map[string]schema.Attribute{
			"cluster": clusterRefEphemeralAttribute(clusterRefDescription),
			"raw": schema.StringAttribute{
				MarkdownDescription: "The kubeconfig.",
				Computed:            true,
				Sensitive:           true,
			},
			"host": schema.StringAttribute{
				MarkdownDescription: "API server URL of the kubeconfig's current context.",
				Computed:            true,
			},
			"cluster_ca_certificate": schema.StringAttribute{
				MarkdownDescription: "PEM cluster CA certificate.",
				Computed:            true,
			},
			"client_certificate": schema.StringAttribute{
				MarkdownDescription: "PEM client certificate, when the kubeconfig authenticates with one.",
				Computed:            true,
				Sensitive:           true,
			},
			"client_key": schema.StringAttribute{
				MarkdownDescription: "PEM client key, when the kubeconfig authenticates with a certificate.",
				Computed:            true,
				Sensitive:           true,
			},
			"token": schema.StringAttribute{
				MarkdownDescription: "Bearer token, when the kubeconfig authenticates with one.",
				Computed:            true,
				Sensitive:           true,
			},
		},
	}
}

func (e *kubeconfigEphemeralResource) Configure(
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

func (e *kubeconfigEphemeralResource) Open(
	ctx context.Context,
	req ephemeral.OpenRequest,
	resp *ephemeral.OpenResponse,
) {
	var data kubeconfigEphemeralModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ref, opened, cleanup, d := openRef(ctx, data.Cluster)
	defer cleanup()
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	name, namespace := ref.Name.ValueString(), ref.Namespace.ValueString()

	var raw []byte
	{
		applier := capi.NewDynamicApplier()
		secret, err := applier.ReadSecret(
			ctx,
			opened.Cluster,
			namespace,
			name+"-kubeconfig",
		)
		if errors.Is(err, capi.ErrClusterNotFound) {
			resp.Diagnostics.AddError(
				"Kubeconfig not found",
				fmt.Sprintf(
					"Secret %s/%s-kubeconfig does not exist yet: Cluster API writes it once the control plane has initialized. %s",
					namespace,
					name,
					clusterPhaseNote(ctx, opened.Cluster, namespace, name),
				),
			)
			return
		}
		if err != nil {
			resp.Diagnostics.AddError("Reading kubeconfig", err.Error())
			return
		}
		value, ok := secret["value"]
		if !ok || strings.TrimSpace(value) == "" {
			resp.Diagnostics.AddError(
				"Kubeconfig not found",
				fmt.Sprintf(
					"Secret %s/%s-kubeconfig has no `value` key.",
					namespace,
					name,
				),
			)
			return
		}
		raw = []byte(value)
	}

	info, err := capi.ParseKubeconfig(raw)
	if err != nil {
		resp.Diagnostics.AddError("Invalid kubeconfig", err.Error())
		return
	}
	data.Raw = types.StringValue(string(raw))
	data.Host = types.StringValue(info.Server)
	data.ClusterCACertificate = stringOrNull(string(info.CertificateAuthorityData))
	data.ClientCertificate = stringOrNull(string(info.ClientCertificateData))
	data.ClientKey = stringOrNull(string(info.ClientKeyData))
	data.Token = stringOrNull(info.Token)
	resp.Diagnostics.Append(resp.Result.Set(ctx, &data)...)
}

// clusterPhaseNote says where the Cluster name in namespace is: its phase,
// that it does not exist, or why that could not be read.
func clusterPhaseNote(ctx context.Context, cluster *capi.Cluster, namespace, name string) string {
	key := capi.ObjectKey(namespace, name)
	client, err := capi.NewObjectClient(cluster, capi.DefaultFieldManager)
	if err != nil {
		return fmt.Sprintf("The phase of Cluster %s could not be read: %v.", key, err)
	}
	obj, err := client.GetByGroupKind(
		ctx, k8sschema.GroupKind{Group: clusterCoreGroup, Kind: "Cluster"}, namespace, name,
	)
	switch {
	case errors.Is(err, capi.ErrObjectNotFound):
		return fmt.Sprintf("Cluster %s does not exist.", key)
	case err != nil:
		return fmt.Sprintf("The phase of Cluster %s could not be read: %v.", key, err)
	}
	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	if phase == "" {
		phase = "not reported yet"
	}
	return fmt.Sprintf("Cluster %s is in phase %s.", key, phase)
}
