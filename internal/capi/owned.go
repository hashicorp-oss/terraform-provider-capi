// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// OwnedContent is the part of a live object one field manager applied: what
// a configuration applied through that manager states, and nothing a
// controller, a seed or another tool wrote next to it.
type OwnedContent struct {
	// Spec holds the spec fields the manager owns, with their live values;
	// nil when it owns none.
	Spec map[string]any
	// Labels and Annotations hold the keys the manager owns.
	Labels, Annotations map[string]string
}

// OwnedBy returns the part of live that manager applied, read from the
// object's managedFields, and whether the object records such an apply at
// the API version it was read at: an entry recorded at another version names
// fields by that version's paths, which cannot be laid over this one. A list
// the manager owns outright comes whole; of a list merged by key, by value
// or by index, only the items it owns.
func OwnedBy(live *unstructured.Unstructured, manager string) (*OwnedContent, bool, error) {
	for _, e := range live.GetManagedFields() {
		if e.Manager != manager || e.Operation != meta_v1.ManagedFieldsOperationApply ||
			e.Subresource != "" || e.FieldsV1 == nil || e.APIVersion != live.GetAPIVersion() {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal(e.FieldsV1.GetRawBytes(), &fields); err != nil {
			return nil, false, fmt.Errorf("decoding %s's managed fields: %w", manager, err)
		}
		out := &OwnedContent{}
		if owned, ok := fields["f:spec"].(map[string]any); ok {
			if spec, found, _ := unstructured.NestedMap(live.Object, "spec"); found {
				out.Spec, _ = ownedValue(spec, owned).(map[string]any)
			}
		}
		metadata, _ := fields["f:metadata"].(map[string]any)
		out.Labels = ownedStrings(live.GetLabels(), metadata["f:labels"])
		out.Annotations = ownedStrings(live.GetAnnotations(), metadata["f:annotations"])
		return out, true, nil
	}
	return nil, false, nil
}

// ownedStrings returns the entries of live a field set names; nil when it
// names none.
func ownedStrings(live map[string]string, fields any) map[string]string {
	set, _ := fields.(map[string]any)
	var out map[string]string
	for key := range set {
		name, ok := strings.CutPrefix(key, "f:")
		if !ok {
			continue
		}
		if v, found := live[name]; found {
			if out == nil {
				out = map[string]string{}
			}
			out[name] = v
		}
	}
	return out
}

// ownedValue restricts a live value to a field set (managedFields' FieldsV1,
// decoded): an empty set owns the value whole, a set naming only itself
// (".") the container without its content, and anything else the members it
// names.
func ownedValue(live any, fields map[string]any) any {
	members := 0
	for key := range fields {
		if key != "." {
			members++
		}
	}
	if len(fields) == 0 {
		return live
	}
	switch v := live.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, child := range fields {
			name, ok := strings.CutPrefix(key, "f:")
			if !ok {
				continue
			}
			if lv, found := v[name]; found {
				cm, _ := child.(map[string]any)
				out[name] = ownedValue(lv, cm)
			}
		}
		return out
	case []any:
		out := []any{}
		if members == 0 {
			return out
		}
		for i, item := range v {
			if child, ok := ownedItem(item, i, fields); ok {
				out = append(out, ownedValue(item, child))
			}
		}
		return out
	default:
		return live
	}
}

// ownedItem finds the field-set entry that names a list item: by its key
// fields (k:), by its value (v:) or by its index (i:).
func ownedItem(item any, index int, fields map[string]any) (map[string]any, bool) {
	for key, child := range fields {
		cm, _ := child.(map[string]any)
		switch {
		case strings.HasPrefix(key, "k:"):
			var keys map[string]any
			m, isMap := item.(map[string]any)
			if !isMap || json.Unmarshal([]byte(key[2:]), &keys) != nil || len(keys) == 0 {
				continue
			}
			match := true
			for k, want := range keys {
				if !sameJSON(m[k], want) {
					match = false
					break
				}
			}
			if match {
				return cm, true
			}
		case strings.HasPrefix(key, "v:"):
			var want any
			if json.Unmarshal([]byte(key[2:]), &want) == nil && sameJSON(item, want) {
				return nil, true
			}
		case strings.HasPrefix(key, "i:"):
			if n, err := strconv.Atoi(key[2:]); err == nil && n == index {
				return cm, true
			}
		}
	}
	return nil, false
}

// sameJSON compares a live value with one decoded from a field-set key,
// where every number is a float64.
func sameJSON(live, want any) bool {
	switch n := live.(type) {
	case int64:
		f, ok := want.(float64)
		return ok && f == float64(n)
	case int:
		f, ok := want.(float64)
		return ok && f == float64(n)
	}
	return reflect.DeepEqual(live, want)
}
