// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// privateKeyTemplates holds the names of the templates a cluster (or a node
// group) generated, by role, and the revisions it replaced that something
// still referenced. Private state, so the names never show as drift and an
// import can record live names that do not follow the generator's scheme.
const privateKeyTemplates = "templates"

// templateRecordVersion is the version of templateRecord.
const templateRecordVersion = 1

// templateRecord is the value of privateKeyTemplates.
type templateRecord struct {
	Version int                              `json:"v"`
	Current map[string]capi.RecordedTemplate `json:"current"`
	Retired []capi.RecordedTemplate          `json:"retired,omitempty"`
	// Kinds are the kinds the cluster's own objects were rendered under,
	// by kind role (capi.KindRoleInfrastructure, ...): what the next run
	// must resolve to again unless the configuration names a kind.
	Kinds map[string]string `json:"kinds,omitempty"`
}

// loadTemplateRecord reads the record; an empty one when there is none.
func loadTemplateRecord(ctx context.Context, r privateReader) (*templateRecord, diag.Diagnostics) {
	rec := &templateRecord{}
	diags := loadPrivateJSON(ctx, r, privateKeyTemplates, rec)
	diags.Append(checkPrivateVersion("template record", rec.Version, templateRecordVersion)...)
	if rec.Current == nil {
		rec.Current = map[string]capi.RecordedTemplate{}
	}
	return rec, diags
}

// saveTemplateRecord writes the record.
func saveTemplateRecord(
	ctx context.Context,
	w privateWriter,
	rec *templateRecord,
) diag.Diagnostics {
	rec.Version = templateRecordVersion
	return savePrivateJSON(ctx, w, privateKeyTemplates, rec)
}

// retire lists the templates of prev that next no longer names: a role
// whose name changed, or that is gone.
func retire(prev, next map[string]capi.RecordedTemplate) []capi.RecordedTemplate {
	roles := make([]string, 0, len(prev))
	for role := range prev {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	var out []capi.RecordedTemplate
	for _, role := range roles {
		if n, ok := next[role]; ok && n.Name == prev[role].Name {
			continue
		}
		out = append(out, prev[role])
	}
	return out
}

// applyKinds records the kinds a run rendered the cluster's objects under.
func (rec *templateRecord) applyKinds(kinds map[string]string) {
	if len(kinds) == 0 {
		return
	}
	rec.Kinds = map[string]string{}
	for role, kind := range kinds {
		rec.Kinds[role] = kind
	}
}

// apply records a run's templates: those it replaced join the retired.
func (rec *templateRecord) apply(templates map[string]capi.RecordedTemplate) {
	rec.Retired = append(rec.Retired, retire(rec.Current, templates)...)
	rec.Current = map[string]capi.RecordedTemplate{}
	for role, t := range templates {
		rec.Current[role] = t
	}
}

// collect deletes the retired templates nothing references any more from
// the management cluster at kubeconfig, keeping the rest for a later run.
// A failure only delays the cleanup.
func (rec *templateRecord) collect(
	ctx context.Context,
	kubeconfig, namespace string,
	diags *diag.Diagnostics,
) {
	if len(rec.Retired) == 0 || kubeconfig == "" {
		return
	}
	client, err := capi.NewObjectClient(
		&capi.Cluster{Name: "management", KubeconfigPath: kubeconfig},
		capi.DefaultFieldManager,
	)
	if err == nil {
		var catalog *capi.KindCatalog
		if catalog, err = client.Catalog(ctx); err == nil {
			rec.Retired, err = capi.CollectRetiredTemplates(
				ctx,
				client,
				catalog,
				namespace,
				rec.Retired,
			)
		}
	}
	if err != nil {
		diags.AddWarning(
			"Old templates left in place",
			"Deleting replaced templates: "+err.Error()+". The next apply tries again.",
		)
	}
}
