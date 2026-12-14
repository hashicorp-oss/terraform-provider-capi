// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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

// keepWorkerEntries adds to the ClusterClass of manifest the live class's
// kept worker entries (KeptWorkerEntries) it does not render itself. A
// manifest without a ClusterClass, or a class not on cluster yet, is
// returned as is.
func (m *Manager) keepWorkerEntries(
	ctx context.Context,
	cluster *Cluster,
	manifest []byte,
) ([]byte, error) {
	objs, err := DecodeDocuments(manifest)
	if err != nil {
		return nil, err
	}
	var class *unstructured.Unstructured
	for _, o := range objs {
		if o.GetKind() == "ClusterClass" {
			class = o
		}
	}
	if class == nil {
		return manifest, nil
	}
	client, err := m.objects(cluster)
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", cluster.Name, err)
	}
	live, err := client.Get(ctx, class.GroupVersionKind(), class.GetNamespace(), class.GetName())
	if errors.Is(err, ErrObjectNotFound) {
		return manifest, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading ClusterClass %s/%s: %w",
			class.GetNamespace(), class.GetName(), err)
	}
	kept, err := KeptWorkerEntries(live)
	if err != nil || len(kept) == 0 {
		return manifest, err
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
		return nil, err
	}
	out := make([]unstructured.Unstructured, len(objs))
	for i, o := range objs {
		out[i] = *o
	}
	return renderManifest(out)
}
