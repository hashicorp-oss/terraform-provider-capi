// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package validators

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestValidators(t *testing.T) {
	for _, tc := range []struct {
		name  string
		v     validator.String
		value types.String
		valid bool
	}{
		{"cidr v4", CIDRValidator(), types.StringValue("10.42.0.0/16"), true},
		{"cidr v6", CIDRValidator(), types.StringValue("fda1:b2c3:d4e5:1::/127"), true},
		{"cidr bare address", CIDRValidator(), types.StringValue("10.42.0.1"), false},
		{"ip v4", IPAddressValidator(), types.StringValue("10.1.40.100"), true},
		{"ip v6", IPAddressValidator(), types.StringValue("fda1:b2c3:d4e5:1::1"), true},
		{"ip hostname", IPAddressValidator(), types.StringValue("talos.local"), false},
		{"mac", MACAddressValidator(), types.StringValue("88:a2:9e:87:76:6c"), true},
		{"mac short", MACAddressValidator(), types.StringValue("88:a2:9e"), false},
		{"duration", DurationValidator(), types.StringValue("1h30m"), true},
		{"duration unitless", DurationValidator(), types.StringValue("90"), false},
		{"duration zero", DurationValidator(), types.StringValue("0s"), false},
		{"sha256", SHA256Validator(), types.StringValue(strings.Repeat("aB", 32)), true},
		{"sha256 short", SHA256Validator(), types.StringValue("abc"), false},
		{"sha256 not hex", SHA256Validator(), types.StringValue(strings.Repeat("zz", 32)), false},
		{"url", HTTPURLValidator(), types.StringValue("http://10.1.40.5:8087"), true},
		{"url https", HTTPURLValidator(), types.StringValue("https://files.lab/x.iso"), true},
		{"url ftp", HTTPURLValidator(), types.StringValue("ftp://files.lab/x.iso"), false},
		{"url path", HTTPURLValidator(), types.StringValue("/srv/x.iso"), false},
		{"host:port", HostPortValidator(), types.StringValue("0.0.0.0:8087"), true},
		{"host:port any", HostPortValidator(), types.StringValue(":8087"), true},
		{"host:port no port", HostPortValidator(), types.StringValue("0.0.0.0"), false},
		{"ignition", IgnitionValidator(), types.StringValue(`{"ignition":{"version":"3.4.0"}}`), true},
		{"ignition v2", IgnitionValidator(), types.StringValue(`{"ignition":{"version":"2.3.0"}}`), false},
		{"ignition no version", IgnitionValidator(), types.StringValue(`{"storage":{}}`), false},
		{"ignition not json", IgnitionValidator(), types.StringValue("variant: fcos"), false},
		{"karg", KernelArgValidator(), types.StringValue("console=ttyS0,115200n8"), true},
		{"karg space", KernelArgValidator(), types.StringValue("a b"), false},
		{"karg hash", KernelArgValidator(), types.StringValue("a#b"), false},
		{"null is skipped", DurationValidator(), types.StringNull(), true},
		{"unknown is skipped", MACAddressValidator(), types.StringUnknown(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &validator.StringResponse{}
			tc.v.ValidateString(
				context.Background(),
				validator.StringRequest{Path: path.Root("x"), ConfigValue: tc.value},
				resp,
			)
			if got := !resp.Diagnostics.HasError(); got != tc.valid {
				t.Errorf("valid = %v, want %v: %v", got, tc.valid, resp.Diagnostics)
			}
			if tc.v.Description(context.Background()) == "" {
				t.Error("every validator describes itself")
			}
		})
	}
}
