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
	// A controller that reconciles the object (an IPAM pool's, say) writes it
	// between the read and the patch, sometimes several times in a row: each
	// conflict re-reads after a short, growing pause.
	const attempts = 8
	pause := 50 * time.Millisecond
	kind, namespace, name := live.GetKind(), live.GetNamespace(), live.GetName()
	for attempt := 1; ; attempt++ {
		entries, taken, skipped, changed, err := takeOverEntries(
			live.GetManagedFields(),
			c.fieldManager,
		)
		if err != nil || !changed {
			return live, nil, skipped, err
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
			return nil, nil, nil, fmt.Errorf("encoding managed fields of %s: %w", name, err)
		}
		written, err := res.Patch(
			ctx,
			name,
			k8stypes.JSONPatchType,
			patch,
			meta_v1.PatchOptions{FieldManager: c.fieldManager},
		)
		if err == nil {
			return written, taken, skipped, nil
		}
		if !apierrors.IsConflict(err) || attempt == attempts {
			return nil, nil, nil, fmt.Errorf(
				"taking over fields of %s %s/%s from %s: %w",
				kind,
				namespace,
				name,
				strings.Join(taken, ", "),
				err,
			)
		}
		select {
		case <-ctx.Done():
			return nil, nil, nil, fmt.Errorf(
				"taking over fields of %s %s/%s: %w",
				kind,
				namespace,
				name,
				ctx.Err(),
			)
		case <-time.After(pause):
		}
		pause = min(2*pause, time.Second)
		// The client returns no object with an error: name the one being
		// re-read from what was read before.
		reread, err := res.Get(ctx, name, meta_v1.GetOptions{})
		if err != nil {
			return nil, nil, nil, fmt.Errorf(
				"re-reading %s %s/%s after a conflict: %w",
				kind,
				namespace,
				name,
				err,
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
