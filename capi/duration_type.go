// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// durationType is a string attribute holding a Go duration whose equal
// spellings are one value: an object stores `10m` as `10m0s`
// (time.Duration.String), and a Read that wrote that back over the
// configured `10m` would plan a change on every refresh. With this type the
// framework keeps the prior spelling after Create, Update and Read whenever
// the two parse to the same duration (basetypes.StringValuableWithSemanticEquals).
type durationType struct {
	basetypes.StringType
}

// Ensure the type and value satisfy the framework's custom-type interfaces.
var (
	_ basetypes.StringTypable                    = durationType{}
	_ basetypes.StringValuableWithSemanticEquals = durationValue{}
)

func (t durationType) Equal(o attr.Type) bool {
	_, ok := o.(durationType)
	return ok
}

func (t durationType) String() string { return "durationType" }

func (t durationType) ValueFromString(
	_ context.Context,
	in basetypes.StringValue,
) (basetypes.StringValuable, diag.Diagnostics) {
	return durationValue{StringValue: in}, nil
}

func (t durationType) ValueFromTerraform(
	ctx context.Context,
	in tftypes.Value,
) (attr.Value, error) {
	v, err := t.StringType.ValueFromTerraform(ctx, in)
	if err != nil {
		return nil, err
	}
	sv, ok := v.(basetypes.StringValue)
	if !ok {
		return nil, fmt.Errorf("unexpected value type %T for a duration", v)
	}
	return durationValue{StringValue: sv}, nil
}

func (t durationType) ValueType(context.Context) attr.Value { return durationValue{} }

// durationValue is a durationType value.
type durationValue struct {
	basetypes.StringValue
}

// durationValueOf is s as a duration value.
func durationValueOf(s string) durationValue {
	return durationValue{StringValue: basetypes.NewStringValue(s)}
}

// durationNull is the null duration value.
func durationNull() durationValue {
	return durationValue{StringValue: basetypes.NewStringNull()}
}

func (v durationValue) Equal(o attr.Value) bool {
	other, ok := o.(durationValue)
	if !ok {
		return false
	}
	return v.StringValue.Equal(other.StringValue)
}

func (v durationValue) Type(context.Context) attr.Type { return durationType{} }

// StringSemanticEquals reports whether other spells the same duration, so
// the framework keeps the prior value (the configured spelling).
func (v durationValue) StringSemanticEquals(
	_ context.Context,
	other basetypes.StringValuable,
) (bool, diag.Diagnostics) {
	o, ok := other.(durationValue)
	if !ok {
		var diags diag.Diagnostics
		diags.AddError(
			"Semantic Equality Check Error",
			fmt.Sprintf("Expected a duration value, got %T. This is a bug in the provider.", other),
		)
		return false, diags
	}
	if v.IsNull() || v.IsUnknown() || o.IsNull() || o.IsUnknown() {
		return false, nil
	}
	mine, err := time.ParseDuration(v.ValueString())
	if err != nil {
		return false, nil
	}
	theirs, err := time.ParseDuration(o.ValueString())
	if err != nil {
		return false, nil
	}
	return mine == theirs, nil
}
