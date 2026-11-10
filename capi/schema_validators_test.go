// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dsschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// clusterAttributeAt returns the cluster resource's attribute at the nested
// names.
func clusterAttributeAt(t *testing.T, names ...string) schema.Attribute {
	t.Helper()
	resp := &resource.SchemaResponse{}
	NewClusterResource().Schema(context.Background(), resource.SchemaRequest{}, resp)
	attrs := resp.Schema.Attributes
	var a schema.Attribute
	for _, name := range names {
		var ok bool
		a, ok = attrs[name]
		if !ok {
			t.Fatalf("no attribute %q", name)
		}
		if nested, ok := a.(schema.SingleNestedAttribute); ok {
			attrs = nested.Attributes
		}
	}
	return a
}

func stringValidatorsAccept(
	t *testing.T,
	validators []validator.String,
	value string,
) bool {
	t.Helper()
	if len(validators) == 0 {
		t.Fatal("the attribute has no string validator")
	}
	for _, v := range validators {
		resp := &validator.StringResponse{}
		v.ValidateString(context.Background(), validator.StringRequest{
			Path:        path.Root("x"),
			ConfigValue: types.StringValue(value),
		}, resp)
		if resp.Diagnostics.HasError() {
			return false
		}
	}
	return true
}

func int64ValidatorsAccept(t *testing.T, validators []validator.Int64, value int64) bool {
	t.Helper()
	if len(validators) == 0 {
		t.Fatal("the attribute has no int64 validator")
	}
	for _, v := range validators {
		resp := &validator.Int64Response{}
		v.ValidateInt64(context.Background(), validator.Int64Request{
			Path:        path.Root("x"),
			ConfigValue: types.Int64Value(value),
		}, resp)
		if resp.Diagnostics.HasError() {
			return false
		}
	}
	return true
}

func TestClusterResource_Schema_BootValidators(t *testing.T) {
	device, ok := clusterAttributeAt(t, "management", "bootstrap", "boot", "device").(schema.StringAttribute)
	if !ok {
		t.Fatal("boot.device must be a StringAttribute")
	}
	for value, want := range map[string]bool{"cdrom": true, "usb": true, "CDROM": false, "nvme": false} {
		if got := stringValidatorsAccept(t, device.Validators, value); got != want {
			t.Errorf("boot.device = %q accepted = %v, want %v", value, got, want)
		}
	}
	attempts, ok := clusterAttributeAt(t, "management", "bootstrap", "boot", "attempts").(schema.Int64Attribute)
	if !ok {
		t.Fatal("boot.attempts must be an Int64Attribute")
	}
	for value, want := range map[int64]bool{0: false, -1: false, 1: true, 3: true} {
		if got := int64ValidatorsAccept(t, attempts.Validators, value); got != want {
			t.Errorf("boot.attempts = %d accepted = %v, want %v", value, got, want)
		}
	}
	port, ok := clusterAttributeAt(t, "network", "control_plane_endpoint", "port").(schema.Int64Attribute)
	if !ok {
		t.Fatal("control_plane_endpoint.port must be an Int64Attribute")
	}
	for value, want := range map[int64]bool{0: false, 65536: false, 1: true, 6443: true, 65535: true} {
		if got := int64ValidatorsAccept(t, port.Validators, value); got != want {
			t.Errorf("control_plane_endpoint.port = %d accepted = %v, want %v", value, got, want)
		}
	}
}

func TestProviderComponents_Schema_TypeValidator(t *testing.T) {
	resp := &datasource.SchemaResponse{}
	NewProviderComponentsDataSource().Schema(
		context.Background(),
		datasource.SchemaRequest{},
		resp,
	)
	typ, ok := resp.Schema.Attributes["type"].(dsschema.StringAttribute)
	if !ok {
		t.Fatal("type must be a StringAttribute")
	}
	for value, want := range map[string]bool{
		"core": true, "infrastructure": true, "bootstrap": true, "control_plane": true,
		"control-plane": true, "ipam": true, "addon": true,
		"controlplane": false, "runtime": false, "Core": false,
	} {
		if got := stringValidatorsAccept(t, typ.Validators, value); got != want {
			t.Errorf("type = %q accepted = %v, want %v", value, got, want)
		}
		if _, known := providerTypeFromSchema(value); known != want {
			t.Errorf("type = %q: the validator and providerTypeFromSchema disagree", value)
		}
	}
}
