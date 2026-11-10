// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	k8stesting "k8s.io/client-go/testing"
)

// stubImportedCluster makes imports read in instead of a live cluster.
func stubImportedCluster(t *testing.T, in *capi.ClusterInputs, self bool) {
	t.Helper()
	t.Setenv("KUBE_CONFIG_PATH", importKubeconfig)
	prev := importedCluster
	importedCluster = func(_ context.Context, _ connectionModel, namespace, name string) (*capi.ClusterInputs, bool, diag.Diagnostics) {
		var diags diag.Diagnostics
		if in == nil {
			diags.AddError("Cluster not found", "There is no Cluster "+namespace+"/"+name+".")
			return nil, false, diags
		}
		return in, self, diags
	}
	t.Cleanup(func() { importedCluster = prev })
}

// talosTopology is tinkerbell/talos as it runs: a topology cluster on the
// talos class with three control planes.
func talosTopology() *capi.ClusterInputs {
	replicas := int64(3)
	return &capi.ClusterInputs{
		KubernetesVersion: "v1.37.0",
		Network: capi.NetworkConfig{
			ControlPlaneEndpoint: &capi.APIEndpoint{Host: "10.1.40.100", Port: 6443},
			PodCIDRs:             []string{"10.42.0.0/16"},
			ServiceCIDRs:         []string{"10.43.0.0/16"},
		},
		Class:                &capi.ClassRef{Name: "talos", Namespace: "tinkerbell"},
		ControlPlaneReplicas: &replicas,
	}
}

func dockerDirect() *capi.ClusterInputs {
	replicas := int64(1)
	return &capi.ClusterInputs{
		KubernetesVersion:    "v1.31.0",
		Infrastructure:       "docker",
		ControlPlane:         "kubeadm",
		ControlPlaneReplicas: &replicas,
		Kinds: map[string]string{
			capi.KindRoleInfrastructure: "DockerCluster",
			capi.KindRoleControlPlane:   "KubeadmControlPlane",
		},
		Template: &capi.TypedRef{
			GVK: k8sschema.GroupVersionKind{
				Group:   "infrastructure.cluster.x-k8s.io",
				Version: "v1beta2",
				Kind:    "DockerMachineTemplate",
			},
			Name: "dev-cp-1a2b3c4d",
		},
	}
}

type setting struct {
	p path.Path
	v any
}

// importKubeconfig is the kubeconfig file imports read (KUBE_CONFIG_PATH),
// and the management.kubernetes.config_path of the canonical configuration.
const importKubeconfig = "/etc/kube/import-config"

// configValue builds a capi_cluster configuration from attribute settings.
// Without a management setting it names the cluster's management cluster as
// an import does: management.kubernetes.config_path = importKubeconfig.
func configValue(t *testing.T, sets ...setting) tftypes.Value {
	t.Helper()
	managed := false
	for _, s := range sets {
		if s.p.Steps().String() == "management" ||
			strings.HasPrefix(s.p.String(), "management.") ||
			s.p.String() == "management" {
			managed = true
		}
	}
	if !managed {
		sets = append(sets, setting{
			path.Root("management").AtName("kubernetes").AtName("config_path"),
			importKubeconfig,
		})
	}
	ctx := context.Background()
	schemaResp := &resource.SchemaResponse{}
	NewClusterResource().Schema(ctx, resource.SchemaRequest{}, schemaResp)
	typ := schemaResp.Schema.Type().TerraformType(ctx)
	cfg := tfsdk.Plan{Schema: schemaResp.Schema, Raw: tftypes.NewValue(typ, nil)}
	for _, s := range sets {
		if d := cfg.SetAttribute(ctx, s.p, s.v); d.HasError() {
			t.Fatalf("%s: %v", s.p, d)
		}
	}
	return cfg.Raw
}

// proposedNewState is Terraform core's proposal: the configuration, with
// computed attributes the configuration leaves null taken from prior state.
func proposedNewState(t *testing.T, prior, config tftypes.Value) tftypes.Value {
	t.Helper()
	var pv, cv map[string]tftypes.Value
	if err := prior.As(&pv); err != nil {
		t.Fatal(err)
	}
	if err := config.As(&cv); err != nil {
		t.Fatal(err)
	}
	for k := range cv {
		switch k {
		case "id", "status", "provider_secrets", "ref":
			cv[k] = pv[k]
		case "namespace", "management", "wait":
			if cv[k].IsNull() {
				cv[k] = pv[k]
			}
		}
	}
	return tftypes.NewValue(config.Type(), cv)
}

// importThenPlan imports through the protocol server and plans config
// against the imported state, as `terraform plan` with an import block does.
func importThenPlan(
	t *testing.T,
	id string,
	config tftypes.Value,
) (prior tftypes.Value, resp *tfprotov6.PlanResourceChangeResponse) {
	t.Helper()
	ctx := context.Background()
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	imp, err := server.ImportResourceState(ctx, &tfprotov6.ImportResourceStateRequest{
		TypeName: "capi_cluster",
		ID:       id,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range imp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("import: %s: %s", d.Summary, d.Detail)
		}
	}
	if len(imp.ImportedResources) != 1 {
		t.Fatalf("imported = %+v", imp.ImportedResources)
	}
	typ := config.Type()
	prior, err = imp.ImportedResources[0].State.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	dvPrior, _ := tfprotov6.NewDynamicValue(typ, prior)
	dvConfig, _ := tfprotov6.NewDynamicValue(typ, config)
	dvProposed, _ := tfprotov6.NewDynamicValue(typ, proposedNewState(t, prior, config))
	resp, err = server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "capi_cluster",
		PriorState:       &dvPrior,
		ProposedNewState: &dvProposed,
		Config:           &dvConfig,
		PriorPrivate:     imp.ImportedResources[0].Private,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("plan: %s: %s", d.Summary, d.Detail)
		}
	}
	return prior, resp
}

// assertNoOp fails unless the plan neither replaces nor changes anything.
func assertNoOp(t *testing.T, prior tftypes.Value, resp *tfprotov6.PlanResourceChangeResponse) {
	t.Helper()
	if len(resp.RequiresReplace) != 0 {
		t.Errorf("RequiresReplace = %v, want none", resp.RequiresReplace)
	}
	planned, err := resp.PlannedState.Unmarshal(prior.Type())
	if err != nil {
		t.Fatal(err)
	}
	if !planned.Equal(prior) {
		diffs, _ := prior.Diff(planned)
		for _, d := range diffs {
			t.Errorf("planned change at %s: %v -> %v", d.Path, d.Value1, d.Value2)
		}
	}
}

// The canonical configuration of an imported topology cluster plans no
// change: the configuration of examples/talos-tinkerbell-cluster, less
// timeouts (configuration-only, so they always show as a change).
func TestClusterResource_ImportThenPlan_TopologyIsNoOp(t *testing.T) {
	stubImportedCluster(t, talosTopology(), false)
	config := configValue(
		t,
		setting{path.Root("name"), "talos"},
		setting{path.Root("namespace"), "tinkerbell"},
		setting{path.Root("kubernetes_version"), "v1.37.0"},
		setting{path.Root("class").AtName("name"), "talos"},
		setting{
			path.Root("network").AtName("control_plane_endpoint").AtName("host"),
			"10.1.40.100",
		},
		setting{path.Root("network").AtName("control_plane_endpoint").AtName("port"), int64(6443)},
		setting{
			path.Root("network").AtName("pods").AtName("cidr_blocks"),
			[]string{"10.42.0.0/16"},
		},
		setting{
			path.Root("network").AtName("services").AtName("cidr_blocks"),
			[]string{"10.43.0.0/16"},
		},
		setting{path.Root("control_plane").AtName("replicas"), int64(3)},
		setting{path.Root("wait").AtName("conditions"), []string{"Available"}},
	)
	prior, resp := importThenPlan(t, "tinkerbell/talos", config)
	assertNoOp(t, prior, resp)
}

// The same for a direct cluster whose control plane runs on a template the
// generator did not name: the import records it as a template ref.
func TestClusterResource_ImportThenPlan_DirectIsNoOp(t *testing.T) {
	stubImportedCluster(t, dockerDirect(), false)
	ref := map[string]string{
		"api_group":   "infrastructure.cluster.x-k8s.io",
		"api_version": "infrastructure.cluster.x-k8s.io/v1beta2",
		"kind":        "DockerMachineTemplate",
		"name":        "dev-cp-1a2b3c4d",
		"namespace":   "default",
	}
	sets := []setting{
		{path.Root("name"), "dev"},
		{path.Root("kubernetes_version"), "v1.31.0"},
		{path.Root("infrastructure").AtName("provider"), "docker"},
		{path.Root("control_plane").AtName("provider"), "kubeadm"},
		{path.Root("control_plane").AtName("replicas"), int64(1)},
	}
	for k, v := range ref {
		sets = append(
			sets,
			setting{path.Root("control_plane").AtName("infrastructure").AtName(k), v},
		)
	}
	prior, resp := importThenPlan(t, "dev", configValue(t, sets...))
	assertNoOp(t, prior, resp)
}

// A configuration that differs from the live cluster is an in-place update,
// never a replacement: the imported state records the mode and providers.
func TestClusterResource_ImportThenPlan_ChangeIsUpdate(t *testing.T) {
	stubImportedCluster(t, talosTopology(), false)
	config := configValue(t,
		setting{path.Root("name"), "talos"},
		setting{path.Root("namespace"), "tinkerbell"},
		setting{path.Root("kubernetes_version"), "v1.38.0"},
		setting{path.Root("class").AtName("name"), "talos"},
		setting{path.Root("control_plane").AtName("replicas"), int64(5)},
	)
	_, resp := importThenPlan(t, "tinkerbell/talos", config)
	if len(resp.RequiresReplace) != 0 {
		t.Errorf("RequiresReplace = %v, want an update", resp.RequiresReplace)
	}
}

// A state imported before import read the cluster records neither class
// nor infrastructure; its configuration is applied in place, not by
// replacing the cluster.
func TestClusterResource_LegacyImportedState_NoReplace(t *testing.T) {
	ctx := context.Background()
	schemaResp := &resource.SchemaResponse{}
	NewClusterResource().Schema(ctx, resource.SchemaRequest{}, schemaResp)
	typ := schemaResp.Schema.Type().TerraformType(ctx)
	st := tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(typ, nil)}
	for _, s := range []setting{
		{path.Root("id"), "dev"},
		{path.Root("name"), "dev"},
		{path.Root("namespace"), "default"},
		{path.Root("status").AtName("phase"), "ready"},
	} {
		if d := st.SetAttribute(ctx, s.p, s.v); d.HasError() {
			t.Fatal(d)
		}
	}
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	for name, config := range map[string]tftypes.Value{
		"class": configValue(t,
			setting{path.Root("name"), "dev"},
			setting{path.Root("kubernetes_version"), "v1.31.0"},
			setting{path.Root("class").AtName("name"), "main"},
		),
		"direct": configValue(t,
			setting{path.Root("name"), "dev"},
			setting{path.Root("infrastructure").AtName("provider"), "docker"},
			setting{path.Root("control_plane").AtName("provider"), "kubeadm"},
			setting{path.Root("management").AtName("self_managed"), true},
		),
	} {
		dvPrior, _ := tfprotov6.NewDynamicValue(typ, st.Raw)
		dvConfig, _ := tfprotov6.NewDynamicValue(typ, config)
		dvProposed, _ := tfprotov6.NewDynamicValue(typ, proposedNewState(t, st.Raw, config))
		resp, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
			TypeName:         "capi_cluster",
			PriorState:       &dvPrior,
			ProposedNewState: &dvProposed,
			Config:           &dvConfig,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.RequiresReplace) != 0 {
			t.Errorf("%s: RequiresReplace = %v, want none", name, resp.RequiresReplace)
		}
	}
}

// importViaServer imports through the protocol server, as Terraform does.
func importViaServer(
	t *testing.T,
	id string,
) (*tfprotov6.ImportResourceStateResponse, tfsdk.State, map[string][]byte) {
	t.Helper()
	ctx := context.Background()
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.ImportResourceState(
		ctx,
		&tfprotov6.ImportResourceStateRequest{TypeName: "capi_cluster", ID: id},
	)
	if err != nil {
		t.Fatal(err)
	}
	schemaResp := &resource.SchemaResponse{}
	NewClusterResource().Schema(ctx, resource.SchemaRequest{}, schemaResp)
	st := tfsdk.State{Schema: schemaResp.Schema}
	private := map[string][]byte{}
	if len(resp.ImportedResources) == 1 {
		raw, err := resp.ImportedResources[0].State.Unmarshal(
			schemaResp.Schema.Type().TerraformType(ctx),
		)
		if err != nil {
			t.Fatal(err)
		}
		st.Raw = raw
		if p := resp.ImportedResources[0].Private; len(p) > 0 {
			if err := json.Unmarshal(p, &private); err != nil {
				t.Fatal(err)
			}
		}
	}
	return resp, st, private
}

func hasError(diags []*tfprotov6.Diagnostic) bool {
	for _, d := range diags {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			return true
		}
	}
	return false
}

// Import reads the cluster into state and marks the state for the first
// update's check; a cluster that cannot be read fails the import.
func TestClusterResource_ImportState(t *testing.T) {
	ctx := context.Background()
	stubImportedCluster(t, dockerDirect(), false)
	resp, st, private := importViaServer(t, "capi-system/prod")
	if hasError(resp.Diagnostics) {
		t.Fatalf("diagnostics = %+v", resp.Diagnostics[0])
	}
	var data clusterResourceModel
	if d := st.Get(ctx, &data); d.HasError() {
		t.Fatal(d)
	}
	if data.Name.ValueString() != "prod" || data.Id.ValueString() != "prod" ||
		data.Namespace.ValueString() != "capi-system" || data.KubernetesVersion.ValueString() != "v1.31.0" {
		t.Errorf("identity and version: %+v", data)
	}
	infra, _ := extractInfrastructure(ctx, &data)
	cp, _ := extractControlPlane(ctx, &data)
	if infra == nil || infra.Provider.ValueString() != "docker" || cp == nil ||
		cp.Provider.ValueString() != "kubeadm" || cp.Replicas.ValueInt64() != 1 {
		t.Fatalf("infrastructure %+v, control plane %+v", infra, cp)
	}
	var ref templateRefModel
	if d := cp.Infrastructure.As(ctx, &ref, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if ref.Name.ValueString() != "dev-cp-1a2b3c4d" ||
		ref.Namespace.ValueString() != "capi-system" ||
		ref.APIVersion.ValueString() != "infrastructure.cluster.x-k8s.io/v1beta2" ||
		ref.APIGroup.ValueString() != "infrastructure.cluster.x-k8s.io" {
		t.Errorf("control-plane template ref = %+v", ref)
	}
	if status := extractStatus(ctx, &data); status.Phase.ValueString() != "ready" {
		t.Errorf("an imported cluster is ready: %+v", status)
	}
	if wait, _ := extractWait(ctx, &data); wait == nil || len(wait.Conditions.Elements()) != 1 {
		t.Errorf("wait = %+v, want the default", wait)
	}
	if !data.Class.IsNull() || !data.ProviderSecrets.IsNull() {
		t.Errorf("class %v, provider_secrets %v: want null", data.Class, data.ProviderSecrets)
	}
	if mgmt, _ := extractManagement(ctx, &data); mgmt == nil ||
		mgmt.SelfManaged.ValueBool() ||
		!mgmt.Kubernetes.Attributes()["config_path"].Equal(types.StringValue(importKubeconfig)) {
		t.Errorf(
			"management = %v, want the import's kubeconfig, externally managed",
			data.Management,
		)
	}
	if pending, _ := importPending(ctx, fakePrivate(private)); !pending {
		t.Error("an import marks the state for the first update's check")
	}
	// The live kinds are recorded, so the first apply renders under them.
	if rec, d := loadTemplateRecord(ctx, fakePrivate(private)); d.HasError() {
		t.Fatal(d)
	} else if rec.Kinds[capi.KindRoleInfrastructure] != "DockerCluster" ||
		rec.Kinds[capi.KindRoleControlPlane] != "KubeadmControlPlane" {
		t.Errorf("recorded kinds = %v", rec.Kinds)
	}

	if _, st, _ := importViaServer(t, "prod"); st.Raw.IsNull() {
		t.Fatal("no state")
	} else {
		var namespace string
		_ = st.GetAttribute(ctx, path.Root("namespace"), &namespace)
		if namespace != "default" {
			t.Errorf("a bare name imports from the default namespace, got %q", namespace)
		}
	}
	for _, bad := range []string{"ns/", "/tmp/kubeconfig:ns/prod"} {
		if resp, _, _ := importViaServer(t, bad); !hasError(resp.Diagnostics) {
			t.Errorf("%q is not a valid import ID", bad)
		}
	}

	// A self-managed cluster imports with a warning about destroy.
	stubImportedCluster(t, talosTopology(), true)
	resp, _, _ = importViaServer(t, "tinkerbell/talos")
	if hasError(resp.Diagnostics) || len(resp.Diagnostics) != 1 ||
		resp.Diagnostics[0].Summary != "Cluster manages itself" {
		t.Errorf("self-managed import diagnostics = %+v, want one warning", resp.Diagnostics)
	}

	// A cluster that cannot be read fails the import.
	stubImportedCluster(t, nil, false)
	if resp, _, _ := importViaServer(t, "capi/gone"); !hasError(resp.Diagnostics) {
		t.Error("importing a missing cluster succeeded")
	}
}

// The import marker survives until a successful update clears it.
func TestImportMarker(t *testing.T) {
	ctx := context.Background()
	p := fakePrivate{}
	if pending, _ := importPending(ctx, p); pending {
		t.Fatal("no import, no marker")
	}
	_ = savePrivateJSON(ctx, p, privateKeyImport, importMarker{Version: 1})
	if pending, _ := importPending(ctx, p); !pending {
		t.Fatal("marker not set")
	}
	_ = clearImportMarker(ctx, p)
	if pending, _ := importPending(ctx, p); pending {
		t.Fatal("marker not cleared")
	}
}

// fixtureKinds serves the internal/capi CRD fixtures as the management
// cluster's provider kinds.
type fixtureKinds struct{ catalog *capi.KindCatalog }

func (f fixtureKinds) Kinds(context.Context, *capi.Cluster) (*capi.KindCatalog, error) {
	return f.catalog, nil
}

func fixtureCatalog(t *testing.T, files ...string) *capi.KindCatalog {
	t.Helper()
	var crds []apiextv1.CustomResourceDefinition
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join("..", "internal", "capi", "testdata", "crds", f))
		if err != nil {
			t.Fatal(err)
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
		for {
			var crd apiextv1.CustomResourceDefinition
			if err := dec.Decode(&crd); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				t.Fatal(err)
			}
			if crd.Name != "" {
				crds = append(crds, crd)
			}
		}
	}
	return capi.NewKindCatalog(crds)
}

const dummyKubeconfig = `apiVersion: v1
kind: Config
clusters: [{name: m, cluster: {server: "https://127.0.0.1:1"}}]
users: [{name: m, user: {token: x}}]
contexts: [{name: m, context: {cluster: m, user: m}}]
current-context: m
`

// The first update after an import renders the configuration and refuses
// to apply it when it would re-point the live Cluster at other objects;
// otherwise it re-applies the imported cluster, without forcing, to take
// its fields over.
func TestClusterResource_AdoptImported(t *testing.T) {
	ctx := context.Background()
	gen := capi.NewManifestGenerator(
		fixtureKinds{fixtureCatalog(t, "core.yaml", "docker-kubeadm.yaml")},
	)
	var client *capi.ObjectClient
	r := &clusterResource{
		manager: capi.NewManager(
			capi.WithManifestGenerator(gen),
			capi.WithObjectClients(func(*capi.Cluster) (*capi.ObjectClient, error) {
				return client, nil
			}),
		),
	}
	ref := map[string]string{
		"api_group":   "infrastructure.cluster.x-k8s.io",
		"api_version": "infrastructure.cluster.x-k8s.io/v1beta2",
		"kind":        "DockerMachineTemplate",
		"name":        "dev-cp",
		"namespace":   "default",
	}
	sets := []setting{
		{path.Root("name"), "dev"},
		{path.Root("namespace"), "default"},
		{path.Root("kubernetes_version"), "v1.31.0"},
		{path.Root("infrastructure").AtName("provider"), "docker"},
		{path.Root("control_plane").AtName("provider"), "kubeadm"},
		{path.Root("management").AtName("kubeconfig"), dummyKubeconfig},
	}
	for k, v := range ref {
		sets = append(
			sets,
			setting{path.Root("control_plane").AtName("infrastructure").AtName(k), v},
		)
	}
	schemaResp := &resource.SchemaResponse{}
	NewClusterResource().Schema(ctx, resource.SchemaRequest{}, schemaResp)
	var plan clusterResourceModel
	if d := (tfsdk.Plan{Schema: schemaResp.Schema, Raw: configValue(t, sets...)}).Get(
		ctx,
		&plan,
	); d.HasError() {
		t.Fatal(d)
	}
	state := plan // an imported, externally managed cluster

	// The live cluster is what the configuration renders...
	opts, d := buildCreateOptions(ctx, &plan)
	if d.HasError() {
		t.Fatal(d)
	}
	rendered, err := r.manager.RenderCluster(ctx, *opts)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []k8sschema.GroupVersionKind
	for _, o := range rendered {
		kinds = append(kinds, o.GroupVersionKind())
	}
	client, fake := fakeObjectClient(t, kinds...)
	live := &capi.LiveCluster{}
	for _, o := range rendered {
		switch o.GetKind() {
		case "Cluster":
			live.Cluster = o
		case "KubeadmControlPlane":
			live.ControlPlane = o
		}
	}
	prev := liveClusterFor
	liveClusterFor = func(context.Context, string, string, string) (*capi.LiveCluster, error) { return live, nil }
	t.Cleanup(func() { liveClusterFor = prev })

	if d := r.adoptImported(
		ctx,
		&plan,
		&state,
		&capi.Checkpoint{},
		nil,
		&capi.TakeOverReport{},
	); d.HasError() {
		t.Fatalf("matching cluster refused: %v", d)
	}
	var applied []string
	for _, a := range fake.Actions() {
		pa, ok := a.(k8stesting.PatchActionImpl)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType {
			continue
		}
		if pa.PatchOptions.Force == nil || *pa.PatchOptions.Force {
			t.Errorf(
				"%s re-applied with force: an imported state that no longer matches must conflict",
				pa.GetName(),
			)
		}
		applied = append(applied, pa.GetName())
	}
	if len(applied) != len(rendered) {
		t.Errorf(
			"re-applied %v, want every object of the imported cluster (%d)",
			applied,
			len(rendered),
		)
	}

	// ...until other tooling named its control plane differently.
	_ = unstructured.SetNestedField(
		live.Cluster.Object,
		"dev-kcp",
		"spec",
		"controlPlaneRef",
		"name",
	)
	d = r.adoptImported(ctx, &plan, &state, &capi.Checkpoint{}, nil, &capi.TakeOverReport{})
	if !d.HasError() {
		t.Fatal("a Cluster with another control plane was accepted")
	}
	if detail := d.Errors()[0].Detail(); !strings.Contains(detail, "dev-kcp") ||
		!strings.Contains(detail, "dev-control-plane") {
		t.Errorf("error does not name both control planes: %s", detail)
	}
}
