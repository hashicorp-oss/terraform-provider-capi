// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// stuckBootstrapper stands up a bootstrap cluster whose teardown fails:
// what a BMC that refuses the power-off, or a Docker daemon that does not
// answer, leaves behind.
type stuckBootstrapper struct{ deletes int }

func (b *stuckBootstrapper) Create(
	_ context.Context,
	opts capi.BootstrapOptions,
) (*capi.Cluster, error) {
	return &capi.Cluster{Name: opts.Name, KubeconfigPath: "/tmp/stuck-bootstrap"}, nil
}

func (b *stuckBootstrapper) Delete(context.Context, *capi.Cluster) error {
	b.deletes++
	return errors.New("power off: AMT session stale")
}

func (*stuckBootstrapper) Exists(context.Context, string) (bool, error) { return false, nil }

// failingInstaller fails clusterctl init: the create stops at phase
// bootstrapping, before anything is applied.
type failingInstaller struct{}

func (failingInstaller) Init(context.Context, *capi.Cluster, capi.InitOptions) error {
	return errors.New("clusterctl init: provider manifests unreachable")
}

func (failingInstaller) Upgrade(context.Context, *capi.Cluster, capi.UpgradeOptions) error {
	return nil
}

func (failingInstaller) Uninstall(context.Context, *capi.Cluster, capi.UninstallOptions) error {
	return nil
}

// With on_failure = "fail" nothing is saved, so a bootstrap cluster that
// could not be removed after the failure is reported in a warning next to
// the error, naming it: it is the only record of a node still running.
func TestClusterResource_FailedCreateReportsABootstrapLeftRunning(t *testing.T) {
	ctx := context.Background()
	bootstrapper := &stuckBootstrapper{}
	prev := newClusterManager
	newClusterManager = func() *capi.Manager {
		return capi.NewManager(
			capi.WithBootstrapper(bootstrapper),
			capi.WithInstaller(failingInstaller{}),
			capi.WithApplier(clusterStub{}),
			capi.WithWaiter(clusterStub{}),
			capi.WithInfoRetriever(clusterStub{}),
			capi.WithDescriber(clusterStub{}),
		)
	}
	t.Cleanup(func() { newClusterManager = prev })

	config := baseModel(t, ctx)
	config.Management = selfManagedWith(
		t,
		ctx,
		providersValue(t, ctx, map[string]types.Map{
			"infrastructure": mustProviderMap(
				t,
				ctx,
				map[string]providerModel{"docker": emptyProviderModel()},
			),
		}),
		mustObject(t, ctx, managementBootstrapAttrTypes(), managementBootstrapModel{
			Kind:      types.ObjectNull(kindBootstrapAttrTypes()),
			Type:      types.StringValue(bootstrapTypeKind),
			Machine:   types.StringNull(),
			OnFailure: types.StringValue(onFailureFail),
			Boot:      types.ObjectNull(bootAttrTypes()),
			Kairos:    types.ObjectNull(kairosAttrTypes()),
			CoreOS:    types.ObjectNull(coreosAttrTypes()),
			Addons:    types.ObjectNull(bootstrapAddonsAttrTypes()),
		}),
	)
	s := currentSchema(t, ctx)
	typ := s.Type().TerraformType(ctx)
	null := tftypes.NewValue(typ, nil)
	configRaw := modelRaw(t, s, config)
	planned := planChange(t, "capi_cluster", s, null, configRaw)

	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	ps := &provider.SchemaResponse{}
	New("test")().Schema(ctx, provider.SchemaRequest{}, ps)
	pt := ps.Schema.Type().TerraformType(ctx)
	pcfg, err := tfprotov6.NewDynamicValue(pt, tftypes.NewValue(pt, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.ConfigureProvider(
		ctx,
		&tfprotov6.ConfigureProviderRequest{Config: &pcfg},
	); err != nil {
		t.Fatal(err)
	}
	dv := func(v tftypes.Value) *tfprotov6.DynamicValue {
		d, err := tfprotov6.NewDynamicValue(typ, v)
		if err != nil {
			t.Fatal(err)
		}
		return &d
	}
	resp, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName:     "capi_cluster",
		PriorState:   dv(null),
		PlannedState: dv(planned.Raw),
		Config:       dv(configRaw),
	})
	if err != nil {
		t.Fatal(err)
	}
	failure := diagnostic(
		resp.Diagnostics,
		tfprotov6.DiagnosticSeverityError,
		"Cluster Creation Error",
	)
	if failure == nil || !strings.Contains(failure.Detail, "provider manifests unreachable") {
		for _, d := range resp.Diagnostics {
			t.Logf("%s: %s: %s", d.Severity, d.Summary, d.Detail)
		}
		t.Fatal("want the create's own error")
	}
	if strings.Contains(failure.Detail, "AMT") {
		t.Errorf("the teardown's error must not replace the cause: %s", failure.Detail)
	}
	left := diagnostic(
		resp.Diagnostics,
		tfprotov6.DiagnosticSeverityWarning,
		"Bootstrap cluster left running",
	)
	if left == nil {
		t.Fatalf("diagnostics = %+v, want the bootstrap left running reported", resp.Diagnostics)
	}
	if !strings.Contains(left.Detail, "test-bootstrap") ||
		!strings.Contains(left.Detail, "AMT session stale") ||
		!strings.Contains(left.Detail, "kind delete cluster") {
		t.Errorf("warning = %q: must name the bootstrap, the cause and the way out", left.Detail)
	}
	if bootstrapper.deletes != 1 {
		t.Errorf("deletes = %d, want the one teardown attempt", bootstrapper.deletes)
	}
	got, err := resp.NewState.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	if !got.IsNull() {
		t.Error("on_failure = fail saves no state")
	}
}
