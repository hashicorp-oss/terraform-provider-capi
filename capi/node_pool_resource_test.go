// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// The provider server builds every schema when it starts; a write-only or
// dynamic attribute the framework refuses inside a collection fails here.
func TestNodePoolSchema_StartsAndValidates(t *testing.T) {
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.GetProviderSchema(
		context.Background(),
		&tfprotov6.GetProviderSchemaRequest{},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Errorf("%s: %s", d.Summary, d.Detail)
		}
	}
	s, ok := resp.ResourceSchemas["capi_node_pool"]
	if !ok {
		t.Fatal("capi_node_pool is not registered")
	}
	var machines *tfprotov6.SchemaAttribute
	for _, a := range s.Block.Attributes {
		if a.Name == "machines" {
			machines = a
		}
	}
	if machines == nil || machines.NestedType == nil {
		t.Fatal("no machines map")
	}
	var bmc *tfprotov6.SchemaAttribute
	for _, a := range machines.NestedType.Attributes {
		if a.Name == "bmc" {
			bmc = a
		}
	}
	if bmc == nil || bmc.NestedType == nil {
		t.Fatal("no machines.bmc")
	}
	for _, a := range bmc.NestedType.Attributes {
		if a.Name == "password_wo" && (!a.WriteOnly || !a.Sensitive) {
			t.Error("machines.bmc.password_wo is not write-only and sensitive")
		}
	}
}

func poolSchema(t *testing.T) resource.SchemaResponse {
	t.Helper()
	var s resource.SchemaResponse
	(&nodePoolResource{}).Schema(context.Background(), resource.SchemaRequest{}, &s)
	if s.Diagnostics.HasError() {
		t.Fatal(s.Diagnostics)
	}
	return s
}

func validatePool(t *testing.T, edit func(m *nodePoolResourceModel)) []string {
	t.Helper()
	s := poolSchema(t)
	m := nullNodePoolModel()
	m.Name = types.StringValue("amd64")
	edit(&m)
	st := tfsdk.State{
		Schema: s.Schema,
		Raw:    tftypes.NewValue(s.Schema.Type().TerraformType(context.Background()), nil),
	}
	if d := st.Set(context.Background(), &m); d.HasError() {
		t.Fatal(d)
	}
	resp := &resource.ValidateConfigResponse{}
	(&nodePoolResource{}).ValidateConfig(
		context.Background(),
		resource.ValidateConfigRequest{Config: tfsdk.Config{Schema: s.Schema, Raw: st.Raw}},
		resp,
	)
	var out []string
	for _, d := range resp.Diagnostics.Errors() {
		out = append(out, d.Summary()+": "+d.Detail())
	}
	return out
}

func TestNodePool_RefusesThePlaceholderName(t *testing.T) {
	errs := validatePool(t, func(m *nodePoolResourceModel) {
		m.Class = types.StringValue("capi-placeholder")
	})
	if len(errs) != 1 || !strings.Contains(errs[0], "class") {
		t.Errorf("errors = %v, want one naming class", errs)
	}
	// class defaults to name, so the name is refused too.
	errs = validatePool(t, func(m *nodePoolResourceModel) {
		m.Name = types.StringValue("capi-placeholder")
	})
	if len(errs) != 1 || !strings.Contains(errs[0], "capi-placeholder") {
		t.Errorf("errors = %v, want one naming the placeholder", errs)
	}
	if errs := validatePool(t, func(*nodePoolResourceModel) {}); len(errs) != 0 {
		t.Errorf("a plain pool is refused: %v", errs)
	}
}

func TestNodePool_ReplicasAndAutoscalingExclusive(t *testing.T) {
	autoscaling := func(lo, hi int64) types.Object {
		return types.ObjectValueMust(autoscalingAttrTypes(), map[string]attr.Value{
			"min": types.Int64Value(lo), "max": types.Int64Value(hi),
		})
	}
	errs := validatePool(t, func(m *nodePoolResourceModel) {
		m.Replicas = types.Int64Value(2)
		m.Autoscaling = autoscaling(1, 3)
	})
	if len(errs) != 1 || !strings.Contains(errs[0], "autoscaling") {
		t.Errorf("errors = %v, want one naming autoscaling", errs)
	}
	errs = validatePool(t, func(m *nodePoolResourceModel) { m.Autoscaling = autoscaling(3, 1) })
	if len(errs) != 1 {
		t.Errorf("min above max: errors = %v, want one", errs)
	}
	if errs := validatePool(
		t,
		func(m *nodePoolResourceModel) { m.Autoscaling = autoscaling(1, 3) },
	); len(
		errs,
	) != 0 {
		t.Errorf("autoscaling alone is refused: %v", errs)
	}
}

// An unknown class (a value from another resource) is not refused at plan.
func TestNodePool_UnknownClassValidates(t *testing.T) {
	if errs := validatePool(t, func(m *nodePoolResourceModel) {
		m.Class = types.StringUnknown()
	}); len(errs) != 0 {
		t.Errorf("errors = %v", errs)
	}
}

// Ruling 3: class defaults to name.
func TestNodePool_ClassDefaultsToName(t *testing.T) {
	s := poolSchema(t)
	m := nullNodePoolModel()
	m.Name = types.StringValue("amd64")
	m.Class = types.StringUnknown()
	plan := tfsdk.Plan{
		Schema: s.Schema,
		Raw:    tftypes.NewValue(s.Schema.Type().TerraformType(context.Background()), nil),
	}
	if d := plan.Set(context.Background(), &m); d.HasError() {
		t.Fatal(d)
	}
	resp := &planmodifier.StringResponse{PlanValue: types.StringUnknown()}
	classDefaultsToName().PlanModifyString(context.Background(), planmodifier.StringRequest{
		ConfigValue: types.StringNull(),
		PlanValue:   types.StringUnknown(),
		Plan:        plan,
	}, resp)
	if resp.Diagnostics.HasError() || resp.PlanValue.ValueString() != "amd64" {
		t.Errorf("class planned %v (%v), want amd64", resp.PlanValue, resp.Diagnostics)
	}
	resp = &planmodifier.StringResponse{PlanValue: types.StringValue("amd64_amd")}
	classDefaultsToName().PlanModifyString(context.Background(), planmodifier.StringRequest{
		ConfigValue: types.StringValue("amd64_amd"),
		PlanValue:   types.StringValue("amd64_amd"),
		Plan:        plan,
	}, resp)
	if resp.PlanValue.ValueString() != "amd64_amd" {
		t.Errorf("a configured class planned %v", resp.PlanValue)
	}
}
