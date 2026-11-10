// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
)

func TestDiagsError_RendersSummaryDetailAndPath(t *testing.T) {
	var d diag.Diagnostics
	d.AddWarning("Only a warning", "ignored by diagsError")
	d.AddAttributeError(
		path.Root("management").AtName("kubernetes"),
		"Invalid Attribute",
		"config_path is not a file",
	)
	d.AddError("Second error", "")
	err := diagsError("management", d)
	if err == nil {
		t.Fatal("diagsError returned nil for diagnostics holding errors")
	}
	got := err.Error()
	want := "management: management.kubernetes: Invalid Attribute: config_path is not a file; " +
		"Second error"
	if got != want {
		t.Errorf("diagsError = %q, want %q", got, want)
	}
	if strings.Contains(got, "{") || strings.Contains(got, "ignored by diagsError") {
		t.Errorf("diagsError leaks struct text or warnings: %q", got)
	}
}

func TestDiagsError_NilWithoutErrors(t *testing.T) {
	var d diag.Diagnostics
	if err := diagsError("x", d); err != nil {
		t.Errorf("diagsError(empty) = %v, want nil", err)
	}
	d.AddWarning("Just a warning", "detail")
	if err := diagsError("x", d); err != nil {
		t.Errorf("diagsError(warnings only) = %v, want nil", err)
	}
	if got := diagsText(d); got != "Just a warning: detail" {
		t.Errorf("diagsText = %q", got)
	}
}
