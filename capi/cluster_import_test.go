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
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// stubImportedCluster makes imports read in instead of a live cluster: a
// tinkerbell_talos cluster with in's version and network, reached through
// a root credential when self, else refused as not self-hosted.
func stubImportedCluster(t *testing.T, in *capi.ClusterInputs, self bool) {
	t.Helper()
	t.Setenv("KUBE_CONFIG_PATH", importKubeconfig)
	crt, key := testClusterCA(t)
	prev := importedCluster
	importedCluster = func(_ context.Context, _ connectionModel, namespace, name string) (*importedLive, diag.Diagnostics) {
		var diags diag.Diagnostics
		switch {
		case in == nil:
			diags.AddError("Cluster not found", "There is no Cluster "+namespace+"/"+name+".")
			return nil, diags
		case !self:
			diags.AddError("Cluster is not self-hosted", "It does not manage itself.")
			return nil, diags
		}
		stack := capi.TinkerbellTalosStack{
			Addresses: capi.AddressPool{
				APIGroup: "ipam.cluster.x-k8s.io",
				Kind:     "InClusterIPPool",
				Name:     name + "-nodes",
			},
			ControlPlane: capi.TinkerbellTalosControlPlane{
				Replicas:        1,
				RolloutStrategy: defaultRolloutStrategy,
				HealthCheck:     capi.DefaultControlPlaneHealthCheck(),
				Deletion:        capi.DefaultDeletion(),
			},
		}
		if in.ControlPlaneReplicas != nil {
			stack.ControlPlane.Replicas = *in.ControlPlaneReplicas
		}
		return &importedLive{
			KubernetesVersion: in.KubernetesVersion,
			Network:           in.Network,
			Stack:             stack,
			Hosted: connectionModel{
				Kubeconfig: types.StringNull(),
				Kubernetes: types.ObjectNull(kubernetesConfigAttrTypes()),
				Endpoint:   types.StringValue("https://10.1.40.100:6443"),
				Secrets: types.MapValueMust(types.StringType, map[string]attr.Value{
					name + "-ca/tls.crt": types.StringValue(crt),
					name + "-ca/tls.key": types.StringValue(key),
				}),
				SecretsCluster: types.StringValue(name),
			},
		}, diags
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

type setting struct {
	p path.Path
	v any
}

// importKubeconfig is the kubeconfig file imports read (KUBE_CONFIG_PATH),
// and the management.kubernetes.config_path of the canonical configuration.
const importKubeconfig = "/etc/kube/import-config"

// v6ConfigModel builds a schema-6 cluster model from attribute settings.
// Without a management setting it names the cluster's management cluster as
// an import does: management.kubernetes.config_path = importKubeconfig.
func v6ConfigModel(t *testing.T, sets ...setting) clusterV6Model {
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
	sch := v6TestSchema(ctx)
	cfg := tfsdk.Plan{Schema: sch, Raw: tftypes.NewValue(sch.Type().TerraformType(ctx), nil)}
	for _, s := range sets {
		if d := cfg.SetAttribute(ctx, s.p, s.v); d.HasError() {
			t.Fatalf("%s: %v", s.p, d)
		}
	}
	var m clusterV6Model
	if d := cfg.Get(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	return m
}

// configValue is the capi_cluster configuration the settings describe:
// set on schema 6 (v6ConfigModel) and stored as schema 7 (v7Model).
func configValue(t *testing.T, sets ...setting) tftypes.Value {
	t.Helper()
	m := v6ConfigModel(t, sets...)
	return v7State(t, context.Background(), &m).Raw
}

// importViaServer imports through the protocol server, as Terraform does,
// and returns the private state the import records.
func importViaServer(t *testing.T, id string) map[string][]byte {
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
	private := map[string][]byte{}
	if len(resp.ImportedResources) == 1 {
		if p := resp.ImportedResources[0].Private; len(p) > 0 {
			if err := json.Unmarshal(p, &private); err != nil {
				t.Fatal(err)
			}
		}
	}
	return private
}

func hasError(diags []*tfprotov6.Diagnostic) bool {
	for _, d := range diags {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			return true
		}
	}
	return false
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
	plan := v6ConfigModel(t, sets...)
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
		nil,
		nil,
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
	d = r.adoptImported(
		ctx,
		&plan,
		&state,
		nil,
		nil,
		&capi.Checkpoint{},
		nil,
		&capi.TakeOverReport{},
	)
	if !d.HasError() {
		t.Fatal("a Cluster with another control plane was accepted")
	}
	if detail := d.Errors()[0].Detail(); !strings.Contains(detail, "dev-kcp") ||
		!strings.Contains(detail, "dev-control-plane") {
		t.Errorf("error does not name both control planes: %s", detail)
	}
}

// talosImportActions are the install Task's actions in the talos import
// fixture.
var talosImportActions = capi.TinkerbellActions{
	Repository: "ghcr.io/example/actions",
	Tag:        "v0.4.0",
}

// talosImportCluster makes imports read the talos fixture through client:
// its topology variables as the stack renders them (the fixture's are
// redacted), the install Task (task, when set, changes it first), one
// control plane's Hardware and BMC Secret, and a root credential that
// reaches it.
func talosImportCluster(
	t *testing.T,
	task func(*unstructured.Unstructured),
) (*capi.ObjectClient, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	ctx := context.Background()
	t.Setenv("KUBE_CONFIG_PATH", importKubeconfig)
	client, _, fake := talosPoolClient(t)
	stubObjectClient(t, client)

	clusters := k8sschema.GroupVersionResource{
		Group: "cluster.x-k8s.io", Version: "v1beta2", Resource: "clusters",
	}
	stored, err := fake.Tracker().Get(clusters, "tinkerbell", "talos")
	if err != nil {
		t.Fatal(err)
	}
	cluster, _ := stored.(*unstructured.Unstructured)
	if err := unstructured.SetNestedSlice(cluster.Object, []any{
		map[string]any{"name": "imageFactory", "value": map[string]any{
			"extensions": []any{"siderolabs/intel-ucode"},
		}},
		map[string]any{"name": "ipPool", "value": "talos-nodes"},
		map[string]any{"name": "strategicPatches", "value": []any{"machine: {}\n"}},
		map[string]any{"name": "talosVersion", "value": "v1.13.0"},
		map[string]any{"name": "workerStrategicPatches", "value": []any{}},
	}, "spec", "topology", "variables"); err != nil {
		t.Fatal(err)
	}
	if err := fake.Tracker().Update(clusters, cluster, "tinkerbell"); err != nil {
		t.Fatal(err)
	}

	// The v6 provider applied the class, worker classes included.
	classes := k8sschema.GroupVersionResource{
		Group: "cluster.x-k8s.io", Version: "v1beta2", Resource: "clusterclasss",
	}
	stored, err = fake.Tracker().Get(classes, "tinkerbell", "talos")
	if err != nil {
		t.Fatal(err)
	}
	class, _ := stored.(*unstructured.Unstructured)
	entries := map[string]any{}
	for _, c := range []string{"amd64", "amd64_amd", "amd64_intel"} {
		entries[`k:{"class":"`+c+`"}`] = map[string]any{}
	}
	owned, err := json.Marshal(map[string]any{"f:spec": map[string]any{
		"f:workers": map[string]any{"f:machineDeployments": entries},
	}})
	if err != nil {
		t.Fatal(err)
	}
	class.SetManagedFields([]meta_v1.ManagedFieldsEntry{{
		Manager:    capi.DefaultFieldManager,
		Operation:  meta_v1.ManagedFieldsOperationApply,
		APIVersion: "cluster.x-k8s.io/v1beta2",
		FieldsType: "FieldsV1",
		FieldsV1:   meta_v1.NewFieldsV1(string(owned)),
	}})
	if err := fake.Tracker().Update(classes, class, "tinkerbell"); err != nil {
		t.Fatal(err)
	}

	installTask, err := capi.TinkerbellTalosStack{
		InstallTask: "talos-install",
		Actions:     talosImportActions,
	}.InstallTaskObject(capi.StackCluster{Name: "talos", Namespace: "tinkerbell"})
	if err != nil {
		t.Fatal(err)
	}
	if task != nil {
		task(&installTask)
	}
	if _, err := client.WithFieldManager("terraform-provider-capi").
		Apply(ctx, &installTask, false); err != nil {
		t.Fatal(err)
	}
	cp := amdMachine()
	cp.Name, cp.MAC, cp.IP, cp.Role = "talos-10-1-40-31", "B8:AE:ED:7E:3F:01", "10.1.40.31", "controlplane"
	seedPoolMachine(t, client, cp)

	crt, key := testClusterCA(t)
	prev := importedHosted
	importedHosted = func(context.Context, connectionModel, string, string) (connectionModel, error) {
		return connectionModel{
			Kubeconfig: types.StringNull(),
			Kubernetes: types.ObjectNull(kubernetesConfigAttrTypes()),
			Endpoint:   types.StringValue("https://10.1.40.100:6443"),
			Secrets: types.MapValueMust(
				types.StringType,
				map[string]attr.Value{
					"talos-ca/tls.crt": types.StringValue(crt),
					"talos-ca/tls.key": types.StringValue(key),
				},
			),
			SecretsCluster: types.StringValue("talos"),
		}, nil
	}
	t.Cleanup(func() { importedHosted = prev })
	return client, fake
}

// importClusterViaServer imports capi_cluster tinkerbell/talos through the
// provider server: the state, the private keys and the diagnostics.
func importClusterViaServer(
	t *testing.T,
) (clusterResourceModel, map[string][]byte, []*tfprotov6.Diagnostic) {
	t.Helper()
	ctx := context.Background()
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.ImportResourceState(
		ctx,
		&tfprotov6.ImportResourceStateRequest{TypeName: "capi_cluster", ID: "tinkerbell/talos"},
	)
	if err != nil {
		t.Fatal(err)
	}
	var m clusterResourceModel
	private := map[string][]byte{}
	if len(resp.ImportedResources) != 1 || hasError(resp.Diagnostics) {
		return m, private, resp.Diagnostics
	}
	s := schemaOf(t, NewClusterResource())
	raw, err := resp.ImportedResources[0].State.Unmarshal(s.Type().TerraformType(ctx))
	if err != nil {
		t.Fatal(err)
	}
	st := tfsdk.State{Schema: s, Raw: raw}
	if d := st.Get(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	if p := resp.ImportedResources[0].Private; len(p) > 0 {
		if err := json.Unmarshal(p, &private); err != nil {
			t.Fatal(err)
		}
	}
	return m, private, resp.Diagnostics
}

// diagText is the diagnostics' summaries and details, one per line.
func diagText(diags []*tfprotov6.Diagnostic) string {
	var b strings.Builder
	for _, d := range diags {
		b.WriteString(d.Summary + ": " + d.Detail + "\n")
	}
	return b.String()
}

// An import reads the install Task but never compares it: a Task whose
// reboot action differs from the stack's imports, its actions read back
// from the Talos action images (B5).
func TestClusterImport_IgnoresTaskDrift(t *testing.T) {
	ctx := context.Background()
	talosImportCluster(t, func(task *unstructured.Unstructured) {
		actions, _, _ := unstructured.NestedSlice(task.Object, "spec", "actions")
		for _, a := range actions {
			if m, _ := a.(map[string]any); m["name"] == "reboot" {
				m["image"] = "ghcr.io/jacobweinstock/waitdaemon:0.5.0"
			}
		}
		if err := unstructured.SetNestedSlice(task.Object, actions, "spec", "actions"); err != nil {
			t.Fatal(err)
		}
	})
	m, private, diags := importClusterViaServer(t)
	if hasError(diags) {
		t.Fatalf("import failed:\n%s", diagText(diags))
	}

	var stack stackModel
	var tt tinkerbellTalosModel
	var talos stackTalosModel
	var tb stackTinkerbellModel
	var actions tinkerbellActionsModel
	for _, d := range []diag.Diagnostics{
		m.Stack.As(ctx, &stack, basetypes.ObjectAsOptions{}),
		stack.TinkerbellTalos.As(ctx, &tt, basetypes.ObjectAsOptions{}),
		tt.Talos.As(ctx, &talos, basetypes.ObjectAsOptions{}),
		tt.Tinkerbell.As(ctx, &tb, basetypes.ObjectAsOptions{}),
		tb.Actions.As(ctx, &actions, basetypes.ObjectAsOptions{}),
	} {
		if d.HasError() {
			t.Fatal(d)
		}
	}
	if actions.Repository.ValueString() != talosImportActions.Repository ||
		actions.Tag.ValueString() != talosImportActions.Tag {
		t.Errorf("actions = %+v, want %+v", actions, talosImportActions)
	}
	if talos.Version.ValueString() != "v1.13.0" || len(talos.ConfigPatches.Elements()) != 1 {
		t.Errorf("talos = %+v", talos)
	}
	if m.KubernetesVersion.ValueString() != "v1.37.0" {
		t.Errorf("kubernetes_version = %v", m.KubernetesVersion)
	}
	pool := objectAttrs(objectAttrs(m.Addresses)["pool"].(types.Object)) //nolint:forcetypeassert
	if pool["name"].(types.String).ValueString() != "talos-nodes" {      //nolint:forcetypeassert
		t.Errorf("addresses.pool = %v", pool)
	}
	var cp controlPlaneV7Model
	if d := m.ControlPlane.As(ctx, &cp, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if cp.Replicas.ValueInt64() != 3 {
		t.Errorf("control_plane.replicas = %v, want 3", cp.Replicas)
	}
	// The live class's rollout, health check and deletion are the stack's
	// defaults: the canonical configuration leaves them out.
	if !cp.Rollout.IsNull() || !cp.HealthCheck.IsNull() || !cp.Deletion.IsNull() {
		t.Errorf("rollout %v, health_check %v, deletion %v: want null (the defaults)",
			cp.Rollout, cp.HealthCheck, cp.Deletion)
	}
	var machines map[string]stackMachineModel
	if d := cp.Machines.ElementsAs(ctx, &machines, false); d.HasError() {
		t.Fatal(d)
	}
	got, ok := machines["talos-10-1-40-31"]
	if len(machines) != 1 || !ok || got.MAC.ValueString() != "B8:AE:ED:7E:3F:01" {
		t.Fatalf("machines = %v, want the control plane's Hardware", machines)
	}
	var bmc stackBMCModel
	if d := got.BMC.As(ctx, &bmc, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if bmc.Username.ValueString() != "admin" || !bmc.PasswordWO.IsNull() {
		t.Errorf("bmc = %+v, want the username and no password", bmc)
	}

	// Self-hosted: no management, no bootstrap, ready, reached through its
	// root credential.
	if !m.Management.IsNull() || !m.Bootstrap.IsNull() || !m.Providers.IsNull() {
		t.Errorf("management %v, bootstrap %v, providers %v: want null",
			m.Management, m.Bootstrap, m.Providers)
	}
	if m.Phase.ValueString() != "ready" || m.Endpoint.ValueString() != "https://10.1.40.100:6443" {
		t.Errorf("phase %v, endpoint %v", m.Phase, m.Endpoint)
	}
	secrets, d := providerSecretsFromDynamic(ctx, m.ProviderSecrets)
	if d.HasError() || len(rootSecrets(secrets)) != 2 {
		t.Errorf("provider_secrets = %v, want the root credential", secrets)
	}
	if m.Ref.IsNull() || m.Ref.IsUnknown() {
		t.Error("the import records no ref")
	}
	for _, key := range []string{privateKeyImport, privateKeyManagesItself, privateKeyTemplates} {
		if _, ok := private[key]; !ok {
			t.Errorf("private state has no %s: %v", key, private)
		}
	}
	rec, d := loadTemplateRecord(ctx, fakePrivate(private))
	if d.HasError() {
		t.Fatal(d)
	}
	if rec.Current[capi.RoleControlPlaneTemplate].Name != "talos-control-plane-8884ddc1" {
		t.Errorf("recorded templates = %v", rec.Current)
	}
}

// A live control-plane template the stack would render otherwise fails the
// import, naming the template and the key.
func TestClusterImport_FailsNamingTemplateKeys(t *testing.T) {
	_, fake := talosImportCluster(t, nil)
	templates := k8sschema.GroupVersionResource{
		Group: "controlplane.cluster.x-k8s.io", Version: "v1beta1",
		Resource: "taloscontrolplanetemplates",
	}
	stored, err := fake.Tracker().Get(templates, "tinkerbell", "talos-control-plane-8884ddc1")
	if err != nil {
		t.Fatal(err)
	}
	tmpl, _ := stored.(*unstructured.Unstructured)
	if err := unstructured.SetNestedField(
		tmpl.Object, "kept", "spec", "template", "spec", "extraKey",
	); err != nil {
		t.Fatal(err)
	}
	if err := fake.Tracker().Update(templates, tmpl, "tinkerbell"); err != nil {
		t.Fatal(err)
	}
	_, _, diags := importClusterViaServer(t)
	if !hasError(diags) {
		t.Fatal("a template the stack renders otherwise imported")
	}
	text := diagText(diags)
	for _, want := range []string{"TalosControlPlaneTemplate talos-control-plane-8884ddc1", "extraKey"} {
		if !strings.Contains(text, want) {
			t.Errorf("diagnostics do not name %q:\n%s", want, text)
		}
	}
}

// A cluster whose root credential does not reach it as its own management
// cluster is not imported: schema 7 imports self-hosted clusters only.
func TestClusterImport_RefusesAClusterNotSelfHosted(t *testing.T) {
	talosImportCluster(t, nil)
	importedHosted = func(context.Context, connectionModel, string, string) (connectionModel, error) {
		return connectionModel{}, errors.New("the cluster does not manage itself through it")
	}
	_, _, diags := importClusterViaServer(t)
	if !hasError(diags) {
		t.Fatal("a cluster managed from elsewhere imported")
	}
	if text := diagText(diags); !strings.Contains(text, "does not manage itself") ||
		!strings.Contains(text, "self-hosted") {
		t.Errorf("diagnostics do not say why:\n%s", text)
	}
}

// The first update after importing a stack cluster renders through the
// stack and re-applies the class with the live worker classes no pool has
// claimed: the pools' classes survive the takeover.
func TestClusterResource_AdoptImportedStack(t *testing.T) {
	ctx := context.Background()
	client, fake := talosImportCluster(t, nil)
	m, private, diags := importClusterViaServer(t)
	if hasError(diags) {
		t.Fatalf("import failed:\n%s", diagText(diags))
	}
	r := &clusterResource{manager: capi.NewManager(
		capi.WithManifestGenerator(capi.NewManifestGenerator(fixtureKinds{
			fixtureCatalog(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"),
		})),
		capi.WithObjectClients(func(*capi.Cluster) (*capi.ObjectClient, error) {
			return client, nil
		}),
	)}
	prev := liveClusterFor
	liveClusterFor = func(ctx context.Context, _, namespace, name string) (*capi.LiveCluster, error) {
		return capi.ReadLiveCluster(ctx, client, namespace, name)
	}
	t.Cleanup(func() { liveClusterFor = prev })
	state, d := v6FromV7(ctx, &m)
	if d.HasError() {
		t.Fatal(d)
	}
	rec, d := loadTemplateRecord(ctx, fakePrivate(private))
	if d.HasError() {
		t.Fatal(d)
	}
	fake.ClearActions()
	if d := r.adoptImported(
		ctx, state, state, &m, &m, &capi.Checkpoint{}, rec.Current, &capi.TakeOverReport{},
	); d.HasError() {
		t.Fatalf("the imported stack cluster was refused: %v", d)
	}
	var classes []string
	for _, a := range fake.Actions() {
		pa, ok := a.(k8stesting.PatchActionImpl)
		if !ok || pa.GetPatchType() != k8stypes.ApplyPatchType ||
			pa.GetResource().Resource != "clusterclasss" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(pa.GetPatch(), &obj); err != nil {
			t.Fatal(err)
		}
		mds, _, _ := unstructured.NestedSlice(obj, "spec", "workers", "machineDeployments")
		for _, md := range mds {
			entry, _ := md.(map[string]any)
			class, _ := entry["class"].(string)
			classes = append(classes, class)
		}
	}
	slices.Sort(classes)
	// The live worker classes stand in for the placeholder.
	want := []string{"amd64", "amd64_amd", "amd64_intel"}
	slices.Sort(want)
	if !slices.Equal(classes, want) {
		t.Errorf("re-applied class carries worker classes %v, want %v", classes, want)
	}
}
