// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

// Taking fields over from another field manager.
//
// An object this provider imports was applied by something else first, and
// that field manager keeps its share of every field the two set alike. A
// field the configuration later drops stays on the object while the other
// manager owns it, and a list item (a topology worker entry, a class
// variable) is not removed. The first apply after an import therefore takes
// the fields this provider's manager owns away from the managers that
// applied them before:
//
//   - only managers that applied (server-side apply), not the controllers
//     that write with plain updates, and never the status subresource or
//     this provider's own managers;
//   - only entries recorded at the same API version, whose field paths are
//     comparable with this manager's;
//   - only the fields this manager owns. A list item it owns goes whole,
//     children included; every other field the old manager set stays its
//     own, so nothing this provider does not set is ever removed by it.
//
// The new managedFields are written with the object's resourceVersion as a
// precondition, as kubectl's client-side-apply upgrade does.

// TakenFields records one object whose fields were taken over and the
// managers they were taken from.
type TakenFields struct {
	Kind      string
	Namespace string
	Name      string
	Managers  []string
}

// TakeOverReport collects what a client in take-over mode took.
type TakeOverReport struct {
	mu    sync.Mutex
	taken []TakenFields
}

func (r *TakeOverReport) add(
	gvk schema.GroupVersionKind,
	namespace, name string,
	managers []string,
) {
	if r == nil || len(managers) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.taken = append(r.taken, TakenFields{
		Kind:      gvk.Kind,
		Namespace: namespace,
		Name:      name,
		Managers:  managers,
	})
}

// Taken lists the objects whose fields were taken over, in order.
func (r *TakeOverReport) Taken() []TakenFields {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.taken)
}

// Summary is one line per object: "<Kind> <namespace>/<name> from <managers>".
func (r *TakeOverReport) Summary() string {
	var lines []string
	for _, t := range r.Taken() {
		id := t.Name
		if t.Namespace != "" {
			id = t.Namespace + "/" + t.Name
		}
		lines = append(
			lines,
			fmt.Sprintf("%s %s from %s", t.Kind, id, strings.Join(t.Managers, ", ")),
		)
	}
	return strings.Join(lines, "\n")
}

// WithTakeOver returns a client whose applies take the fields they own over
// from other field managers, recording what they took in report.
func (c *ObjectClient) WithTakeOver(report *TakeOverReport) *ObjectClient {
	if report == nil {
		report = &TakeOverReport{}
	}
	cp := *c
	cp.takeOver = report
	return &cp
}

// TakeOver takes the fields this client's manager owns on a live object over
// from other field managers and returns the managers it took them from.
func (c *ObjectClient) TakeOver(
	ctx context.Context,
	gvk schema.GroupVersionKind,
	namespace, name string,
) ([]string, error) {
	res, err := c.resource(gvk, namespace)
	if err != nil {
		return nil, err
	}
	live, err := res.Get(ctx, name, meta_v1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading %s %s/%s: %w", gvk.Kind, namespace, name, err)
	}
	_, taken, err := c.takeOverLive(ctx, res, live)
	if err != nil {
		return nil, err
	}
	c.takeOver.add(gvk, namespace, name, taken)
	return taken, nil
}

// takeOverLive rewrites live's managedFields, retrying on a concurrent
// write, and returns the object as written.
func (c *ObjectClient) takeOverLive(
	ctx context.Context,
	res dynamic.ResourceInterface,
	live *unstructured.Unstructured,
) (*unstructured.Unstructured, []string, error) {
	const attempts = 3
	for attempt := 1; ; attempt++ {
		entries, taken, changed, err := takeOverEntries(live.GetManagedFields(), c.fieldManager)
		if err != nil || !changed {
			return live, nil, err
		}
		patch, err := json.Marshal([]map[string]any{
			{"op": "replace", "path": "/metadata/managedFields", "value": entries},
			// A replace, not a test: a stale version is a 409 the retry
			// below handles, not an invalid request.
			{
				"op":    "replace",
				"path":  "/metadata/resourceVersion",
				"value": live.GetResourceVersion(),
			},
		})
		if err != nil {
			return nil, nil, fmt.Errorf("encoding managed fields of %s: %w", live.GetName(), err)
		}
		written, err := res.Patch(
			ctx,
			live.GetName(),
			k8stypes.JSONPatchType,
			patch,
			meta_v1.PatchOptions{FieldManager: c.fieldManager},
		)
		if err == nil {
			return written, taken, nil
		}
		if !apierrors.IsConflict(err) || attempt == attempts {
			return nil, nil, fmt.Errorf(
				"taking over fields of %s %s/%s from %s: %w",
				live.GetKind(),
				live.GetNamespace(),
				live.GetName(),
				strings.Join(taken, ", "),
				err,
			)
		}
		if live, err = res.Get(ctx, live.GetName(), meta_v1.GetOptions{}); err != nil {
			return nil, nil, fmt.Errorf("re-reading %s: %w", live.GetName(), err)
		}
	}
}

// takeOverEntries returns entries with the fields manager owns removed from
// every other applying manager's entry (see the rules above), the managers
// that lost fields, and whether anything changed.
func takeOverEntries(
	entries []meta_v1.ManagedFieldsEntry,
	manager string,
) ([]meta_v1.ManagedFieldsEntry, []string, bool, error) {
	i := slices.IndexFunc(entries, func(e meta_v1.ManagedFieldsEntry) bool {
		return e.Manager == manager && e.Operation == meta_v1.ManagedFieldsOperationApply &&
			e.Subresource == ""
	})
	if i < 0 || entries[i].FieldsV1 == nil {
		return entries, nil, false, nil
	}
	mine := entries[i]
	var owned map[string]any
	if err := json.Unmarshal(mine.FieldsV1.GetRawBytes(), &owned); err != nil {
		return nil, nil, false, fmt.Errorf("decoding %s's managed fields: %w", manager, err)
	}

	out := make([]meta_v1.ManagedFieldsEntry, 0, len(entries))
	var taken []string
	for _, e := range entries {
		if e.Manager == manager || e.Operation != meta_v1.ManagedFieldsOperationApply ||
			e.Subresource != "" || e.APIVersion != mine.APIVersion || e.FieldsV1 == nil ||
			ownManager(e.Manager) {
			out = append(out, e)
			continue
		}
		var theirs map[string]any
		if err := json.Unmarshal(e.FieldsV1.GetRawBytes(), &theirs); err != nil {
			return nil, nil, false, fmt.Errorf("decoding %s's managed fields: %w", e.Manager, err)
		}
		if !subtractFields(theirs, owned) {
			out = append(out, e)
			continue
		}
		taken = append(taken, e.Manager)
		if len(theirs) == 0 {
			continue // owns nothing any more
		}
		raw, err := json.Marshal(theirs)
		if err != nil {
			return nil, nil, false, fmt.Errorf("encoding %s's managed fields: %w", e.Manager, err)
		}
		e.FieldsV1 = meta_v1.NewFieldsV1(string(raw))
		out = append(out, e)
	}
	if len(taken) == 0 {
		return entries, nil, false, nil
	}
	slices.Sort(taken)
	return out, slices.Compact(taken), true, nil
}

// ownManager reports whether a manager name is one of this provider's
// (DefaultFieldManager, or a per-resource manager under it).
func ownManager(name string) bool {
	return name == DefaultFieldManager || strings.HasPrefix(name, DefaultFieldManager+"/")
}

// subtractFields removes from theirs the fields ours owns, in place, and
// reports whether it removed any. A field ours owns outright (an empty set)
// or a list item ours owns goes whole; below anything else the two sets are
// compared field by field, and a field left owning nothing goes too.
func subtractFields(theirs, ours map[string]any) bool {
	changed := false
	for key, o := range ours {
		t, ok := theirs[key]
		if !ok {
			continue
		}
		om, _ := o.(map[string]any)
		tm, _ := t.(map[string]any)
		switch {
		case len(om) == 0 || listItem(key):
			delete(theirs, key)
			changed = true
		case len(tm) == 0:
			// They own the field outright and this manager parts of it:
			// not comparable, left as it is.
		case subtractFields(tm, om):
			changed = true
			if len(tm) == 0 {
				delete(theirs, key)
			}
		}
	}
	return changed
}

// listItem reports whether a field-set key names a list item: by key
// fields, by value, or by index.
func listItem(key string) bool {
	return strings.HasPrefix(key, "k:") || strings.HasPrefix(key, "v:") ||
		strings.HasPrefix(key, "i:")
}
