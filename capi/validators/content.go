// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package validators

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/coreos"
)

// stringCheck is a string validator from a description and a check that
// returns the reason a value is invalid, or "".
type stringCheck struct {
	summary     string
	description string
	check       func(string) string
}

func (v stringCheck) Description(context.Context) string { return v.description }

func (v stringCheck) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v stringCheck) ValidateString(
	_ context.Context,
	req validator.StringRequest,
	resp *validator.StringResponse,
) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if reason := v.check(req.ConfigValue.ValueString()); reason != "" {
		resp.Diagnostics.AddAttributeError(req.Path, v.summary, reason)
	}
}

// SHA256Validator validates a hex-encoded SHA-256 digest.
func SHA256Validator() validator.String {
	return stringCheck{
		summary:     "Invalid SHA-256",
		description: "value must be a hex SHA-256 (64 hexadecimal digits)",
		check: func(s string) string {
			if !coreos.ValidSHA256(s) {
				return fmt.Sprintf("Value %q is not a hex SHA-256 (64 hexadecimal digits).", s)
			}
			return ""
		},
	}
}

// HTTPURLValidator validates an absolute http or https URL.
func HTTPURLValidator() validator.String {
	return stringCheck{
		summary:     "Invalid URL",
		description: "value must be an http or https URL",
		check: func(s string) string {
			u, err := url.Parse(s)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Sprintf("Value %q is not an http or https URL.", s)
			}
			return ""
		},
	}
}

// HostPortValidator validates a listen address, host:port (the host may be
// empty for every interface).
func HostPortValidator() validator.String {
	return stringCheck{
		summary:     "Invalid Address",
		description: "value must be host:port, such as `0.0.0.0:8087`",
		check: func(s string) string {
			if _, port, err := net.SplitHostPort(s); err != nil || port == "" {
				return fmt.Sprintf("Value %q is not host:port.", s)
			}
			return ""
		},
	}
}

// IgnitionValidator validates an Ignition config: JSON with an
// ignition.version of spec 3.
func IgnitionValidator() validator.String {
	return stringCheck{
		summary:     "Invalid Ignition Config",
		description: "value must be an Ignition config (JSON, spec 3.x)",
		check: func(s string) string {
			if err := coreos.ValidateIgnition(s); err != nil {
				return fmt.Sprintf("Not a usable Ignition config: %s.", err)
			}
			return ""
		},
	}
}

// KernelArgValidator validates one kernel argument: no whitespace (it would
// split) and no # (the karg embed areas are #-padded).
func KernelArgValidator() validator.String {
	return stringCheck{
		summary:     "Invalid Kernel Argument",
		description: "value must be one kernel argument without whitespace or #",
		check: func(s string) string {
			if err := coreos.ValidateKernelArg(s); err != nil {
				return strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + "."
			}
			return ""
		},
	}
}
