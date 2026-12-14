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
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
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
