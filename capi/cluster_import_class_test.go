// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// hclDynamic builds a dynamic value the way Terraform builds one from HCL:
// numbers parsed from their decimal form at cty's 512-bit precision, lists
// as tuples, maps as objects.
func hclDynamic(t *testing.T, v any) types.Dynamic {
	t.Helper()
	var build func(v any) attr.Value
	build = func(v any) attr.Value {
		switch x := v.(type) {
		case string:
			return types.StringValue(x)
		case bool:
			return types.BoolValue(x)
		case int, int64, float64:
			f, _, err := new(big.Float).SetPrec(512).Parse(fmt.Sprint(x), 10)
			if err != nil {
				t.Fatal(err)
			}
			return types.NumberValue(f)
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			attrs, typs := map[string]attr.Value{}, map[string]attr.Type{}
			for _, k := range keys {
				attrs[k] = build(x[k])
				typs[k] = attrs[k].Type(context.Background())
			}
			o, d := types.ObjectValue(typs, attrs)
			if d.HasError() {
				t.Fatal(d)
			}
			return o
		case []any:
			elems, typs := []attr.Value{}, []attr.Type{}
			for _, e := range x {
				a := build(e)
				elems, typs = append(elems, a), append(typs, a.Type(context.Background()))
			}
			tv, d := types.TupleValue(typs, elems)
			if d.HasError() {
				t.Fatal(d)
			}
			return tv
		}
		t.Fatalf("unsupported %T", v)
		return nil
	}
	return types.DynamicValue(build(v))
}

func talosClassInputs(variables map[string]any) *capi.ClusterInputs {
	replicas := int64(3)
	return &capi.ClusterInputs{
		KubernetesVersion:    "v1.37.0",
		Class:                &capi.ClassRef{Name: "talos", Namespace: "tinkerbell"},
		ControlPlaneReplicas: &replicas,
		Infrastructure:       "tinkerbell",
		ControlPlane:         "talos",
		ControlPlaneSpec: map[string]any{
			"controlPlaneConfig": map[string]any{"controlplane": map[string]any{
				"generateType": "controlplane", "talosVersion": "v1.13",
			}},
		},
		MachineSpec: map[string]any{"hardwareAffinity": map[string]any{"required": []any{
			map[string]any{
				"labelSelector": map[string]any{
					"matchLabels": map[string]any{"tinkerbell.org/role": "controlplane"},
				},
			},
		}}},
		ClassSpec: &capi.ClassSpec{
			Variables: []any{map[string]any{"name": "talosVersion", "required": true}},
			Patches:   []any{map[string]any{"name": "p", "definitions": []any{}}},
			Workers: map[string]capi.WorkerClassSpec{"general": {
				MachineSpec:   map[string]any{"templateInline": "x"},
				BootstrapSpec: map[string]any{"generateType": "worker", "talosVersion": "v1.13"},
			}},
		},
		TopologyVariables: variables,
		Recorded: map[string]capi.RecordedTemplate{
			capi.RoleClusterTemplate: {
				Name:       "talos",
				Hash:       "aaaa1111",
				Kind:       "TinkerbellClusterTemplate",
				APIVersion: "infrastructure.cluster.x-k8s.io/v1beta2",
			},
		},
	}
}

// talosClassConfig is the canonical configuration of talosClassInputs.
func talosClassConfig(t *testing.T, variables map[string]any) []setting {
	return []setting{
		{path.Root("name"), "talos"},
		{path.Root("namespace"), "tinkerbell"},
		{path.Root("kubernetes_version"), "v1.37.0"},
		{path.Root("infrastructure").AtName("provider"), "tinkerbell"},
		{path.Root("control_plane").AtName("provider"), "talos"},
		{path.Root("control_plane").AtName("replicas"), int64(3)},
		{
			path.Root("control_plane").AtName("spec"),
			hclDynamic(
				t,
				map[string]any{"controlPlaneConfig": map[string]any{"controlplane": map[string]any{
					"generateType": "controlplane", "talosVersion": "v1.13",
				}}},
			),
		},
		{
			path.Root("control_plane").AtName("machine_spec"),
			hclDynamic(t, map[string]any{"hardwareAffinity": map[string]any{"required": []any{
				map[string]any{
					"labelSelector": map[string]any{
						"matchLabels": map[string]any{"tinkerbell.org/role": "controlplane"},
					},
				},
			}}}),
		},
		{
			path.Root("class").AtName("variables"),
			hclDynamic(t, []any{map[string]any{"name": "talosVersion", "required": true}}),
		},
		{
			path.Root("class").AtName("patches"),
			hclDynamic(t, []any{map[string]any{"name": "p", "definitions": []any{}}}),
		},
		{
			path.Root("class").AtName("workers"),
			hclDynamic(t, map[string]any{"general": map[string]any{
				"machine_spec":   map[string]any{"templateInline": "x"},
				"bootstrap_spec": map[string]any{"generateType": "worker", "talosVersion": "v1.13"},
			}}),
		},
		{path.Root("variables"), hclDynamic(t, variables)},
		{path.Root("wait").AtName("conditions"), []string{"Available"}},
	}
}

func TestClusterResource_ImportThenPlan_Class(t *testing.T) {
	vars := map[string]any{"talosVersion": "v1.13"}
	stubImportedCluster(t, talosClassInputs(vars), false)
	prior, resp := importThenPlan(
		t,
		"tinkerbell/talos",
		configValue(t, talosClassConfig(t, vars)...),
	)
	assertNoOp(t, prior, resp)

	_, _, private := importViaServer(t, "tinkerbell/talos")
	var rec templateRecord
	if err := json.Unmarshal(private[privateKeyTemplates], &rec); err != nil {
		t.Fatalf("templates record: %v (%s)", err, private[privateKeyTemplates])
	}
	if rec.Current[capi.RoleClusterTemplate].Name != "talos" {
		t.Errorf("recorded = %+v, want the live name talos", rec.Current)
	}
}

// Review Focus 1: values read from the live class (JSON numbers, empty
// lists, nested objects) equal what the same HCL produces.
func TestClusterResource_ImportThenPlan_ClassDynamicRoundTrip(t *testing.T) {
	live := map[string]any{
		"replicas": int64(3),
		"ratio":    0.5,
		"empty":    []any{},
		"nested":   map[string]any{"a": map[string]any{"b": "c"}},
		"list":     []any{map[string]any{"k": "v"}, map[string]any{"k": "w"}},
	}
	hcl := map[string]any{
		"replicas": 3,
		"ratio":    0.5,
		"empty":    []any{},
		"nested":   map[string]any{"a": map[string]any{"b": "c"}},
		"list":     []any{map[string]any{"k": "v"}, map[string]any{"k": "w"}},
	}
	stubImportedCluster(t, talosClassInputs(live), false)
	prior, resp := importThenPlan(
		t,
		"tinkerbell/talos",
		configValue(t, talosClassConfig(t, hcl)...),
	)
	assertNoOp(t, prior, resp)
}
