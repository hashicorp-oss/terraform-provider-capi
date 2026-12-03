// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// The same content under a list or a tuple, a map or an object, is the same;
// anything a render could tell apart is not.
func TestSameContent(t *testing.T) {
	str := func(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }
	num := func(n int) tftypes.Value { return tftypes.NewValue(tftypes.Number, n) }
	list := func(v ...tftypes.Value) tftypes.Value {
		return tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, v)
	}
	tuple := func(v ...tftypes.Value) tftypes.Value {
		elems := make([]tftypes.Type, len(v))
		for i := range v {
			elems[i] = v[i].Type()
		}
		return tftypes.NewValue(tftypes.Tuple{ElementTypes: elems}, v)
	}
	set := func(v ...tftypes.Value) tftypes.Value {
		return tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, v)
	}
	object := func(v map[string]tftypes.Value) tftypes.Value {
		attrs := make(map[string]tftypes.Type, len(v))
		for k := range v {
			attrs[k] = v[k].Type()
		}
		return tftypes.NewValue(tftypes.Object{AttributeTypes: attrs}, v)
	}
	stringMap := func(v map[string]tftypes.Value) tftypes.Value {
		return tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, v)
	}
	for name, c := range map[string]struct {
		a, b tftypes.Value
		want bool
	}{
		"list and tuple": {list(str("a"), str("b")), tuple(str("a"), str("b")), true},
		"order matters":  {list(str("a"), str("b")), tuple(str("b"), str("a")), false},
		"length matters": {list(str("a")), tuple(str("a"), str("b")), false},
		"map and object": {
			stringMap(map[string]tftypes.Value{"k": str("v")}),
			object(map[string]tftypes.Value{"k": str("v")}),
			true,
		},
		"another member": {
			stringMap(map[string]tftypes.Value{"k": str("v")}),
			object(map[string]tftypes.Value{"k": str("v"), "n": num(1)}),
			false,
		},
		"a null member is not an absent one": {
			object(map[string]tftypes.Value{"k": str("v"), "n": tftypes.NewValue(tftypes.String, nil)}),
			object(map[string]tftypes.Value{"k": str("v")}),
			false,
		},
		"nested": {
			object(map[string]tftypes.Value{"order": list(str("IntelAMT")), "port": num(16993)}),
			object(map[string]tftypes.Value{"order": tuple(str("IntelAMT")), "port": num(16993)}),
			true,
		},
		"a string is not a number": {str("1"), num(1), false},
		"sets in any order":        {set(str("a"), str("b")), set(str("b"), str("a")), true},
		"a set is not a list":      {set(str("a")), list(str("a")), false},
		"unknown": {
			tuple(tftypes.NewValue(tftypes.String, tftypes.UnknownValue)),
			list(str("a")),
			false,
		},
	} {
		if got := sameContent(c.a, c.b); got != c.want {
			t.Errorf("%s: sameContent = %v, want %v", name, got, c.want)
		}
		if got := sameContent(c.b, c.a); got != c.want {
			t.Errorf("%s (reversed): sameContent = %v, want %v", name, got, c.want)
		}
	}
}

// Only dynamic attributes are replaced, at any depth of nested objects, and
// only where the content is the state's.
func TestPriorWhereSameContent(t *testing.T) {
	schema := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"name": tftypes.String,
		"spec": tftypes.DynamicPseudoType,
		"control_plane": tftypes.Object{AttributeTypes: map[string]tftypes.Type{
			"machine_spec": tftypes.DynamicPseudoType,
		}},
		"variables": tftypes.DynamicPseudoType,
	}}
	listOf := func(s ...string) tftypes.Value {
		v := make([]tftypes.Value, len(s))
		for i := range s {
			v[i] = tftypes.NewValue(tftypes.String, s[i])
		}
		return tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, v)
	}
	tupleOf := func(s ...string) tftypes.Value {
		v := make([]tftypes.Value, len(s))
		elems := make([]tftypes.Type, len(s))
		for i := range s {
			v[i], elems[i] = tftypes.NewValue(tftypes.String, s[i]), tftypes.String
		}
		return tftypes.NewValue(tftypes.Tuple{ElementTypes: elems}, v)
	}
	value := func(spec, machineSpec, variables tftypes.Value) tftypes.Value {
		return tftypes.NewValue(schema, map[string]tftypes.Value{
			"name": tftypes.NewValue(tftypes.String, "talos"),
			"spec": spec,
			"control_plane": tftypes.NewValue(
				schema.AttributeTypes["control_plane"],
				map[string]tftypes.Value{"machine_spec": machineSpec},
			),
			"variables": variables,
		})
	}
	state := value(tupleOf("a"), tupleOf("b"), tupleOf("c"))
	plan := value(listOf("a"), listOf("b"), listOf("changed"))

	var kept []string
	got, err := priorWhereSameContent(schema, plan, state, tftypes.NewAttributePath(), &kept)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 2 {
		t.Errorf("kept = %v, want spec and control_plane.machine_spec", kept)
	}
	var attrs, cp map[string]tftypes.Value
	if err := got.As(&attrs); err != nil {
		t.Fatal(err)
	}
	if err := attrs["control_plane"].As(&cp); err != nil {
		t.Fatal(err)
	}
	if !attrs["spec"].Type().Is(tftypes.Tuple{}) || !cp["machine_spec"].Type().Is(tftypes.Tuple{}) {
		t.Errorf(
			"spec is a %s, machine_spec a %s: want the state's tuples",
			attrs["spec"].Type(),
			cp["machine_spec"].Type(),
		)
	}
	if !attrs["variables"].Type().Is(tftypes.List{}) {
		t.Errorf("variables is a %s: a changed value stays the plan's", attrs["variables"].Type())
	}

	// Nothing to replace returns the plan itself.
	kept = nil
	same, err := priorWhereSameContent(schema, state, state, tftypes.NewAttributePath(), &kept)
	if err != nil || len(kept) != 0 || !same.Equal(state) {
		t.Errorf("an identical plan: kept %v, err %v", kept, err)
	}
}

// A configuration whose spec holds a list where the import recorded a tuple
// (a variable declared list(string)) plans the state's spec: Terraform
// compares types too, and planned an update showing no change.
func TestObjectResource_PlanKeepsTheStateWhereOnlyTypesDiffer(t *testing.T) {
	ctx := context.Background()
	t.Setenv("KUBE_CONFIG_PATH", importKubeconfig)
	client, _ := mergingObjectClient(t)
	stubObjectClient(t, client)
	live := newObject(gvkHardware, "tinkerbell", "nuc", nil, nil)
	live.Object["spec"] = map[string]any{
		"agentID": "b8:ae:ed:76:79:61",
		"order":   []any{"IntelAMT"},
	}
	if _, err := client.Apply(ctx, live, false); err != nil {
		t.Fatal(err)
	}
	prior, private := importHardware(t)

	spec := func(order ...string) types.Dynamic {
		elems := make([]attr.Value, len(order))
		for i := range order {
			elems[i] = types.StringValue(order[i])
		}
		return types.DynamicValue(types.ObjectValueMust(
			map[string]attr.Type{
				"agentID": types.StringType,
				"order":   types.ListType{ElemType: types.StringType},
			},
			map[string]attr.Value{
				"agentID": types.StringValue("b8:ae:ed:76:79:61"),
				"order":   types.ListValueMust(types.StringType, elems),
			},
		))
	}
	_, specChanged, changed := planAfterImport(t, prior, private, func(m *objectResourceModel) {
		m.Spec = spec("IntelAMT")
	})
	if specChanged || changed {
		t.Errorf(
			"a list for the imported tuple: spec changed %v, plan changed %v",
			specChanged,
			changed,
		)
	}
	_, specChanged, _ = planAfterImport(t, prior, private, func(m *objectResourceModel) {
		m.Spec = spec("gofish")
	})
	if !specChanged {
		t.Error("another element is a planned change")
	}
}
