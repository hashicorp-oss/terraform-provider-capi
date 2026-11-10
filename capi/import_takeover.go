// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// The first update after an import takes the fields this provider applies
// over from the field managers that applied the objects before
// (internal/capi/takeover.go): until then the old manager keeps its share,
// and a field or list item the configuration drops would stay on the object.
// Every resource that imports marks its state (privateKeyImport); its first
// update applies in take-over mode, warns with what it took (and with what it
// could not take: a manager recorded at another API version), and clears the
// mark. capi_cluster and capi_machine_deployment first re-apply the imported
// state itself, so a removal in that same update is not lost.

// markImported records that the next update is the first after an import.
func markImported(ctx context.Context, w privateWriter) diag.Diagnostics {
	return savePrivateJSON(ctx, w, privateKeyImport, importMarker{Version: importMarkerVersion})
}

// takeOverAfterImport returns the report the first update after an import
// takes over into, or nil for any other update.
func takeOverAfterImport(
	ctx context.Context,
	r privateReader,
) (*capi.TakeOverReport, diag.Diagnostics) {
	imported, diags := importPending(ctx, r)
	if !imported {
		return nil, diags
	}
	return &capi.TakeOverReport{}, diags
}

// addTakeOverWarning reports what an update took over and what it left to
// managers recorded at another API version (a TakeOverReport), once: the
// tool that applied these objects before should know it no longer owns those
// fields, and the user should know which fields it still does.
func addTakeOverWarning(
	ctx context.Context,
	diags *diag.Diagnostics,
	report *capi.TakeOverReport,
) {
	addTakeOverWarnings(ctx, diags, report.Summary(), report.SkippedSummary())
}

// addTakeOverWarnings adds the warning for the fields taken over (taken, a
// TakeOverReport summary) and the one for the managers left alone (skipped,
// its skipped summary); an empty summary adds nothing. Each is an event of
// the operation too.
func addTakeOverWarnings(ctx context.Context, diags *diag.Diagnostics, taken, skipped string) {
	if taken != "" {
		lines := strings.Split(taken, "\n")
		capi.OperationFrom(ctx).Eventf(
			capi.EventNormal,
			"FieldsTakenOver",
			"took the configured fields over from other field managers on %d object(s): %s",
			len(lines),
			strings.Join(lines, "; "),
		)
		diags.AddWarning(
			"Fields taken over from other field managers",
			"This is the first apply since the import. The field managers that applied these "+
				"objects before no longer own the fields this configuration sets, so a field "+
				"dropped from the configuration is now removed from the object:\n\n"+taken+
				"\n\nA tool that still applies these objects takes its share back on its next run.",
		)
	}
	if skipped != "" {
		lines := strings.Split(skipped, "\n")
		capi.OperationFrom(ctx).Eventf(
			capi.EventWarning,
			"FieldsNotTakenOver",
			"left the fields of %d manager(s) recorded at another API version alone: %s",
			len(lines),
			strings.Join(lines, "; "),
		)
		diags.AddWarning(
			"Fields still owned by other field managers",
			"This is the first apply since the import. These field managers applied the "+
				"objects at another API version, whose field paths this provider cannot "+
				"compare with its own, so they keep their share of the fields this "+
				"configuration sets. A field or list item dropped from the configuration "+
				"stays on the object while such a manager owns it:\n\n"+skipped+
				"\n\nRe-run that tool once at the current API version so its entry can be "+
				"taken over on a later apply, or remove its managedFields entry if the tool "+
				"is retired.",
		)
	}
}
