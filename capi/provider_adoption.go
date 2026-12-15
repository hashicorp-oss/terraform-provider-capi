// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// providerInstaller is the clusterctl lifecycle the resource drives.
type providerInstaller interface {
	Init(ctx context.Context, cluster *capi.Cluster, opts capi.InitOptions) error
	Upgrade(ctx context.Context, cluster *capi.Cluster, opts capi.UpgradeOptions) error
	Uninstall(ctx context.Context, cluster *capi.Cluster, opts capi.UninstallOptions) error
	Installed(ctx context.Context, cluster *capi.Cluster) ([]capi.InstalledProvider, error)
}

// privateKeyProvidersAdopted records the providers of management.providers
// that an existing management cluster already ran when this cluster first
// listed them: they are left installed whatever happens here.
const privateKeyProvidersAdopted = "providers_adopted"

// privateReadWriter is private state that can be read and written.
type privateReadWriter interface {
	privateReader
	privateWriter
}

// adoptedProvidersVersion is the version of adoptedProvidersRecord.
const adoptedProvidersVersion = 1

// adoptedProvidersRecord is the value of privateKeyProvidersAdopted. The
// first provider versions wrote the bare list.
type adoptedProvidersRecord struct {
	Version int      `json:"v"`
	Keys    []string `json:"keys"`
}

// loadAdoptedProviders reads the adopted providers, keyed "<type>/<name>".
func loadAdoptedProviders(
	ctx context.Context,
	r privateReader,
) (map[string]bool, diag.Diagnostics) {
	out := map[string]bool{}
	if r == nil {
		return out, nil
	}
	raw, diags := r.GetKey(ctx, privateKeyProvidersAdopted)
	if diags.HasError() || len(raw) == 0 {
		return out, diags
	}
	var rec adoptedProvidersRecord
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		diags.Append(loadPrivateJSON(ctx, r, privateKeyProvidersAdopted, &rec.Keys)...)
	} else {
		diags.Append(loadPrivateJSON(ctx, r, privateKeyProvidersAdopted, &rec)...)
		diags.Append(
			checkPrivateVersion("adopted providers", rec.Version, adoptedProvidersVersion)...)
	}
	for _, k := range rec.Keys {
		out[k] = true
	}
	return out, diags
}

// saveAdoptedProviders records the adopted providers.
func saveAdoptedProviders(
	ctx context.Context,
	w privateWriter,
	keys map[string]bool,
) diag.Diagnostics {
	list := make([]string, 0, len(keys))
	for k := range keys {
		list = append(list, k)
	}
	sort.Strings(list)
	return savePrivateJSON(
		ctx,
		w,
		privateKeyProvidersAdopted,
		adoptedProvidersRecord{Version: adoptedProvidersVersion, Keys: list},
	)
}

// providerKey is the "<type>/<name>" key of a provider.
func providerKey(typ capi.ProviderType, name string) string {
	return string(typ) + "/" + name
}

// listedProviders is every entry of management.providers, keyed
// "<type>/<name>".
func listedProviders(
	ctx context.Context,
	data *clusterV6Model,
) (map[string]capi.ProviderConfig, diag.Diagnostics) {
	var diags diag.Diagnostics
	out := map[string]capi.ProviderConfig{}
	if data == nil {
		return out, diags
	}
	for _, pm := range data.providerMaps(ctx) {
		entries, d := extractProviders(ctx, pm.Map)
		diags.Append(d...)
		for name := range entries {
			out[providerKey(pm.Type, name)] = capi.ProviderConfig{Name: name, Type: pm.Type}
		}
	}
	return out, diags
}

// externalProviderPlan is how an existing management cluster's providers
// converge on management.providers: nothing at all when it lists none (the
// cluster's providers belong to someone else, CAPI Operator on talos);
// otherwise init for new entries, upgrade apply for changed ones, and never
// clusterctl delete, since other clusters may share them: a removed entry
// only stops being managed, with a warning.
func externalProviderPlan(
	ctx context.Context,
	state, plan *clusterV6Model,
) (skipInit bool, upgrade []capi.ProviderKey, removedWarnings []string, diags diag.Diagnostics) {
	planned, d := listedProviders(ctx, plan)
	diags.Append(d...)
	previous, d := listedProviders(ctx, state)
	diags.Append(d...)
	for _, key := range sortedKeys(previous) {
		if _, kept := planned[key]; !kept {
			removedWarnings = append(removedWarnings, fmt.Sprintf(
				"Provider %s left installed: capi_cluster never removes providers from a management cluster it does not own.",
				key,
			))
		}
	}
	if len(planned) == 0 {
		return true, nil, removedWarnings, diags
	}
	if state == nil {
		return false, nil, removedWarnings, diags
	}
	upgrade, _, added, d := providerChanges(ctx, state, plan)
	diags.Append(d...)
	return !added && len(upgrade) == 0, upgrade, removedWarnings, diags
}

// adoptProviders records, before management.providers first installs
// anything on an existing management cluster, which of the listed providers
// it already runs. Nothing is asked of the cluster when nothing is listed
// or nothing new is.
func (r *clusterResource) adoptProviders(
	ctx context.Context,
	plan, state *clusterV6Model,
	private privateReadWriter,
) diag.Diagnostics {
	planned, diags := listedProviders(ctx, plan)
	previous, d := listedProviders(ctx, state)
	diags.Append(d...)
	fresh := false
	for key := range planned {
		if _, ok := previous[key]; !ok {
			fresh = true
		}
	}
	if !fresh || diags.HasError() {
		return diags
	}
	adopted, d := loadAdoptedProviders(ctx, private)
	diags.Append(d...)
	conn, cleanup, err := r.externalConnection(ctx, plan)
	defer cleanup()
	if err != nil {
		diags.AddError("Management cluster connection", err.Error())
		return diags
	}
	installer := r.installer
	if installer == nil {
		installer = capi.NewClusterctlInstaller("")
		if providerInstallerKind(ctx, plan) == capi.InstallerOperator {
			installer = capi.NewOperatorInstaller()
		}
	}
	installed, err := installer.Installed(ctx, conn.Cluster)
	if err != nil {
		diags.AddError("Reading installed providers", err.Error())
		return diags
	}
	var newlyAdopted []string
	for _, p := range installed {
		key := providerKey(p.Type, p.Name)
		if _, listed := planned[key]; listed {
			if _, before := previous[key]; !before {
				adopted[key] = true
				newlyAdopted = append(newlyAdopted, key)
			}
		}
	}
	if len(newlyAdopted) > 0 {
		sort.Strings(newlyAdopted)
		capi.OperationFrom(ctx).Eventf(
			capi.EventNormal,
			"ProvidersAdopted",
			"already installed, adopted and never uninstalled by this cluster: %s",
			strings.Join(newlyAdopted, ", "),
		)
	}
	diags.Append(saveAdoptedProviders(ctx, private, adopted)...)
	return diags
}

// uninstallSet is what a destroy removes from an existing management
// cluster: with management.uninstall, the listed providers this cluster
// installed (adopted ones stay); otherwise nothing.
func uninstallSet(
	ctx context.Context,
	data *clusterV6Model,
	adopted map[string]bool,
) (capi.ProviderSet, diag.Diagnostics) {
	set := capi.ProviderSet{}
	mgmt, diags := extractManagement(ctx, data)
	if mgmt == nil || !mgmt.Uninstall.ValueBool() {
		return set, diags
	}
	listed, d := listedProviders(ctx, data)
	diags.Append(d...)
	for _, key := range sortedKeys(listed) {
		if !adopted[key] {
			set.Add(listed[key])
		}
	}
	return set, diags
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
