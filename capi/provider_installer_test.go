// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// withInstaller is providers with installer set (null for "").
func withInstaller(t *testing.T, providers types.Object, installer string) types.Object {
	t.Helper()
	attrs := map[string]attr.Value{}
	for k, v := range providers.Attributes() {
		attrs[k] = v
	}
	attrs["installer"] = types.StringNull()
	if installer != "" {
		attrs["installer"] = types.StringValue(installer)
	}
	out, d := types.ObjectValue(providersAttrTypes(), attrs)
	if d.HasError() {
		t.Fatal(d)
	}
	return out
}

// withProviders is data with management.providers replaced.
func withProviders(t *testing.T, data *clusterV6Model, providers types.Object) *clusterV6Model {
	t.Helper()
	attrs := map[string]attr.Value{}
	for k, v := range data.Management.Attributes() {
		attrs[k] = v
	}
	attrs["providers"] = providers
	mgmt, d := types.ObjectValue(managementAttrTypes(), attrs)
	if d.HasError() {
		t.Fatal(d)
	}
	out := *data
	out.Management = mgmt
	return &out
}

// talosCore is the core provider entry talos's operator runs.
func talosCore(t *testing.T, ctx context.Context) types.Object {
	t.Helper()
	core := emptyProviderModel()
	core.Version = types.StringValue("v1.14.4")
	return providersValue(t, ctx, map[string]types.Map{
		"core": mustProviderMap(t, ctx, map[string]providerModel{"cluster-api": core}),
	})
}

func TestProviderInstallerKind(t *testing.T) {
	ctx := context.Background()
	if got := providerInstallerKind(ctx, baseModel(t, ctx)); got != capi.InstallerClusterctl {
		t.Errorf("no providers block: %q, want clusterctl", got)
	}
	data := baseModel(t, ctx)
	data.Management = selfManagedWith(t, ctx, withInstaller(t, talosCore(t, ctx), "operator"),
		types.ObjectNull(managementBootstrapAttrTypes()))
	if got := providerInstallerKind(ctx, data); got != capi.InstallerOperator {
		t.Errorf("installer = operator: %q", got)
	}
	data.Management = selfManagedWith(t, ctx, withInstaller(t, talosCore(t, ctx), ""),
		types.ObjectNull(managementBootstrapAttrTypes()))
	if got := providerInstallerKind(ctx, data); got != capi.InstallerClusterctl {
		t.Errorf("installer unset: %q, want clusterctl", got)
	}
}

func TestInstallerChangeRefusal(t *testing.T) {
	ctx := context.Background()
	none := types.ObjectNull(managementBootstrapAttrTypes())
	model := func(providers types.Object) *clusterV6Model {
		data := baseModel(t, ctx)
		data.Management = selfManagedWith(t, ctx, providers, none)
		return data
	}
	imported := baseModel(t, ctx)
	operator := model(withInstaller(t, talosCore(t, ctx), "operator"))
	clusterctl := model(withInstaller(t, talosCore(t, ctx), ""))

	if r := installerChangeRefusal(ctx, imported, operator); r != "" {
		t.Errorf("an imported cluster (no providers in state) must take the operator: %s", r)
	}
	if r := installerChangeRefusal(ctx, operator, operator); r != "" {
		t.Errorf("an unchanged installer was refused: %s", r)
	}
	r := installerChangeRefusal(ctx, clusterctl, operator)
	if !strings.Contains(r, `from "clusterctl" to "operator"`) {
		t.Errorf("switching installed providers to the operator must be refused, got %q", r)
	}
	if r := installerChangeRefusal(ctx, operator, clusterctl); r == "" {
		t.Error("switching operator-installed providers to clusterctl must be refused")
	}
}

// The import of a cluster whose providers Cluster API Operator runs (talos)
// takes installer = "operator" on its updates; a create, or the resume of
// one, does not: it installs with clusterctl.
func TestValidateLifecycleConfig_OperatorOnlyOnceTheCreateIsDone(t *testing.T) {
	ctx := context.Background()
	talosImportCluster(t, nil)
	m, _, diags := importClusterViaServer(t)
	if hasError(diags) {
		t.Fatalf("import failed:\n%s", diagText(diags))
	}
	imported, d := v6FromV7(ctx, &m)
	if d.HasError() {
		t.Fatal(d)
	}
	data := withProviders(t, imported, withInstaller(t, talosCore(t, ctx), "operator"))
	if got := providerInstallerKind(ctx, data); got != capi.InstallerOperator {
		t.Fatalf("fixture installer = %q", got)
	}

	var update diag.Diagnostics
	(&clusterResource{}).validateLifecycleConfigFor(ctx, data, bootstrapAhead(ctx, data), &update)
	if update.HasError() {
		t.Errorf("the imported cluster's update in operator mode was refused: %v", update)
	}
	var create diag.Diagnostics
	(&clusterResource{}).validateLifecycleConfigFor(ctx, data, true, &create)
	if !hasErrorContaining(create, `providers.installer = "operator"`) {
		t.Errorf("a self-hosted create in operator mode must be refused: %v", create)
	}
}

func TestOperatorPlanObjects(t *testing.T) {
	ctx := context.Background()
	none := types.ObjectNull(managementBootstrapAttrTypes())
	imported := baseModel(t, ctx)
	plan := baseModel(t, ctx)
	plan.Management = selfManagedWith(t, ctx, withInstaller(t, talosCore(t, ctx), "operator"), none)

	objs := operatorPlanObjects(ctx, imported, plan)
	var kinds []string
	for _, o := range objs {
		kinds = append(kinds, o.GetKind()+" "+capi.ObjectKey(o.GetNamespace(), o.GetName()))
	}
	if strings.Join(kinds, ", ") != "Namespace capi-system, CoreProvider capi-system/cluster-api" {
		t.Errorf("objects of an import's first apply = %v", kinds)
	}
	if got := operatorPlanObjects(ctx, plan, plan); len(got) != 0 {
		t.Errorf("an unchanged provider lists objects: %d", len(got))
	}
	clusterctl := baseModel(t, ctx)
	clusterctl.Management = selfManagedWith(t, ctx, withInstaller(t, talosCore(t, ctx), ""), none)
	if got := operatorPlanObjects(ctx, imported, clusterctl); len(got) != 0 {
		t.Errorf("clusterctl mode lists operator objects: %d", len(got))
	}
}
