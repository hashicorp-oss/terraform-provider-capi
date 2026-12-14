// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
)

// An import records the `cluster` reference as the configuration will give
// it, so the first plan changes neither part of it.
//
// The name is recorded when the object itself says which cluster it belongs
// to. A name left null is a gap the first apply fills (clusterRefReplace
// never replaces for it); a wrong one would plan a replacement, so the name
// is only ever read from the object: never guessed from what else lives in
// the namespace, except by capi_object, which uses the connection alone and
// replaces for nothing (soleCluster).
//
// The connection is the one the import ran on, unless the cluster manages
// itself and its root credential can be read and proven: then it is the
// cluster's endpoint and those secrets, which is what capi_cluster records
// as its `ref.connection` for such a cluster (cluster_self_hosted.go), and
// so what a configuration passing `capi_cluster.<name>.ref` holds.

// clusterCoreGroup is the API group of Cluster API's core kinds.
const clusterCoreGroup = "cluster.x-k8s.io"

// importedSelectorCluster is the cluster an imported addon's reference
// names: the one its selector names by the cluster-name label (alone, or
// next to other labels, which stay in cluster_selector), else the single
// cluster the selector matches. A selector that matches none or several
// names no cluster.
func importedSelectorCluster(selector map[string]string, matching []string) string {
	if name := selector[clusterNameLabel]; name != "" {
		return name
	}
	if len(matching) == 1 {
		return matching[0]
	}
	return ""
}

// importedObjectCluster is the cluster an imported object belongs to, ""
// when nothing on it says: its cluster-name label, else its cluster-name
// annotation (where a Tinkerbell Hardware carries it: CAPT selects Hardware
// by its own labels), else a Cluster among its owners, else the cluster-name
// label of an owner (one hop: a template's or a machine's object), else,
// for a Tinkerbell Hardware a machine claimed, that TinkerbellMachine's. A
// failed lookup is no answer, not an error.
func importedObjectCluster(
	ctx context.Context,
	client *capi.ObjectClient,
	obj *unstructured.Unstructured,
) string {
	if name := obj.GetLabels()[clusterNameLabel]; name != "" {
		return name
	}
	if name := obj.GetAnnotations()[clusterNameLabel]; name != "" {
		return name
	}
	owners := obj.GetOwnerReferences()
	for _, o := range owners {
		if gv, err := k8sschema.ParseGroupVersion(o.APIVersion); err == nil &&
			gv.Group == clusterCoreGroup && o.Kind == "Cluster" {
			return o.Name
		}
	}
	for _, o := range owners {
		gv, err := k8sschema.ParseGroupVersion(o.APIVersion)
		if err != nil {
			continue
		}
		if name := labelOfOwner(
			ctx, client, k8sschema.GroupKind{Group: gv.Group, Kind: o.Kind},
			obj.GetNamespace(), o.Name,
		); name != "" {
			return name
		}
	}
	labels := obj.GetLabels()
	if owner := labels[capi.HardwareOwnerNameLabel]; owner != "" {
		namespace := labels[capi.HardwareOwnerNamespaceLabel]
		if namespace == "" {
			namespace = obj.GetNamespace()
		}
		catalog, err := client.Catalog(ctx)
		if err != nil {
			return ""
		}
		machine, err := catalog.ByKind("TinkerbellMachine")
		if err != nil {
			return ""
		}
		return labelOfOwner(ctx, client, machine.GroupKind(), namespace, owner)
	}
	return ""
}

// labelOfOwner is the cluster-name label of the named object, "" when it
// cannot be read or carries none.
func labelOfOwner(
	ctx context.Context,
	client *capi.ObjectClient,
	gk k8sschema.GroupKind,
	namespace, name string,
) string {
	owner, err := client.GetByGroupKind(ctx, gk, namespace, name)
	if err != nil || owner == nil {
		return ""
	}
	return owner.GetLabels()[clusterNameLabel]
}

// soleCluster is the one Cluster in a namespace, "" when it holds none or
// several or they cannot be listed: capi_object's last resort for an object
// that names no cluster, where a wrong name replaces nothing.
func soleCluster(ctx context.Context, client *capi.ObjectClient, namespace string) string {
	gvk, err := client.PreferredGVK(k8sschema.GroupKind{Group: clusterCoreGroup, Kind: "Cluster"})
	if err != nil {
		return ""
	}
	clusters, err := client.List(ctx, gvk, namespace, "")
	if err != nil || len(clusters) != 1 {
		return ""
	}
	return clusters[0].GetName()
}

// clusterEndpointAt reads the endpoint a Cluster declares through a
// management kubeconfig. A variable so tests run without a cluster.
var clusterEndpointAt = func(
	ctx context.Context,
	kubeconfig, namespace, name string,
) (string, error) {
	client, err := capi.NewObjectClient(
		&capi.Cluster{Name: "management", KubeconfigPath: kubeconfig},
		capi.DefaultFieldManager,
	)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, managesItselfTimeout)
	defer cancel()
	obj, err := client.GetByGroupKind(
		ctx,
		k8sschema.GroupKind{Group: clusterCoreGroup, Kind: "Cluster"},
		namespace,
		name,
	)
	if err != nil {
		return "", err
	}
	return capi.ControlPlaneEndpoint(obj), nil
}

// importedConnections remembers what importedConnection found for a cluster
// on a connection: one plan imports many objects of one cluster.
var importedConnections sync.Map

// importedConnection is the connection an import records for an object of
// the named cluster, reached through conn: the cluster's endpoint and root
// secrets when it manages itself and a certificate derived from them
// reaches it, as capi_cluster records it for such a cluster; conn itself in
// every other case, a failed lookup included. A variable so tests run
// without a cluster.
var importedConnection = func(
	ctx context.Context,
	conn connectionModel,
	namespace, name string,
) connectionModel {
	if name == "" {
		return conn
	}
	key := conn.Kubeconfig.String() + "|" + conn.Kubernetes.String() + "|" + namespace + "/" + name
	if found, ok := importedConnections.Load(key); ok {
		if hosted, isConn := found.(connectionModel); isConn {
			return hosted
		}
	}
	out := conn
	if hosted, ok := selfHostedConnection(ctx, conn, namespace, name); ok {
		out = hosted
	}
	importedConnections.Store(key, out)
	return out
}

// selfHostedConnection is the endpoint-and-secrets connection to a cluster
// that manages itself, found through conn and proven before it is returned
// (provenSelfHosted); why there is none is logged.
func selfHostedConnection(
	ctx context.Context,
	conn connectionModel,
	namespace, name string,
) (connectionModel, bool) {
	hosted, err := provenSelfHosted(ctx, conn, namespace, name)
	if err != nil {
		tflog.Debug(ctx, "Import records the connection it ran on", map[string]any{
			"cluster": namespace + "/" + name,
			"reason":  err.Error(),
		})
		return connectionModel{}, false
	}
	return hosted, true
}

// provenSelfHosted is the endpoint-and-secrets connection to a cluster that
// manages itself, found through conn: its root credential and endpoint,
// returned only once a certificate derived from them reached the cluster
// and found it managing itself. The error says why there is none.
func provenSelfHosted(
	ctx context.Context,
	conn connectionModel,
	namespace, name string,
) (connectionModel, error) {
	var none connectionModel
	because := func(why string, err error) (connectionModel, error) {
		if err != nil {
			return none, fmt.Errorf("%s: %w", why, err)
		}
		return none, errors.New(why)
	}
	if !conn.Endpoint.IsNull() {
		return because("it is already an endpoint with secrets", nil)
	}
	opened, cleanup, err := conn.open(ctx, name, managesItselfTimeout)
	defer cleanup()
	if err != nil {
		return because("opening the connection failed", err)
	}
	if self, err := managesItselfAt(ctx, opened.KubeconfigPath, namespace, name); err != nil {
		return because("telling whether the cluster manages itself failed", err)
	} else if !self {
		return because("the cluster does not manage itself through this connection", nil)
	}
	secrets, err := readRootSecretsAt(
		ctx,
		newClusterManager(),
		opened.KubeconfigPath,
		name,
		namespace,
	)
	if err != nil {
		return because("reading the root credential failed", err)
	}
	if secrets = rootSecrets(secrets); len(secrets) == 0 {
		return because("the cluster's providers keep no root credential", nil)
	}
	endpoint, err := clusterEndpointAt(ctx, opened.KubeconfigPath, namespace, name)
	if err != nil {
		return because("reading the cluster's endpoint failed", err)
	}
	if endpoint == "" {
		return because("the cluster declares no endpoint", nil)
	}
	m, d := types.MapValueFrom(ctx, types.StringType, secrets)
	if d.HasError() {
		return because("encoding the root credential failed", diagsError("secrets", d))
	}
	hosted := connectionModel{
		Kubeconfig:     types.StringNull(),
		Kubernetes:     types.ObjectNull(kubernetesConfigAttrTypes()),
		Endpoint:       types.StringValue(endpoint),
		Secrets:        m,
		SecretsCluster: types.StringValue(name),
	}
	derived, cleanupDerived, err := hosted.open(ctx, name, managesItselfTimeout)
	defer cleanupDerived()
	if err != nil {
		return because("deriving a certificate from the root credential failed", err)
	}
	if proven, err := managesItselfAt(ctx, derived.KubeconfigPath, namespace, name); err != nil {
		return because("a certificate derived from the root credential did not reach it", err)
	} else if !proven {
		return because(
			"a certificate derived from the root credential reaches another cluster",
			nil,
		)
	}
	return hosted, nil
}
