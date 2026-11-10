// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// classWithVariables is a node group's class with imageFactory.extensions
// as the list(string) the talos example configures.
func classWithVariables(t *testing.T, extensions ...string) types.Object {
	t.Helper()
	ctx := context.Background()
	list, d := types.ListValueFrom(ctx, types.StringType, extensions)
	if d.HasError() {
		t.Fatal(d)
	}
	factory := types.ObjectValueMust(
		map[string]attr.Type{"extensions": types.ListType{ElemType: types.StringType}},
		map[string]attr.Value{"extensions": list},
	)
	vars := types.ObjectValueMust(
		map[string]attr.Type{"imageFactory": factory.Type(ctx)},
		map[string]attr.Value{"imageFactory": factory},
	)
	class, d := types.ObjectValueFrom(ctx, nodeGroupClassAttrTypes(), nodeGroupClassModel{
		Name:      types.StringValue("amd64"),
		Variables: types.DynamicValue(vars),
	})
	if d.HasError() {
		t.Fatal(d)
	}
	return class
}

// Read rebuilds the overrides from the object, where a list comes back as a
// tuple; equal overrides keep the configured value, so the next plan after
// an apply is empty. Overrides that differ are drift and take the live value.
func TestDrift_ClassVariablesKeepTheirType(t *testing.T) {
	ctx := context.Background()
	r := &machineDeploymentResource{}

	data := machineDeploymentResourceModel{Class: classWithVariables(t, "a", "b")}
	prior := data.Class
	live := liveNodeGroup{
		Class: "amd64",
		Variables: map[string]any{
			"imageFactory": map[string]any{"extensions": []any{"a", "b"}},
		},
	}
	if d := r.drift(ctx, &data, live); d.HasError() {
		t.Fatal(d)
	}
	if !data.Class.Equal(prior) {
		t.Errorf("equal overrides must keep the configured value:\n%s\nwant\n%s", data.Class, prior)
	}

	live.Variables["imageFactory"] = map[string]any{"extensions": []any{"a", "c"}}
	if d := r.drift(ctx, &data, live); d.HasError() {
		t.Fatal(d)
	}
	if data.Class.Equal(prior) {
		t.Error("changed overrides are drift and must take the live value")
	}
}
