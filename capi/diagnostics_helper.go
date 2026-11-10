// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
)

// diagsError renders the error diagnostics in d as one error: each as
// `summary: detail`, led by its attribute path when it has one, joined by
// "; " after prefix. A diag.Diagnostics has no String method, so formatting
// it with %v prints Go struct text. Nil when d holds no error.
func diagsError(prefix string, d diag.Diagnostics) error {
	if !d.HasError() {
		return nil
	}
	return fmt.Errorf("%s: %s", prefix, diagsText(d.Errors()))
}

// diagsText renders every diagnostic in d as `summary: detail`, led by its
// attribute path when it has one, joined by "; ".
func diagsText(d diag.Diagnostics) string {
	parts := make([]string, 0, len(d))
	for _, e := range d {
		s := e.Summary()
		if detail := e.Detail(); detail != "" {
			s += ": " + detail
		}
		if wp, ok := e.(diag.DiagnosticWithPath); ok && !wp.Path().Equal(path.Empty()) {
			s = wp.Path().String() + ": " + s
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}
