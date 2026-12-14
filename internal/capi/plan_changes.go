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

	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// maxLeafChanges bounds the field changes listed for one object.
const maxLeafChanges = 10

// ObjectChanges are the changes an apply of rendered makes on the cluster
// client reaches that a plan cannot show, one line each: the objects it
// creates, the ClusterClass fields it changes and the worker classes it
// adds, with takeOver the other appliers whose fields it takes, the BMC
// passwords it sends again, and the install Task fields another tool
// updated that the forced apply writes over (B5). An object that cannot be
// read is named as such.
func ObjectChanges(
	ctx context.Context,
	client *ObjectClient,
	rendered []unstructured.Unstructured,
	takeOver bool,
) []string {
	var created, changed, taken, resent, forced, unread []string
	for i := range rendered {
		obj := &rendered[i]
		id := fmt.Sprintf("%s %s/%s", obj.GetKind(), obj.GetNamespace(), obj.GetName())
		if isCredentials(obj) {
			// The password sent under its own manager (ApplyCredentials)
			// into the Secret listed beside it.
			resent = append(resent, "re-sends the BMC password in "+id)
			continue
		}
		live, err := client.Get(ctx, obj.GroupVersionKind(), obj.GetNamespace(), obj.GetName())
		switch {
		case errors.Is(err, ErrObjectNotFound):
			created = append(created, "creates "+id)
			continue
		case err != nil:
			unread = append(unread, fmt.Sprintf("cannot read %s: %v", id, err))
			continue
		}
		if obj.GetKind() == "ClusterClass" {
			changed = append(changed, classChanges(id, obj, live)...)
		}
		if takeOver {
			if managers := foreignAppliers(live); len(managers) > 0 {
				taken = append(taken, fmt.Sprintf(
					"takes over fields of %s (%s)", id, strings.Join(managers, ", ")))
			}
		}
		if obj.GroupVersionKind() == stackTaskGVK {
			forced = append(forced, updatedFields(id, obj, live)...)
		}
	}
	var out []string
	for _, group := range [][]string{created, changed, taken, resent, forced, unread} {
		out = append(out, group...)
	}
	return out
}

// isCredentials reports the password-only Secret CredentialsSecrets renders.
func isCredentials(obj *unstructured.Unstructured) bool {
	data, _, _ := unstructured.NestedMap(obj.Object, "data")
	_, ok := data["password"]
	return obj.GetKind() == "Secret" && ok && len(data) == 1
}

// classChanges are the worker classes rendered adds to the live class and
// the fields it sets elsewhere to other values.
func classChanges(id string, rendered, live *unstructured.Unstructured) []string {
	var out []string
	liveClasses := workerClassNames(live)
	for _, name := range workerClassNames(rendered) {
		if !slices.Contains(liveClasses, name) {
			out = append(out, fmt.Sprintf("%s: adds worker class %s", id, name))
		}
	}
	r, _, _ := unstructured.NestedMap(rendered.Object, "spec")
	l, _, _ := unstructured.NestedMap(live.Object, "spec")
	delete(r, "workers")
	delete(l, "workers")
	leaves := leafChanges("spec", jsonValue(r), jsonValue(l))
	if len(leaves) > maxLeafChanges {
		leaves = append(leaves[:maxLeafChanges],
			fmt.Sprintf("and %d more", len(leaves)-maxLeafChanges))
	}
	for _, leaf := range leaves {
		out = append(out, fmt.Sprintf("%s: %s", id, leaf))
	}
	return out
}

// workerClassNames are the class's machine-deployment worker classes.
func workerClassNames(class *unstructured.Unstructured) []string {
	entries, _, _ := unstructured.NestedSlice(class.Object, "spec", "workers", "machineDeployments")
	var out []string
	for _, e := range entries {
		if m, ok := e.(map[string]any); ok {
			if name, ok := m["class"].(string); ok {
				out = append(out, name)
			}
		}
	}
	return out
}

// jsonValue is v through JSON, so integers compare with the float64 a
// decoded object holds.
func jsonValue(v any) any {
	raw, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

// leafChanges are the fields rendered sets to a value live does not hold,
// as "path: live -> rendered". Fields only live holds are left alone, as a
// server-side apply leaves them.
func leafChanges(path string, rendered, live any) []string {
	switch r := rendered.(type) {
	case map[string]any:
		l, ok := live.(map[string]any)
		if !ok {
			break
		}
		keys := make([]string, 0, len(r))
		for k := range r {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var out []string
		for _, k := range keys {
			out = append(out, leafChanges(path+"."+k, r[k], l[k])...)
		}
		return out
	case []any:
		l, ok := live.([]any)
		if !ok || len(l) != len(r) {
			break
		}
		var out []string
		for i := range r {
			out = append(out, leafChanges(fmt.Sprintf("%s[%d]", path, i), r[i], l[i])...)
		}
		return out
	}
	rj, _ := json.Marshal(rendered)
	lj, _ := json.Marshal(live)
	if string(rj) == string(lj) {
		return nil
	}
	return []string{fmt.Sprintf("%s: %s -> %s", path, short(lj), short(rj))}
}

// short is a JSON value cut to 80 bytes.
func short(raw []byte) string {
	if len(raw) > 80 {
		return string(raw[:77]) + "..."
	}
	return string(raw)
}

// foreignAppliers are the managers other than this provider's that applied
// fields of live at its API version, sorted.
func foreignAppliers(live *unstructured.Unstructured) []string {
	var out []string
	for _, e := range live.GetManagedFields() {
		if e.Operation != meta_v1.ManagedFieldsOperationApply || e.Subresource != "" ||
			ownManager(e.Manager) || e.APIVersion != live.GetAPIVersion() {
			continue
		}
		if !slices.Contains(out, e.Manager) {
			out = append(out, e.Manager)
		}
	}
	slices.Sort(out)
	return out
}

// updatedFields are, per manager that updated live (not applied it), the
// spec fields it owns that rendered sets: what a forced apply takes.
func updatedFields(id string, rendered, live *unstructured.Unstructured) []string {
	spec, _, _ := unstructured.NestedMap(rendered.Object, "spec")
	var out []string
	for _, e := range live.GetManagedFields() {
		if e.Operation != meta_v1.ManagedFieldsOperationUpdate || e.Subresource != "" ||
			ownManager(e.Manager) || e.FieldsV1 == nil {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal(e.FieldsV1.GetRawBytes(), &fields); err != nil {
			continue
		}
		owned, _ := fields["f:spec"].(map[string]any)
		var paths []string
		for k := range owned {
			name, ok := strings.CutPrefix(k, "f:")
			if _, set := spec[name]; ok && set {
				paths = append(paths, "spec."+name)
			}
		}
		if len(paths) == 0 {
			continue
		}
		slices.Sort(paths)
		out = append(out, fmt.Sprintf(
			"writes with force over %s: %s (%s)", id, e.Manager, strings.Join(paths, ", ")))
	}
	return out
}
