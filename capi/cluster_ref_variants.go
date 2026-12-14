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

// The cluster reference in the schema packages other than resources, with
// the resource attribute's descriptions.

const clusterRefDescription = "The cluster, as `capi_cluster.<name>.ref`, or `{ name, namespace, endpoint, ca_certificate, token }` written by hand for a cluster outside the configuration."

func clusterRefEphemeralAttribute(desc string) eschema.SingleNestedAttribute {
	str := func(desc string, required, sensitive bool) eschema.StringAttribute {
		return eschema.StringAttribute{
			MarkdownDescription: desc,
			Required:            required,
			Optional:            !required,
			Sensitive:           sensitive,
		}
	}
	return eschema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Required:            true,
		Attributes: map[string]eschema.Attribute{
			"name":           str(refNameDescription, true, false),
			"namespace":      str(refNamespaceDescription, false, false),
			"endpoint":       str(refEndpointDescription, true, false),
			"ca_certificate": str(refCADescription, true, false),
			"token":          str(refTokenDescription, true, true),
		},
	}
}

func clusterRefDataSourceAttribute(desc string) dschema.SingleNestedAttribute {
	str := func(desc string, required, sensitive bool) dschema.StringAttribute {
		return dschema.StringAttribute{
			MarkdownDescription: desc,
			Required:            required,
			Optional:            !required,
			Sensitive:           sensitive,
		}
	}
	return dschema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Required:            true,
		Attributes: map[string]dschema.Attribute{
			"name":           str(refNameDescription, true, false),
			"namespace":      str(refNamespaceDescription, false, false),
			"endpoint":       str(refEndpointDescription, true, false),
			"ca_certificate": str(refCADescription, true, false),
			"token":          str(refTokenDescription, true, true),
		},
	}
}

// clusterRefActionAttribute is the reference in an action schema, which
// cannot mark attributes sensitive.
func clusterRefActionAttribute(desc string) aschema.SingleNestedAttribute {
	str := func(desc string, required bool) aschema.StringAttribute {
		return aschema.StringAttribute{
			MarkdownDescription: desc,
			Required:            required,
			Optional:            !required,
		}
	}
	return aschema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Required:            true,
		Attributes: map[string]aschema.Attribute{
			"name":           str(refNameDescription, true),
			"namespace":      str(refNamespaceDescription, false),
			"endpoint":       str(refEndpointDescription, true),
			"ca_certificate": str(refCADescription, true),
			"token":          str(refTokenDescription, true),
		},
	}
}

// buildClusterRef assembles a cluster reference, as imports write it: the
// endpoint capi_cluster's ref carries (importedRefEndpoint), and the CA
// certificate and token of the cluster's token Secret, read through the
// import's connection. Before capi_cluster has created that Secret the
// token is null: Read keeps the state with a warning (refConnectionMissing)
// until an apply records the configured reference.
func buildClusterRef(
	ctx context.Context,
	name types.String,
	namespace string,
	conn connectionModel,
) (types.Object, diag.Diagnostics) {
	var diags diag.Diagnostics
	endpoint, ca, token := types.StringNull(), types.StringNull(), types.StringNull()
	if !name.IsNull() && name.ValueString() != "" {
		e, c, tok := importedRefConnection(ctx, conn, namespace, name.ValueString())
		endpoint, ca, token = stringOrNull(e), stringOrNull(c), stringOrNull(tok)
	}
	ref, d := types.ObjectValue(clusterRefAttrTypes(), map[string]attr.Value{
		"name":           name,
		"namespace":      types.StringValue(namespace),
		"endpoint":       endpoint,
		"ca_certificate": ca,
		"token":          token,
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

// refConnectionMissing reports a reference that cannot connect yet: one
// upgraded from an older shape, or imported before capi_cluster created
// the cluster's token. Read keeps the state with a warning until the next
// apply records the configured reference.
func refConnectionMissing(
	ctx context.Context,
	ref types.Object,
	what string,
	diags *diag.Diagnostics,
) bool {
	missing := ref.IsNull() || ref.IsUnknown()
	if !missing {
		var m clusterRefModel
		d := ref.As(ctx, &m, basetypes.ObjectAsOptions{})
		missing = d.HasError() || !known(m.Endpoint) || !known(m.Token)
	}
	if missing {
		diags.AddWarning("No connection recorded", fmt.Sprintf(
			"No cluster token recorded for %s; the next apply records it.", what))
	}
	return missing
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
// cluster name (or absent) into a cluster reference that cannot connect
// yet: {name, namespace (the resource's own), endpoint, ca_certificate and
// token null}.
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
		"name":           name,
		"namespace":      namespace,
		"endpoint":       nullJSON,
		"ca_certificate": nullJSON,
		"token":          nullJSON,
	})
	if err != nil {
		return nil, err
	}
	state["cluster"] = ref
	return json.Marshal(state)
}

// upgradeRefConnectionJSON rewrites raw state whose `cluster` reference
// carried a `connection` (schema 1) into one that carries the scoped token
// (schema 2): the connection goes, endpoint, ca_certificate and token are
// null until the next apply records the configured reference.
func upgradeRefConnectionJSON(raw []byte) ([]byte, error) {
	var state map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("decoding state: %w", err)
	}
	cluster, ok := state["cluster"]
	if !ok || len(cluster) == 0 || string(cluster) == "null" {
		return raw, nil
	}
	var ref map[string]json.RawMessage
	if err := json.Unmarshal(cluster, &ref); err != nil {
		return nil, fmt.Errorf("decoding cluster: %w", err)
	}
	delete(ref, "connection")
	for _, k := range []string{"endpoint", "ca_certificate", "token"} {
		if _, ok := ref[k]; !ok {
			ref[k] = nullJSON
		}
	}
	out, err := json.Marshal(ref)
	if err != nil {
		return nil, err
	}
	state["cluster"] = out
	return json.Marshal(state)
}

// clusterRefUpgraders upgrades a version-0 state whose `cluster` was a
// name (or absent), and a version-1 state whose reference carried a
// connection, to the reference with a scoped token.
func clusterRefUpgraders() map[int64]resource.StateUpgrader {
	return map[int64]resource.StateUpgrader{
		0: rawJSONUpgrader(0, upgradeClusterNameToRefJSON),
		1: rawJSONUpgrader(1, upgradeRefConnectionJSON),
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
