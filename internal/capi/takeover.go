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
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/structured-merge-diff/v6/fieldpath"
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
//     comparable with this manager's. A manager recorded at another version
//     keeps its share and is reported as skipped, so the user knows a field
//     or list item it co-owns stays on the object until that tool re-applies
//     at the current version or its entry is removed;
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

// SkippedFields records a manager whose entry on an object was left alone
// because it is recorded at another API version than the one this provider
// applies at (AppliedAt), so its field paths were not comparable.
type SkippedFields struct {
	Kind       string
	Namespace  string
	Name       string
	Manager    string
	APIVersion string
	AppliedAt  string
}

// skippedManager is one entry takeOverEntries left alone for its API version.
type skippedManager struct {
	Manager, APIVersion, AppliedAt string
}

// TakeOverReport collects what a client in take-over mode took, and what it
// could not take.
type TakeOverReport struct {
	mu      sync.Mutex
	taken   []TakenFields
	skipped []SkippedFields
}

func (r *TakeOverReport) add(
	gvk schema.GroupVersionKind,
	namespace, name string,
	managers []string,
	skipped []skippedManager,
) {
	if r == nil || (len(managers) == 0 && len(skipped) == 0) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(managers) > 0 {
		r.taken = append(r.taken, TakenFields{
			Kind:      gvk.Kind,
			Namespace: namespace,
			Name:      name,
			Managers:  managers,
		})
	}
	for _, s := range skipped {
		r.skipped = append(r.skipped, SkippedFields{
			Kind:       gvk.Kind,
			Namespace:  namespace,
			Name:       name,
			Manager:    s.Manager,
			APIVersion: s.APIVersion,
			AppliedAt:  s.AppliedAt,
		})
	}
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

// Skipped lists the managers left owning their fields because they are
// recorded at another API version, in order.
func (r *TakeOverReport) Skipped() []SkippedFields {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.skipped)
}

// Summary is one line per object: "<Kind> <namespace>/<name> from <managers>".
func (r *TakeOverReport) Summary() string {
	var lines []string
	for _, t := range r.Taken() {
		lines = append(
			lines,
			fmt.Sprintf(
				"%s %s from %s",
				t.Kind,
				ObjectKey(t.Namespace, t.Name),
				strings.Join(t.Managers, ", "),
			),
		)
	}
	return strings.Join(lines, "\n")
}

// SkippedSummary is one line per skipped manager: "<Kind> <namespace>/<name>:
// <manager> at <apiVersion> (this provider applies at <apiVersion>)".
func (r *TakeOverReport) SkippedSummary() string {
	var lines []string
	for _, s := range r.Skipped() {
		lines = append(
			lines,
			fmt.Sprintf(
				"%s %s: %s at %s (this provider applies at %s)",
				s.Kind,
				ObjectKey(s.Namespace, s.Name),
				s.Manager,
				s.APIVersion,
				s.AppliedAt,
			),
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
	_, taken, skipped, err := c.takeOverLive(ctx, res, live)
	if err != nil {
		return nil, err
	}
	c.takeOver.add(gvk, namespace, name, taken, skipped)
	return taken, nil
}

// takeOverLive rewrites live's managedFields, retrying on a concurrent
// write, and returns the object as written, the managers it took fields
// from and the ones it skipped.
func (c *ObjectClient) takeOverLive(
	ctx context.Context,
	res dynamic.ResourceInterface,
	live *unstructured.Unstructured,
) (*unstructured.Unstructured, []string, []skippedManager, error) {
	var taken []string
	var skipped []skippedManager
	written, changed, err := c.rewriteManagedFields(
		ctx,
		res,
		live,
		func() string {
			return fmt.Sprintf("taking over fields of %s %s/%s from %s",
				live.GetKind(), live.GetNamespace(), live.GetName(), strings.Join(taken, ", "))
		},
		func(entries []meta_v1.ManagedFieldsEntry) ([]meta_v1.ManagedFieldsEntry, bool, error) {
			out, t, s, changed, err := takeOverEntries(entries, c.fieldManager)
			taken, skipped = t, s
			return out, changed, err
		},
	)
	if err != nil {
		return nil, nil, nil, err
	}
	if !changed {
		return written, nil, skipped, nil
	}
	return written, taken, skipped, nil
}

// ReleaseEntry removes path from manager's applied field set on a live
// object when another manager, recorded at the same API version, owns the
// same path; it reports whether it changed anything. It is the explicit
// hand-over takeover never does between this provider's own managers: a
// pool releases its worker class entry from the cluster's manager once the
// pool's own apply co-owns it (B1). A path no other manager owns is never
// released, so nothing is orphaned.
func (c *ObjectClient) ReleaseEntry(
	ctx context.Context,
	gvk schema.GroupVersionKind,
	namespace, name, manager string,
	path fieldpath.Path,
) (bool, error) {
	keys := make([]string, 0, len(path))
	for _, pe := range path {
		key, err := fieldpath.SerializePathElement(pe)
		if err != nil {
			return false, fmt.Errorf("releasing %s: %w", path, err)
		}
		keys = append(keys, key)
	}
	res, err := c.resource(gvk, namespace)
	if err != nil {
		return false, err
	}
	live, err := res.Get(ctx, name, meta_v1.GetOptions{})
	if err != nil {
		return false, fmt.Errorf("reading %s %s/%s: %w", gvk.Kind, namespace, name, err)
	}
	_, changed, err := c.rewriteManagedFields(
		ctx,
		res,
		live,
		func() string {
			return fmt.Sprintf("releasing %s of %s %s/%s from %s",
				path, gvk.Kind, namespace, name, manager)
		},
		func(entries []meta_v1.ManagedFieldsEntry) ([]meta_v1.ManagedFieldsEntry, bool, error) {
			return releaseEntry(entries, manager, keys)
		},
	)
	return changed, err
}

// releaseEntry returns entries with keys removed from manager's applied set
// when another entry at the same API version owns them, and whether it
// removed them.
func releaseEntry(
	entries []meta_v1.ManagedFieldsEntry,
	manager string,
	keys []string,
) ([]meta_v1.ManagedFieldsEntry, bool, error) {
	i := slices.IndexFunc(entries, func(e meta_v1.ManagedFieldsEntry) bool {
		return e.Manager == manager && e.Operation == meta_v1.ManagedFieldsOperationApply &&
			e.Subresource == ""
	})
	if i < 0 || entries[i].FieldsV1 == nil {
		return entries, false, nil
	}
	var mine map[string]any
	if err := json.Unmarshal(entries[i].FieldsV1.GetRawBytes(), &mine); err != nil {
		return nil, false, fmt.Errorf("decoding %s's managed fields: %w", manager, err)
	}
	if !hasFieldPath(mine, keys) {
		return entries, false, nil
	}
	coOwned := false
	for j, e := range entries {
		if j == i || e.FieldsV1 == nil || e.Subresource != "" ||
			e.APIVersion != entries[i].APIVersion {
			continue
		}
		var theirs map[string]any
		if err := json.Unmarshal(e.FieldsV1.GetRawBytes(), &theirs); err != nil {
			return nil, false, fmt.Errorf("decoding %s's managed fields: %w", e.Manager, err)
		}
		if hasFieldPath(theirs, keys) {
			coOwned = true
			break
		}
	}
	if !coOwned {
		return entries, false, nil
	}
	removeFieldPath(mine, keys)
	out := slices.Clone(entries)
	if len(mine) == 0 {
		return slices.Delete(out, i, i+1), true, nil
	}
	raw, err := json.Marshal(mine)
	if err != nil {
		return nil, false, fmt.Errorf("encoding %s's managed fields: %w", manager, err)
	}
	out[i].FieldsV1 = meta_v1.NewFieldsV1(string(raw))
	return out, true, nil
}

// hasFieldPath reports whether a field set holds the path keys name.
func hasFieldPath(set map[string]any, keys []string) bool {
	for _, k := range keys {
		next, ok := set[k].(map[string]any)
		if !ok {
			return false
		}
		set = next
	}
	return true
}

// removeFieldPath deletes the path keys name from a field set, and every
// parent it leaves owning nothing.
func removeFieldPath(set map[string]any, keys []string) {
	if len(keys) == 0 {
		return
	}
	if len(keys) > 1 {
		child, ok := set[keys[0]].(map[string]any)
		if !ok {
			return
		}
		removeFieldPath(child, keys[1:])
		if len(child) > 0 {
			return
		}
	}
	delete(set, keys[0])
}

// rewriteManagedFields writes what rewrite makes of live's managedFields,
// with live's resourceVersion as the precondition, and on a concurrent write
// re-reads and rewrites again. It returns the object as written (live when
// rewrite changed nothing) and whether it wrote; describe names the rewrite
// in an error.
func (c *ObjectClient) rewriteManagedFields(
	ctx context.Context,
	res dynamic.ResourceInterface,
	live *unstructured.Unstructured,
	describe func() string,
	rewrite func([]meta_v1.ManagedFieldsEntry) ([]meta_v1.ManagedFieldsEntry, bool, error),
) (*unstructured.Unstructured, bool, error) {
	// A controller that reconciles the object (an IPAM pool's, say) writes it
	// between the read and the patch, sometimes several times in a row: each
	// conflict re-reads after a short, growing pause.
	const attempts = 8
	pause := 50 * time.Millisecond
	kind, namespace, name := live.GetKind(), live.GetNamespace(), live.GetName()
	for attempt := 1; ; attempt++ {
		entries, changed, err := rewrite(live.GetManagedFields())
		if err != nil || !changed {
			return live, false, err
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
			return nil, false, fmt.Errorf("encoding managed fields of %s: %w", name, err)
		}
		written, err := res.Patch(
			ctx,
			name,
			k8stypes.JSONPatchType,
			patch,
			meta_v1.PatchOptions{FieldManager: c.fieldManager},
		)
		if err == nil {
			return written, true, nil
		}
		if !apierrors.IsConflict(err) || attempt == attempts {
			return nil, false, fmt.Errorf("%s: %w", describe(), err)
		}
		select {
		case <-ctx.Done():
			return nil, false, fmt.Errorf("%s: %w", describe(), ctx.Err())
		case <-time.After(pause):
		}
		pause = min(2*pause, time.Second)
		// The client returns no object with an error: name the one being
		// re-read from what was read before.
		reread, err := res.Get(ctx, name, meta_v1.GetOptions{})
		if err != nil {
			return nil, false, fmt.Errorf(
				"re-reading %s %s/%s after a conflict: %w", kind, namespace, name, err,
			)
		}
		live = reread
	}
}

// takeOverEntries returns entries with the fields manager owns removed from
// every other applying manager's entry (see the rules above), the managers
// that lost fields, the applying managers left alone for being recorded at
// another API version, and whether anything changed.
func takeOverEntries(
	entries []meta_v1.ManagedFieldsEntry,
	manager string,
) ([]meta_v1.ManagedFieldsEntry, []string, []skippedManager, bool, error) {
	i := slices.IndexFunc(entries, func(e meta_v1.ManagedFieldsEntry) bool {
		return e.Manager == manager && e.Operation == meta_v1.ManagedFieldsOperationApply &&
			e.Subresource == ""
	})
	if i < 0 || entries[i].FieldsV1 == nil {
		return entries, nil, nil, false, nil
	}
	mine := entries[i]
	var owned map[string]any
	if err := json.Unmarshal(mine.FieldsV1.GetRawBytes(), &owned); err != nil {
		return nil, nil, nil, false, fmt.Errorf("decoding %s's managed fields: %w", manager, err)
	}

	out := make([]meta_v1.ManagedFieldsEntry, 0, len(entries))
	var taken []string
	var skipped []skippedManager
	for _, e := range entries {
		if e.Manager == manager || e.Operation != meta_v1.ManagedFieldsOperationApply ||
			e.Subresource != "" || e.FieldsV1 == nil || ownManager(e.Manager) {
			out = append(out, e)
			continue
		}
		if e.APIVersion != mine.APIVersion {
			skipped = append(skipped, skippedManager{
				Manager:    e.Manager,
				APIVersion: e.APIVersion,
				AppliedAt:  mine.APIVersion,
			})
			out = append(out, e)
			continue
		}
		var theirs map[string]any
		if err := json.Unmarshal(e.FieldsV1.GetRawBytes(), &theirs); err != nil {
			return nil, nil, nil, false, fmt.Errorf(
				"decoding %s's managed fields: %w",
				e.Manager,
				err,
			)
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
			return nil, nil, nil, false, fmt.Errorf(
				"encoding %s's managed fields: %w",
				e.Manager,
				err,
			)
		}
		e.FieldsV1 = meta_v1.NewFieldsV1(string(raw))
		out = append(out, e)
	}
	if len(taken) == 0 {
		return entries, nil, skipped, false, nil
	}
	slices.Sort(taken)
	return out, slices.Compact(taken), skipped, true, nil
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

// ReleaseIfShared removes manager's applied entries from a live object when
// another of this provider's managers (another pool, the cluster) applies it
// too, and reports whether it did: the caller deletes an object it alone
// applied. Controllers and other tools do not count: CAPT's writes to a
// Hardware do not keep it. A missing object is not shared.
func (c *ObjectClient) ReleaseIfShared(
	ctx context.Context,
	gvk schema.GroupVersionKind,
	namespace, name, manager string,
) (bool, error) {
	res, err := c.resource(gvk, namespace)
	if err != nil {
		return false, err
	}
	live, err := res.Get(ctx, name, meta_v1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading %s %s/%s: %w", gvk.Kind, namespace, name, err)
	}
	_, changed, err := c.rewriteManagedFields(
		ctx,
		res,
		live,
		func() string {
			return fmt.Sprintf("releasing %s %s/%s from %s", gvk.Kind, namespace, name, manager)
		},
		func(entries []meta_v1.ManagedFieldsEntry) ([]meta_v1.ManagedFieldsEntry, bool, error) {
			shared := slices.ContainsFunc(entries, func(e meta_v1.ManagedFieldsEntry) bool {
				return e.Manager != manager && ownManager(e.Manager) &&
					e.Operation == meta_v1.ManagedFieldsOperationApply && e.Subresource == ""
			})
			if !shared {
				return entries, false, nil
			}
			out := slices.DeleteFunc(
				slices.Clone(entries),
				func(e meta_v1.ManagedFieldsEntry) bool {
					return e.Manager == manager &&
						e.Operation == meta_v1.ManagedFieldsOperationApply
				},
			)
			return out, len(out) != len(entries), nil
		},
	)
	if err != nil {
		return false, err
	}
	if changed {
		return true, nil
	}
	// Shared but holding nothing of manager's: still not this pool's to delete.
	return slices.ContainsFunc(live.GetManagedFields(), func(e meta_v1.ManagedFieldsEntry) bool {
		return e.Manager != manager && ownManager(e.Manager) &&
			e.Operation == meta_v1.ManagedFieldsOperationApply && e.Subresource == ""
	}), nil
}
