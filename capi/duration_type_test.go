// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestDurationValue_SemanticEquals(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		prior, proposed string
		want            bool
	}{
		{"5m", "5m0s", true},
		{"10m", "10m0s", true},
		{"1h", "1h0m0s", true},
		{"90s", "1m30s", true},
		{"5m", "6m", false},
		{"5m", "nonsense", false},
	} {
		got, d := durationValueOf(tc.proposed).StringSemanticEquals(ctx, durationValueOf(tc.prior))
		if d.HasError() {
			t.Fatalf("%s vs %s: %v", tc.proposed, tc.prior, d)
		}
		if got != tc.want {
			t.Errorf("%q semantically equals %q = %v, want %v", tc.proposed, tc.prior, got, tc.want)
		}
	}
	if eq, _ := durationNull().StringSemanticEquals(ctx, durationNull()); eq {
		t.Error("null is never semantically equal: the framework handles it")
	}
	if eq, d := durationValueOf("5m").StringSemanticEquals(ctx, types.StringValue("5m")); eq ||
		!d.HasError() {
		t.Error("a plain string is another type, which is a provider bug")
	}
}

func TestDurationType_Values(t *testing.T) {
	ctx := context.Background()
	v, err := durationType{}.ValueFromTerraform(ctx, tftypes.NewValue(tftypes.String, "5m"))
	if err != nil {
		t.Fatal(err)
	}
	dv, ok := v.(durationValue)
	if !ok || dv.ValueString() != "5m" || !dv.Type(ctx).Equal(durationType{}) {
		t.Errorf("ValueFromTerraform = %#v", v)
	}
	if (durationType{}).Equal(types.StringType) ||
		durationValueOf("5m").Equal(types.StringValue("5m")) {
		t.Error("a duration and a plain string are different types")
	}
	if !durationValueOf("5m").Equal(durationValueOf("5m")) ||
		durationValueOf("5m").Equal(durationValueOf("5m0s")) {
		t.Error("Equal compares the spelling; StringSemanticEquals compares the duration")
	}
	if !durationNull().IsNull() || durationValueOf("").IsNull() {
		t.Error("durationNull is null, an empty spelling is not")
	}
}
