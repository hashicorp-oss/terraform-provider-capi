// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8stypes "k8s.io/apimachinery/pkg/types"
)

// nodePoolManagerPrefix is the field manager prefix of capi_node_pool.
const nodePoolManagerPrefix = DefaultFieldManager + "/node-pool/"

// workerEntryKeys is the managed-fields path of the worker class entry
// cls of a ClusterClass.
func workerEntryKeys(cls string) []string {
	key, _ := json.Marshal(map[string]string{"class": cls})
	return []string{"f:spec", "f:workers", "f:machineDeployments", "k:" + string(key)}
}

// KeptWorkerEntries are the live ClusterClass's worker class entries the
// cluster's own apply must carry on (B1): those its manager
// (DefaultFieldManager, exactly) applied and no node pool's manager
// co-owns, verbatim. Leaving one out would delete a worker class a pool has
// not claimed yet (the first v7 apply after an import); a pool's entry is
// the pool's to apply (design §5.4).
func KeptWorkerEntries(live *unstructured.Unstructured) ([]any, error) {
	if live == nil {
		return nil, nil
	}
	mine := map[string]any{}
	var pools []map[string]any
	for _, e := range live.GetManagedFields() {
		if e.FieldsV1 == nil || e.Subresource != "" {
			continue
		}
		var set map[string]any
		if err := json.Unmarshal(e.FieldsV1.GetRawBytes(), &set); err != nil {
			return nil, fmt.Errorf("decoding %s's managed fields: %w", e.Manager, err)
		}
		switch {
		case e.Manager == DefaultFieldManager && e.Operation == "Apply":
			mine = set
		case strings.HasPrefix(e.Manager, nodePoolManagerPrefix):
			pools = append(pools, set)
		}
	}
	entries, _, err := unstructured.NestedSlice(
		live.Object,
		"spec",
		"workers",
		"machineDeployments",
	)
	if err != nil {
		return nil, fmt.Errorf("ClusterClass %s/%s: %w", live.GetNamespace(), live.GetName(), err)
	}
	var kept []any
	for _, entry := range entries {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		cls, _ := m["class"].(string)
		keys := workerEntryKeys(cls)
		if cls == "" || !hasFieldPath(mine, keys) {
			continue
		}
		claimed := false
		for _, set := range pools {
			if hasFieldPath(set, keys) {
				claimed = true
				break
			}
		}
		if !claimed {
			kept = append(kept, m)
		}
	}
	return kept, nil
}

// keepWorkerEntries settles the worker classes of generated's ClusterClass
// against the live class: it adds the live class's kept worker entries
// (KeptWorkerEntries) it does not render itself, and when the live class
// has a worker class other than the placeholder (a pool's, or one the
// cluster keeps), it drops the placeholder (withoutPlaceholder). A manifest
// without a ClusterClass, or a class not on cluster yet, is left as is.
func (m *Manager) keepWorkerEntries(
	ctx context.Context,
	cluster *Cluster,
	generated *Generated,
) error {
	objs, err := DecodeDocuments(generated.Manifest)
	if err != nil {
		return err
	}
	var class *unstructured.Unstructured
	for _, o := range objs {
		if o.GetKind() == "ClusterClass" {
			class = o
		}
	}
	if class == nil {
		return nil
	}
	client, err := m.objects(cluster)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", cluster.Name, err)
	}
	live, err := client.Get(ctx, class.GroupVersionKind(), class.GetNamespace(), class.GetName())
	if errors.Is(err, ErrObjectNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading ClusterClass %s/%s: %w",
			class.GetNamespace(), class.GetName(), err)
	}
	kept, err := KeptWorkerEntries(live)
	if err != nil {
		return err
	}
	pooled := slices.ContainsFunc(workerClassNames(live), func(name string) bool {
		return name != PlaceholderWorkerClass
	})
	if len(kept) == 0 && !pooled {
		return nil
	}
	rendered, _, _ := unstructured.NestedSlice(
		class.Object,
		"spec",
		"workers",
		"machineDeployments",
	)
	have := map[string]bool{}
	for _, e := range rendered {
		if em, ok := e.(map[string]any); ok {
			cls, _ := em["class"].(string)
			have[cls] = true
		}
	}
	for _, e := range kept {
		cls, _ := e.(map[string]any)["class"].(string) //nolint:forcetypeassert // KeptWorkerEntries
		if !have[cls] {
			rendered = append(rendered, e)
		}
	}
	if err := unstructured.SetNestedSlice(
		class.Object, rendered, "spec", "workers", "machineDeployments",
	); err != nil {
		return err
	}
	if pooled {
		objs = withoutPlaceholder(objs, class)
		delete(generated.Templates, RoleWorkerMachine(PlaceholderWorkerClass))
		delete(generated.Templates, RoleWorkerBootstrap(PlaceholderWorkerClass))
	}
	out := make([]unstructured.Unstructured, len(objs))
	for i, o := range objs {
		out[i] = *o
	}
	generated.Manifest, err = renderManifest(out)
	return err
}

// withoutPlaceholder is objs without class's placeholder worker entry and
// the templates that entry names. The placeholder only keeps the stack's
// "*" worker patches matched while the class has no other worker class
// (the ClusterClass webhook refuses a selector that matches none).
func withoutPlaceholder(
	objs []*unstructured.Unstructured,
	class *unstructured.Unstructured,
) []*unstructured.Unstructured {
	drop := map[string]bool{}
	for _, ref := range ClassEntryTemplateRefs(class, PlaceholderWorkerClass) {
		kind, _ := ref["kind"].(string)
		name, _ := ref["name"].(string)
		drop[kind+"/"+name] = true
	}
	entries, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	entries = slices.DeleteFunc(entries, func(e any) bool {
		m, ok := e.(map[string]any)
		return ok && m["class"] == PlaceholderWorkerClass
	})
	_ = unstructured.SetNestedSlice(class.Object, entries, "spec", "workers", "machineDeployments")
	return slices.DeleteFunc(objs, func(o *unstructured.Unstructured) bool {
		return o != class && drop[o.GetKind()+"/"+o.GetName()]
	})
}

// RemoveWorkerEntry removes the worker class entry className from class, the
// live ClusterClass, whichever managers applied it: a JSON patch that tests
// the entry is still at the index class holds it at. It returns the
// template refs the removed entry named, and nothing when class has no such
// entry.
func (c *ObjectClient) RemoveWorkerEntry(
	ctx context.Context,
	class *unstructured.Unstructured,
	className string,
) ([]map[string]any, error) {
	entries, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	index := slices.IndexFunc(entries, func(e any) bool {
		m, ok := e.(map[string]any)
		return ok && m["class"] == className
	})
	if index < 0 {
		return nil, nil
	}
	refs := ClassEntryTemplateRefs(class, className)
	path := fmt.Sprintf("/spec/workers/machineDeployments/%d", index)
	patch, err := json.Marshal([]map[string]any{
		{"op": "test", "path": path + "/class", "value": className},
		{"op": "remove", "path": path},
	})
	if err != nil {
		return nil, err
	}
	if _, err := c.Patch(
		ctx, class.GroupVersionKind(), class.GetNamespace(), class.GetName(),
		k8stypes.JSONPatchType, patch,
	); err != nil {
		return nil, fmt.Errorf("removing worker class %s from ClusterClass %s/%s: %w",
			className, class.GetNamespace(), class.GetName(), err)
	}
	return refs, nil
}
