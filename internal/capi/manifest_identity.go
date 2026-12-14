// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// ObjectIdentity names one object of a manifest. Namespace is as written:
// empty for a namespaced object applied into "default", and for a
// cluster-scoped one.
type ObjectIdentity struct {
	APIVersion string
	Kind       string
	Namespace  string
	Name       string
}

func (o ObjectIdentity) gvk() schema.GroupVersionKind {
	return schema.FromAPIVersionAndKind(o.APIVersion, o.Kind)
}

// ManifestIdentities lists the objects of manifests in document order;
// empty and comment-only documents are skipped.
func ManifestIdentities(docs [][]byte) ([]ObjectIdentity, error) {
	var out []ObjectIdentity
	for i, doc := range docs {
		objs, err := DecodeDocuments(doc)
		if err != nil {
			return nil, fmt.Errorf("manifest %d: %w", i, err)
		}
		for _, o := range objs {
			out = append(out, ObjectIdentity{
				APIVersion: o.GetAPIVersion(),
				Kind:       o.GetKind(),
				Namespace:  o.GetNamespace(),
				Name:       o.GetName(),
			})
		}
	}
	return out, nil
}

// InventoryManifest renders the Tinkerbell inventory of opts (nil without
// one), as the create workflow applies it: afterPivot includes the
// bootstrap machine as an ordinary member.
func InventoryManifest(opts CreateClusterOptions, afterPivot bool) ([]byte, error) {
	namespace := opts.Namespace
	if namespace == "" {
		namespace = "default"
	}
	return inventoryManifest(opts, namespace, afterPivot)
}

// Namespaced reports whether a kind is namespaced on the cluster.
func (c *ObjectClient) Namespaced(gvk schema.GroupVersionKind) (bool, error) {
	mapping, err := c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if c.retryMapping(err) {
		mapping, err = c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	}
	if err != nil {
		return false, err
	}
	return mapping.Scope.Name() == meta.RESTScopeNameNamespace, nil
}

// resolvedIdentities lists the objects of docs with their namespace as the
// cluster stores them: "default" for a namespaced object written without
// one, none for a cluster-scoped object. A kind the cluster does not serve
// keeps its namespace as written.
func resolvedIdentities(c *ObjectClient, docs [][]byte) ([]ObjectIdentity, error) {
	ids, err := ManifestIdentities(docs)
	if err != nil {
		return nil, err
	}
	for i := range ids {
		namespaced, err := c.Namespaced(ids[i].gvk())
		switch {
		case err != nil:
		case !namespaced:
			ids[i].Namespace = ""
		case ids[i].Namespace == "":
			ids[i].Namespace = "default"
		}
	}
	return ids, nil
}

// pruneManagementObjects deletes from cluster the objects of previous that
// current no longer has, last first.
func (m *Manager) pruneManagementObjects(
	ctx context.Context,
	cluster *Cluster,
	previous, current [][]byte,
) error {
	if len(previous) == 0 {
		return nil
	}
	client, err := m.objects(cluster)
	if err != nil {
		return err
	}
	prev, err := resolvedIdentities(client, previous)
	if err != nil {
		return fmt.Errorf("previous management manifests: %w", err)
	}
	cur, err := resolvedIdentities(client, current)
	if err != nil {
		return fmt.Errorf("management manifests: %w", err)
	}
	keep := map[ObjectIdentity]bool{}
	for _, id := range cur {
		keep[normalized(id)] = true
	}
	for i := len(prev) - 1; i >= 0; i-- {
		id := prev[i]
		if keep[normalized(id)] {
			continue
		}
		if claimed, owner := claimedHardware(ctx, client, id); claimed {
			m.logger.Debug(
				ctx,
				fmt.Sprintf(
					"Leaving Hardware %s/%s in place: it left the inventory but %s still claims it; delete it once released",
					id.Namespace,
					id.Name,
					owner,
				),
			)
			continue
		}
		m.logger.Debug(ctx, fmt.Sprintf("Deleting %s %s/%s, removed from the management manifests",
			id.Kind,
			id.Namespace,
			id.Name),
		)
		if err := client.Delete(ctx, id.gvk(), id.Namespace, id.Name); err != nil {
			return err
		}
	}
	return nil
}

// deleteManifestObjects deletes the objects of docs from cluster, last
// first.
func (m *Manager) deleteManifestObjects(
	ctx context.Context,
	cluster *Cluster,
	docs [][]byte,
) error {
	if len(docs) == 0 {
		return nil
	}
	client, err := m.objects(cluster)
	if err != nil {
		return err
	}
	ids, err := resolvedIdentities(client, docs)
	if err != nil {
		return err
	}
	for i := len(ids) - 1; i >= 0; i-- {
		if err := client.Delete(ctx, ids[i].gvk(), ids[i].Namespace, ids[i].Name); err != nil {
			return err
		}
	}
	return nil
}

// normalized compares identities by group, kind, namespace and name: a
// version bump of the same object is not a removal.
func normalized(id ObjectIdentity) ObjectIdentity {
	gvk := id.gvk()
	return ObjectIdentity{
		APIVersion: gvk.Group,
		Kind:       id.Kind,
		Namespace:  id.Namespace,
		Name:       id.Name,
	}
}

// WithObjectClients sets how the Manager opens an object client on a
// cluster (pruning and deleting management manifests).
func WithObjectClients(f func(*Cluster) (*ObjectClient, error)) ManagerOption {
	return func(m *Manager) { m.objects = f }
}

// tinkerbellOwnerLabel is the label CAPT stamps on Hardware a
// TinkerbellMachine has claimed.
const tinkerbellOwnerLabel = "v1alpha1.tinkerbell.org/ownerName"

// claimedHardware reports whether id is Tinkerbell Hardware a machine still
// owns, and which.
func claimedHardware(ctx context.Context, c *ObjectClient, id ObjectIdentity) (bool, string) {
	if id.Kind != "Hardware" || id.gvk().Group != "tinkerbell.org" {
		return false, ""
	}
	obj, err := c.Get(ctx, id.gvk(), id.Namespace, id.Name)
	if err != nil {
		return false, ""
	}
	owner := obj.GetLabels()[tinkerbellOwnerLabel]
	return owner != "", owner
}

// HardwareOwner is the TinkerbellMachine that has claimed the Hardware gvk
// names, "" when none has (or it cannot be read: the caller's next step
// reports that).
func HardwareOwner(
	ctx context.Context,
	c *ObjectClient,
	gvk schema.GroupVersionKind,
	namespace, name string,
) string {
	obj, err := c.Get(ctx, gvk, namespace, name)
	if err != nil {
		return ""
	}
	return obj.GetLabels()[tinkerbellOwnerLabel]
}

// PreferredGVK resolves a group and kind to the version the cluster prefers,
// for kinds outside the CAPI provider catalog (Tinkerbell's Hardware, say).
func (c *ObjectClient) PreferredGVK(gk schema.GroupKind) (schema.GroupVersionKind, error) {
	mapping, err := c.mapper.RESTMapping(gk)
	if c.retryMapping(err) {
		mapping, err = c.mapper.RESTMapping(gk)
	}
	if err != nil {
		return schema.GroupVersionKind{}, fmt.Errorf("resolving %s: %w", gk, err)
	}
	return mapping.GroupVersionKind, nil
}
