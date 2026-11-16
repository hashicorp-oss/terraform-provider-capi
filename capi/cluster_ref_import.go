// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
)

// An import records the `cluster` reference: the namespace and the
// connection it ran on always, and the cluster's name when the object itself
// says which cluster it belongs to. A name left null is a gap the first
// apply fills (clusterRefReplace never replaces for it); a wrong one would
// plan a replacement, so the name is only ever read from the object: never
// guessed from what else lives in the namespace.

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
// when nothing on it says: its cluster-name label, else a Cluster among its
// owners, else the cluster-name label of an owner (one hop: a template's or
// a machine's object), else, for a Tinkerbell Hardware a machine claimed,
// that TinkerbellMachine's. A failed lookup is no answer, not an error.
func importedObjectCluster(
	ctx context.Context,
	client *capi.ObjectClient,
	obj *unstructured.Unstructured,
) string {
	if name := obj.GetLabels()[clusterNameLabel]; name != "" {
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
