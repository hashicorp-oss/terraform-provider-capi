// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"fmt"

	aschema "github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	dschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	eschema "github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// The cluster reference in the schema packages other than resources. They
// share kubernetesFields and the resource attribute's descriptions.

const clusterRefDescription = "The cluster, as `capi_cluster.<name>.ref`, or `{ name, namespace, connection }` written by hand for a cluster outside the configuration."

func clusterRefEphemeralAttribute(desc string) eschema.SingleNestedAttribute {
	kube := map[string]eschema.Attribute{}
	for _, f := range kubernetesFields {
		switch f.kind {
		case "bool":
			kube[f.name] = eschema.BoolAttribute{MarkdownDescription: f.description, Optional: true}
		case "list":
			kube[f.name] = eschema.ListAttribute{
				MarkdownDescription: f.description,
				Optional:            true,
				ElementType:         types.StringType,
			}
		default:
			kube[f.name] = eschema.StringAttribute{
				MarkdownDescription: f.description,
				Optional:            true,
				Sensitive:           f.sensitive,
			}
		}
	}
	return eschema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Required:            true,
		Attributes: map[string]eschema.Attribute{
			"name": eschema.StringAttribute{
				MarkdownDescription: "Name of the Cluster.",
				Required:            true,
			},
			"namespace": eschema.StringAttribute{
				MarkdownDescription: "Namespace of the Cluster. Default `default`.",
				Optional:            true,
			},
			"connection": eschema.SingleNestedAttribute{
				MarkdownDescription: "How to reach the cluster that manages it.",
				Required:            true,
				Sensitive:           true,
				Attributes: map[string]eschema.Attribute{
					"kubeconfig": eschema.StringAttribute{
						MarkdownDescription: "Kubeconfig content.",
						Optional:            true,
						Sensitive:           true,
					},
					"kubernetes": eschema.SingleNestedAttribute{
						MarkdownDescription: "Kubernetes connection.",
						Optional:            true,
						Attributes:          kube,
					},
					"endpoint": eschema.StringAttribute{
						MarkdownDescription: "Endpoint of a cluster that manages itself.",
						Optional:            true,
					},
					"secrets": eschema.MapAttribute{
						MarkdownDescription: "Root secrets of a cluster that manages itself.",
						Optional:            true,
						Sensitive:           true,
						ElementType:         types.StringType,
					},
					"secrets_cluster": eschema.StringAttribute{
						MarkdownDescription: "The self-managed cluster endpoint and secrets belong to. Default the referenced cluster.",
						Optional:            true,
					},
				},
			},
		},
	}
}

func clusterRefDataSourceAttribute(desc string) dschema.SingleNestedAttribute {
	kube := map[string]dschema.Attribute{}
	for _, f := range kubernetesFields {
		switch f.kind {
		case "bool":
			kube[f.name] = dschema.BoolAttribute{MarkdownDescription: f.description, Optional: true}
		case "list":
			kube[f.name] = dschema.ListAttribute{
				MarkdownDescription: f.description,
				Optional:            true,
				ElementType:         types.StringType,
			}
		default:
			kube[f.name] = dschema.StringAttribute{
				MarkdownDescription: f.description,
				Optional:            true,
				Sensitive:           f.sensitive,
			}
		}
	}
	return dschema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Required:            true,
		Attributes: map[string]dschema.Attribute{
			"name": dschema.StringAttribute{
				MarkdownDescription: "Name of the Cluster.",
				Required:            true,
			},
			"namespace": dschema.StringAttribute{
				MarkdownDescription: "Namespace of the Cluster. Default `default`.",
				Optional:            true,
			},
			"connection": dschema.SingleNestedAttribute{
				MarkdownDescription: "How to reach the cluster that manages it.",
				Required:            true,
				Sensitive:           true,
				Attributes: map[string]dschema.Attribute{
					"kubeconfig": dschema.StringAttribute{
						MarkdownDescription: "Kubeconfig content.",
						Optional:            true,
						Sensitive:           true,
					},
					"kubernetes": dschema.SingleNestedAttribute{
						MarkdownDescription: "Kubernetes connection.",
						Optional:            true,
						Attributes:          kube,
					},
					"endpoint": dschema.StringAttribute{
						MarkdownDescription: "Endpoint of a cluster that manages itself.",
						Optional:            true,
					},
					"secrets": dschema.MapAttribute{
						MarkdownDescription: "Root secrets of a cluster that manages itself.",
						Optional:            true,
						Sensitive:           true,
						ElementType:         types.StringType,
					},
					"secrets_cluster": dschema.StringAttribute{
						MarkdownDescription: "The self-managed cluster endpoint and secrets belong to. Default the referenced cluster.",
						Optional:            true,
					},
				},
			},
		},
	}
}

// clusterRefActionAttribute is the reference in an action schema, which
// cannot mark attributes sensitive.
func clusterRefActionAttribute(desc string) aschema.SingleNestedAttribute {
	kube := map[string]aschema.Attribute{}
	for _, f := range kubernetesFields {
		switch f.kind {
		case "bool":
			kube[f.name] = aschema.BoolAttribute{MarkdownDescription: f.description, Optional: true}
		case "list":
			kube[f.name] = aschema.ListAttribute{
				MarkdownDescription: f.description,
				Optional:            true,
				ElementType:         types.StringType,
			}
		default:
			kube[f.name] = aschema.StringAttribute{
				MarkdownDescription: f.description,
				Optional:            true,
			}
		}
	}
	return aschema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Required:            true,
		Attributes: map[string]aschema.Attribute{
			"name": aschema.StringAttribute{
				MarkdownDescription: "Name of the Cluster.",
				Required:            true,
			},
			"namespace": aschema.StringAttribute{
				MarkdownDescription: "Namespace of the Cluster. Default `default`.",
				Optional:            true,
			},
			"connection": aschema.SingleNestedAttribute{
				MarkdownDescription: "How to reach the cluster that manages it.",
				Required:            true,
				Attributes: map[string]aschema.Attribute{
					"kubeconfig": aschema.StringAttribute{
						MarkdownDescription: "Kubeconfig content.",
						Optional:            true,
					},
					"kubernetes": aschema.SingleNestedAttribute{
						MarkdownDescription: "Kubernetes connection.",
						Optional:            true,
						Attributes:          kube,
					},
					"endpoint": aschema.StringAttribute{
						MarkdownDescription: "Endpoint of a cluster that manages itself.",
						Optional:            true,
					},
					"secrets": aschema.MapAttribute{
						MarkdownDescription: "Root secrets of a cluster that manages itself.",
						Optional:            true,
						ElementType:         types.StringType,
					},
					"secrets_cluster": aschema.StringAttribute{
						MarkdownDescription: "The self-managed cluster endpoint and secrets belong to. Default the referenced cluster.",
						Optional:            true,
					},
				},
			},
		},
	}
}

// buildClusterRef assembles a cluster reference, as imports write it: the
// connection the import ran on, or the one capi_cluster's ref carries for a
// cluster that manages itself (importedConnection).
func buildClusterRef(
	ctx context.Context,
	name types.String,
	namespace string,
	conn connectionModel,
) (types.Object, diag.Diagnostics) {
	// As capi_cluster's ref carries it for a cluster that manages itself.
	conn = importedConnection(ctx, conn, namespace, name.ValueString())
	connObj, diags := types.ObjectValueFrom(ctx, connectionAttrTypes(), conn)
	if diags.HasError() {
		return types.ObjectNull(clusterRefAttrTypes()), diags
	}
	ref, d := types.ObjectValue(clusterRefAttrTypes(), map[string]attr.Value{
		"name":       name,
		"namespace":  types.StringValue(namespace),
		"connection": connObj,
	})
	diags.Append(d...)
	return ref, diags
}

// importClient opens an import's connection as an object client. The
// cleanup is never nil.
func importClient(
	ctx context.Context,
	conn connectionModel,
	clusterName string,
) (*capi.ObjectClient, func(), diag.Diagnostics) {
	var diags diag.Diagnostics
	opened, cleanup, err := conn.open(ctx, clusterName, derivedCredentialTTL(ctx))
	if err != nil {
		diags.AddError("Cluster connection", err.Error())
		return nil, cleanup, diags
	}
	client, err := capi.NewObjectClient(opened.Cluster, capi.DefaultFieldManager)
	if err != nil {
		cleanup()
		diags.AddError("Cluster connection", err.Error())
		return nil, func() {}, diags
	}
	return client, cleanup, diags
}

// refConnectionMissing reports a reference upgraded from a bare cluster
// name: it records no connection, so Read keeps the state with a warning
// until the next apply records the configured one.
func refConnectionMissing(
	ctx context.Context,
	ref types.Object,
	what string,
	diags *diag.Diagnostics,
) bool {
	if ref.IsNull() || ref.IsUnknown() {
		diags.AddWarning("No connection recorded", fmt.Sprintf(
			"No connection recorded for %s; the next apply records it.", what))
		return true
	}
	var m clusterRefModel
	if d := ref.As(ctx, &m, basetypes.ObjectAsOptions{}); d.HasError() || m.Connection.IsNull() {
		diags.AddWarning("No connection recorded", fmt.Sprintf(
			"No connection recorded for %s; the next apply records it.", what))
		return true
	}
	return false
}

// clusterRefName is the reference's cluster name ("" when unknown or null).
func clusterRefName(ctx context.Context, ref types.Object) string {
	if ref.IsNull() || ref.IsUnknown() {
		return ""
	}
	var m clusterRefModel
	if d := ref.As(ctx, &m, basetypes.ObjectAsOptions{}); d.HasError() {
		return ""
	}
	return m.Name.ValueString()
}

// clusterRefNamespace is the reference's namespace, "default" when unset,
// "" when the reference is unknown or null.
func clusterRefNamespace(ctx context.Context, ref types.Object) string {
	if ref.IsNull() || ref.IsUnknown() {
		return ""
	}
	var m clusterRefModel
	if d := ref.As(ctx, &m, basetypes.ObjectAsOptions{}); d.HasError() {
		return ""
	}
	if m.Namespace.IsNull() || m.Namespace.IsUnknown() || m.Namespace.ValueString() == "" {
		return "default"
	}
	return m.Namespace.ValueString()
}

// upgradeClusterNameToRefJSON rewrites raw state whose `cluster` was a
// cluster name (or absent) into a cluster reference without a connection:
// {name, namespace (the resource's own), connection: null}.
func upgradeClusterNameToRefJSON(raw []byte) ([]byte, error) {
	var state map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("decoding state: %w", err)
	}
	name, ok := state["cluster"]
	if !ok || len(name) == 0 || string(name) == "null" {
		state["cluster"] = nullJSON
		return json.Marshal(state)
	}
	namespace := state["namespace"]
	if len(namespace) == 0 {
		namespace = nullJSON
	}
	ref, err := json.Marshal(map[string]json.RawMessage{
		"name":       name,
		"namespace":  namespace,
		"connection": nullJSON,
	})
	if err != nil {
		return nil, err
	}
	state["cluster"] = ref
	return json.Marshal(state)
}

// clusterRefUpgraders upgrades a version-0 state whose `cluster` was a
// name (or absent) to a reference.
func clusterRefUpgraders() map[int64]resource.StateUpgrader {
	return map[int64]resource.StateUpgrader{
		0: rawJSONUpgrader(0, upgradeClusterNameToRefJSON),
	}
}

// namespaceFromClusterRef plans a computed namespace as the referenced
// cluster's (CAPI keeps a cluster's objects in its namespace).
func namespaceFromClusterRef() planmodifier.String {
	return namespaceFromRef{}
}

type namespaceFromRef struct{}

func (namespaceFromRef) Description(context.Context) string {
	return "The referenced cluster's namespace."
}

func (m namespaceFromRef) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (namespaceFromRef) PlanModifyString(
	ctx context.Context,
	req planmodifier.StringRequest,
	resp *planmodifier.StringResponse,
) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var ref types.Object
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("cluster"), &ref)...)
	if ref.IsNull() {
		return
	}
	if ref.IsUnknown() {
		resp.PlanValue = types.StringUnknown()
		return
	}
	var m clusterRefModel
	resp.Diagnostics.Append(ref.As(ctx, &m, basetypes.ObjectAsOptions{})...)
	switch {
	case m.Namespace.IsUnknown():
		resp.PlanValue = types.StringUnknown()
	case m.Namespace.IsNull() || m.Namespace.ValueString() == "":
		resp.PlanValue = types.StringValue("default")
	default:
		resp.PlanValue = m.Namespace
	}
}
