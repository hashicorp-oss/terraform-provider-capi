// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/client-go/tools/clientcmd"
)

// A cluster reference is how every resource other than capi_cluster reaches
// a cluster: `cluster = capi_cluster.<x>.ref`, or the same object written by
// hand for a cluster outside the configuration. It carries the cluster's
// identity and the stable inputs of a connection to the cluster that manages
// it, never a kubeconfig that expires: each operation opens its own
// connection from them.

// clusterRefModel is a cluster reference.
type clusterRefModel struct {
	Name       types.String `tfsdk:"name"`
	Namespace  types.String `tfsdk:"namespace"`
	Connection types.Object `tfsdk:"connection"`
}

// connectionModel is how to reach the cluster that manages the referenced
// cluster: kubeconfig content, a kubernetes block (a kubeconfig file and
// context, or a host and credentials), or the cluster's own endpoint and
// root secrets for a cluster that manages itself.
type connectionModel struct {
	Kubeconfig types.String `tfsdk:"kubeconfig"`
	Kubernetes types.Object `tfsdk:"kubernetes"`
	Endpoint   types.String `tfsdk:"endpoint"`
	Secrets    types.Map    `tfsdk:"secrets"`
	// SecretsCluster names the cluster whose root secrets these are (they
	// are keyed by its name), when not the referenced cluster: a cluster
	// managed by a self-managed one carries its manager's connection.
	SecretsCluster types.String `tfsdk:"secrets_cluster"`
}

// errNoClusterConnection is returned by connectionModel.open when the
// connection names nothing to connect to.
var errNoClusterConnection = errors.New(
	"cluster.connection names no cluster: set kubeconfig, kubernetes, or endpoint and secrets",
)

func clusterRefAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"name":       types.StringType,
		"namespace":  types.StringType,
		"connection": types.ObjectType{AttrTypes: connectionAttrTypes()},
	}
}

func connectionAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"kubeconfig":      types.StringType,
		"kubernetes":      types.ObjectType{AttrTypes: kubernetesConfigAttrTypes()},
		"endpoint":        types.StringType,
		"secrets":         types.MapType{ElemType: types.StringType},
		"secrets_cluster": types.StringType,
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

// connectionResourceAttributes is the connection object's attributes in a
// resource schema.
func connectionResourceAttributes(computed bool) map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"kubeconfig": schema.StringAttribute{
			MarkdownDescription: "Kubeconfig content of the managing cluster.",
			Optional:            !computed,
			Computed:            computed,
			Sensitive:           true,
		},
		"kubernetes": schema.SingleNestedAttribute{
			MarkdownDescription: "Kubernetes connection to the managing cluster, with the attributes of the `kubernetes` provider: `config_path`/`config_paths` with `config_context*`, or `host` with a token, a client certificate or basic auth.",
			Optional:            !computed,
			Computed:            computed,
			Attributes:          kubernetesResourceAttributes(computed),
		},
		"endpoint": schema.StringAttribute{
			MarkdownDescription: "API endpoint of a cluster that manages itself; with `secrets`, each operation derives a short-lived admin credential.",
			Optional:            !computed,
			Computed:            computed,
		},
		"secrets": schema.MapAttribute{
			MarkdownDescription: "Root secrets of a cluster that manages itself (`capi_cluster.provider_secrets`), keyed `<secret>/<key>`.",
			ElementType:         types.StringType,
			Optional:            !computed,
			Computed:            computed,
			Sensitive:           true,
		},
		"secrets_cluster": schema.StringAttribute{
			MarkdownDescription: "The self-managed cluster `endpoint` and `secrets` belong to. Default the referenced cluster.",
			Optional:            !computed,
			Computed:            computed,
		},
	}
}

// clusterRefInputAttribute is the `cluster` attribute of a resource that
// builds from a cluster: typically `capi_cluster.<x>.ref`.
// clusterRefUsage and clusterRefChanges end the description of a cluster
// reference: how to set one, and what a change to it does on the object
// resources (timeouts_only.go).
const (
	clusterRefUsage   = " Set it to `capi_cluster.<name>.ref`, or write `{ name, namespace, connection }` for a cluster outside the configuration."
	clusterRefChanges = " A change of `name` or `namespace` replaces the resource; a change of `connection` does not, and when nothing else changes the update only records it: nothing is contacted, applied or waited for, and the computed attributes stay as they are. A connection not known until apply (its cluster is being created) applies the object to it."
)

func clusterRefInputAttribute(desc string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: desc + clusterRefUsage + clusterRefChanges,
		Required:            true,
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "Name of the Cluster.",
				Required:            true,
			},
			"namespace": schema.StringAttribute{
				MarkdownDescription: "Namespace of the Cluster. Default `default`.",
				Optional:            true,
			},
			"connection": schema.SingleNestedAttribute{
				MarkdownDescription: "How to reach the cluster that manages it. Exactly one of `kubeconfig`, `kubernetes`, or `endpoint` with `secrets`.",
				Required:            true,
				Sensitive:           true,
				Attributes:          connectionResourceAttributes(false),
			},
		},
		PlanModifiers: []planmodifier.Object{clusterRefRequiresReplace()},
	}
}

// clusterRefComputedAttribute is capi_cluster's exported `ref`.
func clusterRefComputedAttribute(desc string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Computed:            true,
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "Name of the Cluster.",
				Computed:            true,
			},
			"namespace": schema.StringAttribute{
				MarkdownDescription: "Namespace of the Cluster.",
				Computed:            true,
			},
			"connection": schema.SingleNestedAttribute{
				MarkdownDescription: "How to reach the cluster that manages it.",
				Computed:            true,
				Sensitive:           true,
				Attributes:          connectionResourceAttributes(true),
			},
		},
	}
}

// clusterRefRequiresReplace replaces the resource when the referenced
// cluster's name or namespace changes; a connection change is in place. An
// entirely unknown reference (the cluster is being created) is no reason to
// replace; a known reference with an unknown name or namespace is.
func clusterRefRequiresReplace() planmodifier.Object {
	return clusterRefReplace{}
}

type clusterRefReplace struct{}

func (clusterRefReplace) Description(context.Context) string {
	return "Replaces the resource when the referenced cluster's name or namespace changes."
}

func (m clusterRefReplace) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (clusterRefReplace) PlanModifyObject(
	ctx context.Context,
	req planmodifier.ObjectRequest,
	resp *planmodifier.ObjectResponse,
) {
	if req.StateValue.IsNull() || req.PlanValue.IsNull() || req.PlanValue.IsUnknown() {
		return
	}
	state, plan := req.StateValue.Attributes(), req.PlanValue.Attributes()
	for _, key := range []string{"name", "namespace"} {
		p, s := plan[key], state[key]
		// A null state value is an imported gap, not a change.
		if p == nil || s == nil || s.IsNull() {
			continue
		}
		if p.IsUnknown() || !p.Equal(s) {
			resp.RequiresReplace = true
			return
		}
	}
}

// readClusterRef decodes a cluster reference. The namespace defaults to
// "default"; a null connection decodes as all-null (open then says so).
func readClusterRef(
	ctx context.Context,
	v types.Object,
) (clusterRefModel, connectionModel, diag.Diagnostics) {
	var (
		diags diag.Diagnostics
		ref   clusterRefModel
		conn  = connectionModel{
			Kubeconfig:     types.StringNull(),
			Kubernetes:     types.ObjectNull(kubernetesConfigAttrTypes()),
			Endpoint:       types.StringNull(),
			Secrets:        types.MapNull(types.StringType),
			SecretsCluster: types.StringNull(),
		}
	)
	switch {
	case v.IsUnknown():
		diags.AddAttributeError(path.Root("cluster"), "Cluster reference",
			"The cluster reference is not known yet: the cluster it names is still being created.")
		return ref, conn, diags
	case v.IsNull():
		diags.AddAttributeError(path.Root("cluster"), "Cluster reference",
			"The cluster reference is null: the cluster it names has not finished being created.")
		return ref, conn, diags
	}
	diags.Append(v.As(ctx, &ref, basetypes.ObjectAsOptions{})...)
	if diags.HasError() {
		return ref, conn, diags
	}
	if ref.Namespace.IsNull() || ref.Namespace.ValueString() == "" {
		ref.Namespace = types.StringValue("default")
	}
	switch {
	case ref.Connection.IsUnknown():
		diags.AddAttributeError(path.Root("cluster").AtName("connection"), "Cluster reference",
			"The cluster reference's connection is not known yet.")
	case !ref.Connection.IsNull():
		diags.Append(ref.Connection.As(ctx, &conn, basetypes.ObjectAsOptions{})...)
	}
	return ref, conn, diags
}

// open connects to the cluster the connection names, as a private
// kubeconfig file. clusterName names the root secrets of a cluster that
// manages itself; ttl bounds the credential derived from them. The cleanup
// removes the file and is never nil.
func (c connectionModel) open(
	ctx context.Context,
	clusterName string,
	ttl time.Duration,
) (*managementConnection, func(), error) {
	noop := func() {}
	conn, err := connectKubernetes(ctx, c.Kubeconfig, c.Kubernetes)
	switch {
	case err == nil:
		return conn, removeConnection(conn), nil
	case !errors.Is(err, errNoKubernetesConnection):
		return nil, noop, err
	}

	secrets := map[string]string{}
	if !c.Secrets.IsNull() && !c.Secrets.IsUnknown() {
		if d := c.Secrets.ElementsAs(ctx, &secrets, false); d.HasError() {
			return nil, noop, diagsError("cluster.connection.secrets", d)
		}
	}
	if len(secrets) == 0 {
		return nil, noop, errNoClusterConnection
	}
	endpoint := ""
	if !c.Endpoint.IsNull() && !c.Endpoint.IsUnknown() {
		endpoint = c.Endpoint.ValueString()
	}
	if endpoint == "" {
		return nil, noop, errors.New("cluster.connection: secrets need the cluster's endpoint")
	}
	owner := c.secretsOwner(clusterName)
	root, err := capi.ParseRootSecrets(owner, secrets)
	if err != nil {
		return nil, noop, fmt.Errorf("cluster.connection.secrets: %w", err)
	}
	raw, err := capi.DeriveKubeconfig(root, endpoint, owner, ttl, time.Now())
	if err != nil {
		return nil, noop, err
	}
	cfg, err := clientcmd.Load(raw)
	if err != nil {
		return nil, noop, err
	}
	conn, err = writeConnection(cfg)
	if err != nil {
		return nil, noop, err
	}
	return conn, removeConnection(conn), nil
}

// removeConnection returns a cleanup that removes the connection's private
// kubeconfig directory.
func removeConnection(conn *managementConnection) func() {
	return func() { _ = os.RemoveAll(filepath.Dir(conn.KubeconfigPath)) }
}

// openObjectClient and openImportClient are how every resource, action and
// import opens its connection (objectClientFor, importClient), as variables
// so a test serves them from a fake cluster.
var (
	openObjectClient = objectClientFor
	openImportClient = importClient
)

// objectClientFor opens the connection a cluster reference carries and
// returns an object client on it and a cleanup that is never nil.
func objectClientFor(
	ctx context.Context,
	ref types.Object,
) (*capi.ObjectClient, func(), diag.Diagnostics) {
	noop := func() {}
	model, conn, diags := readClusterRef(ctx, ref)
	if diags.HasError() {
		return nil, noop, diags
	}
	opened, cleanup, err := conn.open(ctx, model.Name.ValueString(), time.Hour)
	if err != nil {
		diags.AddAttributeError(path.Root("cluster"), "Cluster connection", err.Error())
		return nil, noop, diags
	}
	client, err := capi.NewObjectClient(opened.Cluster, capi.DefaultFieldManager)
	if err != nil {
		cleanup()
		diags.AddAttributeError(path.Root("cluster"), "Cluster connection", err.Error())
		return nil, noop, diags
	}
	return client, cleanup, diags
}

// splitImportConnection splits an import ID into the resource's own ID and
// the connection named by an optional "@<context>" suffix. The split is at
// the first "@": Kubernetes names never contain one, contexts such as
// "admin@talos" do. The kubeconfig file is $KUBE_CONFIG_PATH, else
// ~/.kube/config; without a suffix its current context is used.
func splitImportConnection(id string) (string, connectionModel, error) {
	rest, kubeContext, hasContext := strings.Cut(id, "@")
	file := os.Getenv("KUBE_CONFIG_PATH")
	if file == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", connectionModel{}, fmt.Errorf("finding the kubeconfig for import: %w", err)
		}
		file = filepath.Join(home, ".kube", "config")
	}
	file, err := expandHome(file)
	if err != nil {
		return "", connectionModel{}, err
	}
	if abs, err := filepath.Abs(file); err == nil {
		file = abs
	}

	attrs := map[string]attr.Value{}
	for name, typ := range kubernetesConfigAttrTypes() {
		switch typ {
		case types.BoolType:
			attrs[name] = types.BoolNull()
		case types.StringType:
			attrs[name] = types.StringNull()
		default:
			attrs[name] = types.ListNull(types.StringType)
		}
	}
	attrs["config_path"] = types.StringValue(file)
	if hasContext && kubeContext != "" {
		attrs["config_context"] = types.StringValue(kubeContext)
	}
	kube, d := types.ObjectValue(kubernetesConfigAttrTypes(), attrs)
	if d.HasError() {
		return "", connectionModel{}, diagsError("building the import connection", d)
	}
	return rest, connectionModel{
		Kubeconfig:     types.StringNull(),
		Kubernetes:     kube,
		Endpoint:       types.StringNull(),
		Secrets:        types.MapNull(types.StringType),
		SecretsCluster: types.StringNull(),
	}, nil
}

// parseNamespacedImportID parses `namespace/name[@<context>]`, the import
// ID of every resource that is one namespaced object.
func parseNamespacedImportID(
	id string,
) (namespace, name string, conn connectionModel, err error) {
	rest, conn, err := splitImportConnection(id)
	if err != nil {
		return "", "", conn, err
	}
	parts := strings.Split(strings.TrimSpace(rest), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", conn, fmt.Errorf("expected namespace/name[@<context>], got %q", id)
	}
	return parts[0], parts[1], conn, nil
}

// expandHome expands a leading "~/" (or a bare "~") to the user's home.
func expandHome(p string) (string, error) {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("expanding %s: %w", p, err)
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~")), nil
}

// managementClusterAttribute is capi_cluster's management.cluster: another
// capi_cluster's ref, whose cluster manages this one. A change is in place.
func managementClusterAttribute() schema.SingleNestedAttribute {
	a := clusterRefInputAttribute("")
	a.MarkdownDescription = "A `capi_cluster` that manages this one: `management = { cluster = capi_cluster.<management>.ref }`." +
		clusterRefUsage + " A change is applied in place."
	a.Required = false
	a.Optional = true
	a.PlanModifiers = nil
	return a
}

// secretsOwner is the cluster the connection's root secrets belong to.
func (c connectionModel) secretsOwner(clusterName string) string {
	if !c.SecretsCluster.IsNull() && !c.SecretsCluster.IsUnknown() &&
		c.SecretsCluster.ValueString() != "" {
		return c.SecretsCluster.ValueString()
	}
	return clusterName
}

// derivesFor reports whether the referenced cluster's own kubeconfig is
// derived from the connection's root secrets: only when it is the cluster
// that manages itself. Any other cluster's kubeconfig is its Secret on the
// cluster the connection reaches.
func (c connectionModel) derivesFor(clusterName string) bool {
	if c.Secrets.IsNull() || c.Secrets.IsUnknown() || len(c.Secrets.Elements()) == 0 {
		return false
	}
	return c.secretsOwner(clusterName) == clusterName
}
