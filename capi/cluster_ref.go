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
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// A cluster reference is how every resource other than capi_cluster reaches
// a cluster: `cluster = capi_cluster.<x>.ref`, or the same object written by
// hand for a cluster outside the configuration. It carries the cluster's
// identity and the API endpoint, CA certificate and scoped token of the
// cluster that holds its objects (design §7): each operation connects with
// them. Revoking means deleting the token Secret; applying capi_cluster
// creates it again.

// clusterRefModel is a cluster reference.
type clusterRefModel struct {
	Name          types.String `tfsdk:"name"`
	Namespace     types.String `tfsdk:"namespace"`
	Endpoint      types.String `tfsdk:"endpoint"`
	CACertificate types.String `tfsdk:"ca_certificate"`
	Token         types.String `tfsdk:"token"`
}

// connectionModel is how an import or capi_cluster itself reaches a
// cluster: kubeconfig content, a kubernetes block (a kubeconfig file and
// context, or a host and credentials), or the cluster's own endpoint and
// root secrets for a cluster that manages itself.
type connectionModel struct {
	Kubeconfig types.String `tfsdk:"kubeconfig"`
	Kubernetes types.Object `tfsdk:"kubernetes"`
	Endpoint   types.String `tfsdk:"endpoint"`
	Secrets    types.Map    `tfsdk:"secrets"`
	// SecretsCluster names the cluster whose root secrets these are (they
	// are keyed by its name), when not the cluster being reached.
	SecretsCluster types.String `tfsdk:"secrets_cluster"`
}

// errNoClusterConnection is returned by connectionModel.open when the
// connection names nothing to connect to.
var errNoClusterConnection = errors.New(
	"cluster.connection names no cluster: set kubeconfig, kubernetes, or endpoint and secrets",
)

func clusterRefAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"name":           types.StringType,
		"namespace":      types.StringType,
		"endpoint":       types.StringType,
		"ca_certificate": types.StringType,
		"token":          types.StringType,
	}
}

// Descriptions of a cluster reference's attributes, shared by every schema
// package that renders one.
const (
	refNameDescription      = "Name of the Cluster."
	refNamespaceDescription = "Namespace of the Cluster. Default `default`."
	refEndpointDescription  = "API endpoint of the cluster that holds the Cluster's objects: the cluster itself when it manages itself, its management cluster otherwise."
	refCADescription        = "CA certificate (PEM) of that API endpoint."
	refTokenDescription     = "Scoped ServiceAccount token on that cluster (`<namespace>/<name>-capi-token`), which `capi_cluster` creates; deleting the Secret revokes it and applying `capi_cluster` creates it again."
)

// refResourceAttributes are a cluster reference's attributes in a resource
// schema: configured (name required) or computed.
func refResourceAttributes(computed bool) map[string]schema.Attribute {
	str := func(desc string, required, sensitive bool) schema.StringAttribute {
		return schema.StringAttribute{
			MarkdownDescription: desc,
			Required:            !computed && required,
			Optional:            !computed && !required,
			Computed:            computed,
			Sensitive:           sensitive,
		}
	}
	return map[string]schema.Attribute{
		"name":           str(refNameDescription, true, false),
		"namespace":      str(refNamespaceDescription, false, false),
		"endpoint":       str(refEndpointDescription, true, false),
		"ca_certificate": str(refCADescription, true, false),
		"token":          str(refTokenDescription, true, true),
	}
}

// clusterRefInputAttribute is the `cluster` attribute of a resource that
// builds from a cluster: typically `capi_cluster.<x>.ref`.
// clusterRefUsage and clusterRefChanges end the description of a cluster
// reference: how to set one, and what a change to it does on the object
// resources (timeouts_only.go).
const (
	clusterRefUsage   = " Set it to `capi_cluster.<name>.ref`, or write `{ name, namespace, endpoint, ca_certificate, token }` for a cluster outside the configuration."
	clusterRefChanges = " A change of `name` or `namespace` replaces the resource; a change of `endpoint`, `ca_certificate` or `token` does not, and when nothing else changes the update only records it: nothing is contacted, applied or waited for, and the computed attributes stay as they are. A reference not known until apply (its cluster is being created) applies the object to it."
)

func clusterRefInputAttribute(desc string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: desc + clusterRefUsage + clusterRefChanges,
		Required:            true,
		Attributes:          refResourceAttributes(false),
		PlanModifiers:       []planmodifier.Object{clusterRefRequiresReplace()},
	}
}

// clusterRefComputedAttribute is capi_cluster's exported `ref`.
func clusterRefComputedAttribute(desc string) schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		MarkdownDescription: desc,
		Computed:            true,
		Attributes:          refResourceAttributes(true),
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
// "default". A reference that cannot connect is an error: unknown or null
// (its cluster is still being created), no endpoint or CA, or no token yet.
func readClusterRef(ctx context.Context, v types.Object) (clusterRefModel, diag.Diagnostics) {
	var (
		diags diag.Diagnostics
		ref   clusterRefModel
	)
	switch {
	case v.IsUnknown():
		diags.AddAttributeError(path.Root("cluster"), "Cluster reference",
			"The cluster reference is not known yet: the cluster it names is still being created.")
		return ref, diags
	case v.IsNull():
		diags.AddAttributeError(path.Root("cluster"), "Cluster reference",
			"The cluster reference is null: the cluster it names has not finished being created.")
		return ref, diags
	}
	diags.Append(v.As(ctx, &ref, basetypes.ObjectAsOptions{})...)
	if diags.HasError() {
		return ref, diags
	}
	if ref.Namespace.IsNull() || ref.Namespace.ValueString() == "" {
		ref.Namespace = types.StringValue("default")
	}
	secret := capi.ObjectKey(
		ref.Namespace.ValueString(),
		capi.TokenSecretName(ref.Name.ValueString()),
	)
	switch {
	case !known(ref.Endpoint) || !known(ref.CACertificate):
		diags.AddAttributeError(
			path.Root("cluster"),
			"Cluster reference",
			"The cluster reference names no endpoint and CA certificate: the cluster it names has not finished being created.",
		)
	case !known(ref.Token):
		diags.AddAttributeError(path.Root("cluster"), "Cluster reference", fmt.Sprintf(
			"The cluster reference carries no token: Secret %s does not exist yet. Apply capi_cluster %s to create it.",
			secret,
			capi.ObjectKey(ref.Namespace.ValueString(), ref.Name.ValueString()),
		))
	}
	return ref, diags
}

// known reports whether s is set: neither null, unknown nor empty.
func known(s types.String) bool {
	return !s.IsNull() && !s.IsUnknown() && s.ValueString() != ""
}

// open connects to the cluster the reference names, as a private
// kubeconfig file authenticating with its token. The cleanup removes the
// file and is never nil.
func (r clusterRefModel) open() (*managementConnection, func(), error) {
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters["cluster"] = &clientcmdapi.Cluster{
		Server:                   r.Endpoint.ValueString(),
		CertificateAuthorityData: []byte(r.CACertificate.ValueString()),
	}
	cfg.AuthInfos["token"] = &clientcmdapi.AuthInfo{Token: r.Token.ValueString()}
	cfg.Contexts["cluster"] = &clientcmdapi.Context{Cluster: "cluster", AuthInfo: "token"}
	cfg.CurrentContext = "cluster"
	conn, err := writeConnection(cfg)
	if err != nil {
		return nil, func() {}, err
	}
	return conn, removeConnection(conn), nil
}

// openRef decodes a cluster reference and connects to it, refusing a
// revoked token with one error that names its Secret. The cleanup is never
// nil.
func openRef(
	ctx context.Context,
	v types.Object,
) (clusterRefModel, *managementConnection, func(), diag.Diagnostics) {
	noop := func() {}
	ref, diags := readClusterRef(ctx, v)
	if diags.HasError() {
		return ref, nil, noop, diags
	}
	conn, cleanup, err := ref.open()
	if err != nil {
		diags.AddAttributeError(path.Root("cluster"), "Cluster connection", err.Error())
		return ref, nil, noop, diags
	}
	if err := probeToken(ctx, conn.Cluster.RESTConfig, ref); err != nil {
		cleanup()
		diags.AddAttributeError(path.Root("cluster"), "Cluster token revoked", err.Error())
		return ref, nil, noop, diags
	}
	return ref, conn, cleanup, diags
}

// probeToken reads the reference's own token Secret once: an API server
// that does not know the token (401) means it was revoked or expired. Any
// other answer, the Secret's absence or a refusal included (a reference
// written by hand may carry another token), is left to the operation.
var probeToken = realProbeToken

func realProbeToken(ctx context.Context, cfg *rest.Config, ref clusterRefModel) error {
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil //nolint:nilerr // The operation builds its own client and reports it.
	}
	name := capi.TokenSecretName(ref.Name.ValueString())
	_, err = cs.CoreV1().Secrets(ref.Namespace.ValueString()).Get(ctx, name, meta_v1.GetOptions{})
	if apierrors.IsUnauthorized(err) {
		return fmt.Errorf(
			"the API server at %s does not accept the cluster reference's token: Secret %s was deleted or its token revoked; apply capi_cluster to recreate it. "+
				"Resources built from it cannot refresh until then, so apply that cluster alone first "+
				"(terraform apply -target=capi_cluster.<name>), then apply again",
			ref.Endpoint.ValueString(),
			capi.ObjectKey(ref.Namespace.ValueString(), name),
		)
	}
	return nil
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

// objectClientFor connects with a cluster reference and returns an object
// client on it and a cleanup that is never nil.
func objectClientFor(
	ctx context.Context,
	v types.Object,
) (*capi.ObjectClient, func(), diag.Diagnostics) {
	noop := func() {}
	_, conn, cleanup, diags := openRef(ctx, v)
	if diags.HasError() {
		return nil, noop, diags
	}
	client, err := capi.NewObjectClient(conn.Cluster, capi.DefaultFieldManager)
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
		clusterRefUsage + " Another cluster (its name or namespace) replaces this one; " +
		"a change of its endpoint, CA certificate or token is applied in place."
	a.Required = false
	a.Optional = true
	return a
}

// managementPresenceReplace replaces the cluster when `management` is added
// or removed (a self-hosted cluster becoming managed, or the reverse); what
// it names is management.cluster's to decide (clusterRefRequiresReplace),
// so a rotated management token is no replacement.
func managementPresenceReplace() planmodifier.Object {
	return objectplanmodifier.RequiresReplaceIf(
		func(
			_ context.Context,
			req planmodifier.ObjectRequest,
			resp *objectplanmodifier.RequiresReplaceIfFuncResponse,
		) {
			resp.RequiresReplace = req.StateValue.IsNull() != req.PlanValue.IsNull()
		},
		"Replaces the cluster when management is added or removed.",
		"Replaces the cluster when `management` is added or removed.",
	)
}

// secretsOwner is the cluster the connection's root secrets belong to.
func (c connectionModel) secretsOwner(clusterName string) string {
	if !c.SecretsCluster.IsNull() && !c.SecretsCluster.IsUnknown() &&
		c.SecretsCluster.ValueString() != "" {
		return c.SecretsCluster.ValueString()
	}
	return clusterName
}
