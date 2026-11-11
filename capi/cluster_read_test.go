// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/clientcmd"
)

// fakeBootstrapper stands in for the kind bootstrapper: the clusters in
// exists are reachable, and Kubeconfig exports each one's kubeconfig into
// dir on every call, as the real one does. Deletions and exports are
// recorded by name.
type fakeBootstrapper struct {
	dir      string
	exists   map[string]bool
	exported []string
	deleted  []string
	// deleteErr, when set, is what Delete returns after recording the name.
	deleteErr error
}

func (f *fakeBootstrapper) Create(
	_ context.Context,
	opts capi.BootstrapOptions,
) (*capi.Cluster, error) {
	return &capi.Cluster{Name: opts.Name, KubeconfigPath: filepath.Join(f.dir, opts.Name)}, nil
}

func (f *fakeBootstrapper) Delete(_ context.Context, c *capi.Cluster) error {
	f.deleted = append(f.deleted, c.Name)
	return f.deleteErr
}

func (f *fakeBootstrapper) Exists(_ context.Context, name string) (bool, error) {
	return f.exists[name], nil
}

func (f *fakeBootstrapper) Kubeconfig(_ context.Context, name string) (string, error) {
	f.exported = append(f.exported, name)
	if !f.exists[name] {
		return "", fmt.Errorf("bootstrap cluster %s: %w", name, capi.ErrBootstrapClusterNotFound)
	}
	p := filepath.Join(f.dir, name+"-kubeconfig")
	if err := os.WriteFile(p, []byte(dummyKubeconfig), 0o600); err != nil {
		return "", err
	}
	return p, nil
}

// selfManagedCluster turns the stored external cluster into a self-managed
// one at the given phase, naming its bootstrap cluster (or not, with "").
func selfManagedCluster(
	t *testing.T,
	phase capi.Phase,
	bootstrap string,
) clusterResourceModel {
	t.Helper()
	ctx := context.Background()
	state := storedExternalCluster(t)
	mgmt := nullManagement()
	mgmt.SelfManaged = types.BoolValue(true)
	state.Management = mustObject(t, ctx, managementAttrTypes(), mgmt)
	state.Status = mustObject(t, ctx, statusAttrTypes(), statusModel{
		Phase:            types.StringValue(string(phase)),
		Error:            types.StringNull(),
		Endpoint:         types.StringValue("https://10.0.0.10:6443"),
		CACertificate:    types.StringNull(),
		Description:      types.StringNull(),
		BootstrapCluster: stringOrNull(bootstrap),
		Conditions:       types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
	})
	if d := setRef(ctx, &state); d.HasError() {
		t.Fatal(d)
	}
	return state
}

// withRootSecrets gives the cluster a root credential in provider_secrets.
func withRootSecrets(t *testing.T, state *clusterResourceModel) {
	t.Helper()
	crt, key := testClusterCA(t)
	secrets, d := providerSecretsToDynamic(context.Background(), map[string]string{
		"dev-ca/tls.crt": crt,
		"dev-ca/tls.key": key,
	})
	if d.HasError() {
		t.Fatal(d)
	}
	state.ProviderSecrets = secrets
}

// privateState encodes private keys as the protocol carries them.
func privateState(t *testing.T, keys map[string]any) []byte {
	t.Helper()
	m := map[string][]byte{}
	for k, v := range keys {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		m[k] = raw
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// readCluster runs capi_cluster's Read through the provider server.
func readCluster(
	t *testing.T,
	server clusterServer,
	state *clusterResourceModel,
	private []byte,
) *tfprotov6.ReadResourceResponse {
	t.Helper()
	resp, err := server.ReadResource(context.Background(), &tfprotov6.ReadResourceRequest{
		TypeName:     "capi_cluster",
		CurrentState: server.dv(t, state),
		Private:      private,
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// deleteCluster runs capi_cluster's Delete through the provider server.
func deleteCluster(
	t *testing.T,
	server clusterServer,
	state *clusterResourceModel,
	private []byte,
) *tfprotov6.ApplyResourceChangeResponse {
	t.Helper()
	resp, err := server.ApplyResourceChange(
		context.Background(),
		&tfprotov6.ApplyResourceChangeRequest{
			TypeName:       "capi_cluster",
			PriorState:     server.dv(t, state),
			PlannedState:   server.dv(t, nil),
			Config:         server.dv(t, nil),
			PlannedPrivate: private,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func diagnosticsOf(diags []*tfprotov6.Diagnostic, severity tfprotov6.DiagnosticSeverity) []string {
	var out []string
	for _, d := range diags {
		if d.Severity == severity {
			out = append(out, d.Summary+": "+d.Detail)
		}
	}
	return out
}

// wantState fails unless the returned state is the prior one.
func wantPriorState(
	t *testing.T,
	server clusterServer,
	got *tfprotov6.DynamicValue,
	prior *clusterResourceModel,
) {
	t.Helper()
	st, ok := server.state(t, got)
	if !ok {
		t.Fatal("the resource must stay in state")
	}
	want := tfsdk.State{Schema: server.schema, Raw: modelRaw(t, server.schema, prior)}
	for _, n := range []string{"status", "management", "ref", "kubernetes_version"} {
		if g, w := attrAt(t, st, path.Root(n)), attrAt(t, want, path.Root(n)); !g.Equal(w) {
			t.Errorf("%s = %v, want the prior %v", n, g, w)
		}
	}
}

// A Cluster gone from a reachable management cluster was deleted out of
// band: the resource leaves state.
func TestClusterResource_ReadRemovesADeletedCluster(t *testing.T) {
	stubClusterManager(t, clusterStub{getErr: fmt.Errorf("x: %w", capi.ErrClusterNotFound)})
	state := storedExternalCluster(t)
	server := newClusterServer(t)
	resp := readCluster(t, server, &state, nil)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatal(errs)
	}
	if _, ok := server.state(t, resp.NewState); ok {
		t.Error("a cluster deleted out of band leaves state")
	}
}

// A management cluster that cannot be read is an error, as it is for every
// dependent resource, and the state stays as it was.
func TestClusterResource_ReadErrorsOnAnUnreadableManagementCluster(t *testing.T) {
	stubClusterManager(t, clusterStub{getErr: errors.New("connection refused")})
	state := storedExternalCluster(t)
	server := newClusterServer(t)
	resp := readCluster(t, server, &state, nil)
	errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError)
	if len(errs) != 1 || !strings.HasPrefix(errs[0], "Reading cluster: ") ||
		!strings.Contains(errs[0], "connection refused") {
		t.Fatalf("diagnostics = %+v", resp.Diagnostics)
	}
	wantPriorState(t, server, resp.NewState, &state)
	if resp.NewIdentity == nil {
		t.Error("the identity is set on every read")
	}
}

// A connection that cannot be opened is an error on management.
func TestClusterResource_ReadErrorsOnAnUnusableConnection(t *testing.T) {
	stubClusterManager(t, clusterStub{})
	state := storedExternalCluster(t)
	mgmt := nullManagement()
	mgmt.Kubeconfig = types.StringValue("not: [a kubeconfig")
	state.Management = mustObject(t, context.Background(), managementAttrTypes(), mgmt)
	server := newClusterServer(t)
	resp := readCluster(t, server, &state, nil)
	errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError)
	if len(errs) != 1 || !strings.HasPrefix(errs[0], "Management cluster connection: ") {
		t.Fatalf("diagnostics = %+v", resp.Diagnostics)
	}
	wantPriorState(t, server, resp.NewState, &state)
}

// A state upgraded from schema 5 records no connection: one warning, and
// the state is kept for the apply that records it.
func TestClusterResource_ReadWarnsWithoutAConnection(t *testing.T) {
	stubClusterManager(t, clusterStub{})
	state := storedExternalCluster(t)
	state.Management = types.ObjectNull(managementAttrTypes())
	state.Ref = types.ObjectNull(clusterRefAttrTypes())
	server := newClusterServer(t)
	resp := readCluster(t, server, &state, nil)
	if len(resp.Diagnostics) != 1 ||
		resp.Diagnostics[0].Severity != tfprotov6.DiagnosticSeverityWarning ||
		resp.Diagnostics[0].Summary != "No management connection recorded" {
		t.Fatalf("diagnostics = %+v", resp.Diagnostics)
	}
	wantPriorState(t, server, resp.NewState, &state)
}

// A self-managed cluster whose destroy moved its objects to a bootstrap
// cluster and then failed answers not-found on itself: the resource stays,
// with a warning, so the next destroy resumes there, and the delete
// checkpoint survives the read.
func TestClusterResource_ReadKeepsAClusterMovedByADestroy(t *testing.T) {
	stubClusterManager(t, clusterStub{getErr: fmt.Errorf("x: %w", capi.ErrClusterNotFound)})
	state := selfManagedCluster(t, capi.PhaseReady, "")
	withRootSecrets(t, &state)
	private := privateState(t, map[string]any{
		privateKeyDelete: capi.DeleteCheckpoint{
			Version: capi.CheckpointVersion,
			MovedTo: &capi.BootstrapRecord{Type: "kind", Name: "dev-bootstrap", Host: "runner-a"},
		},
	})
	server := newClusterServer(t)
	resp := readCluster(t, server, &state, private)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatal(errs)
	}
	warnings := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityWarning)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "dev-bootstrap on runner-a") ||
		!strings.Contains(warnings[0], "terraform destroy again") {
		t.Fatalf("diagnostics = %+v", resp.Diagnostics)
	}
	wantPriorState(t, server, resp.NewState, &state)
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(resp.Private, &keys); err != nil || len(keys[privateKeyDelete]) == 0 {
		t.Errorf("the delete checkpoint must survive the read: %s (%v)", resp.Private, err)
	}
}

// Without a delete checkpoint, a self-managed cluster gone from itself was
// deleted out of band; it reaches itself through the derived credential.
func TestClusterResource_ReadRemovesASelfManagedClusterDeletedOutOfBand(t *testing.T) {
	stubClusterManager(t, clusterStub{getErr: fmt.Errorf("x: %w", capi.ErrClusterNotFound)})
	state := selfManagedCluster(t, capi.PhaseReady, "")
	withRootSecrets(t, &state)
	server := newClusterServer(t)
	resp := readCluster(t, server, &state, nil)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatal(errs)
	}
	if _, ok := server.state(t, resp.NewState); ok {
		t.Error("a cluster deleted out of band leaves state")
	}
}

// An unfinished create is read through its kind bootstrap cluster, whose
// kubeconfig the bootstrapper exports for the read (the file a create
// wrote may be gone); the read learns nothing about the bootstrap and
// keeps its name, which destroy needs.
func TestClusterResource_ReadKeepsTheBootstrapOfAnUnfinishedCreate(t *testing.T) {
	bs := &fakeBootstrapper{dir: t.TempDir(), exists: map[string]bool{"dev-bootstrap": true}}
	stubClusterManager(t, clusterStub{}, capi.WithBootstrapper(bs))
	onHost(t, "runner-a")
	state := selfManagedCluster(t, capi.PhaseControlPlaneInitialized, "dev-bootstrap")
	private := privateState(t, map[string]any{
		privateKeyCreate: capi.Checkpoint{
			Version:   capi.CheckpointVersion,
			Bootstrap: &capi.BootstrapRecord{Type: "kind", Name: "dev-bootstrap", Host: "runner-a"},
			Attempts:  1,
		},
	})
	server := newClusterServer(t)
	resp := readCluster(t, server, &state, private)
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v", resp.Diagnostics)
	}
	if bs.exported == nil || bs.exported[0] != "dev-bootstrap" {
		t.Errorf("the bootstrapper exports the kubeconfig: %v", bs.exported)
	}
	st, ok := server.state(t, resp.NewState)
	if !ok {
		t.Fatal("the resource stays")
	}
	var status statusModel
	if d := st.GetAttribute(context.Background(), path.Root("status"), &status); d.HasError() {
		t.Fatal(d)
	}
	if status.BootstrapCluster.ValueString() != "dev-bootstrap" ||
		status.Phase.ValueString() != string(capi.PhaseControlPlaneInitialized) {
		t.Errorf("status = %+v, want the bootstrap and the phase kept", status)
	}
}

// Reading an unfinished self-managed create through a bootstrap that
// cannot be reached warns and keeps the state: the plan drives the resume.
func TestClusterResource_ReadWarnsForAnUnfinishedCreate(t *testing.T) {
	bs := &fakeBootstrapper{dir: t.TempDir(), exists: map[string]bool{}}
	stubClusterManager(t, clusterStub{}, capi.WithBootstrapper(bs))
	onHost(t, "runner-a")
	state := selfManagedCluster(t, capi.PhaseControlPlaneInitialized, "dev-bootstrap")
	server := newClusterServer(t)
	resp := readCluster(t, server, &state, nil)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatal(errs)
	}
	warnings := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityWarning)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "bootstrap cluster not found") {
		t.Fatalf("diagnostics = %+v", resp.Diagnostics)
	}
	wantPriorState(t, server, resp.NewState, &state)

	// A bootstrap that answers but whose read fails, likewise.
	stubClusterManager(
		t,
		clusterStub{getErr: errors.New("connection refused")},
		capi.WithBootstrapper(
			&fakeBootstrapper{dir: t.TempDir(), exists: map[string]bool{"dev-bootstrap": true}},
		),
	)
	server = newClusterServer(t)
	resp = readCluster(t, server, &state, nil)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatal(errs)
	}
	if w := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityWarning); len(w) != 1 ||
		!strings.Contains(w[0], "connection refused") {
		t.Fatalf("diagnostics = %+v", resp.Diagnostics)
	}
	wantPriorState(t, server, resp.NewState, &state)
}

// Destroying an external cluster deletes its Cluster object through the
// management connection.
func TestClusterResource_DeleteExternal(t *testing.T) {
	var deleted []string
	stubClusterManager(t, clusterStub{deleted: &deleted})
	state := storedExternalCluster(t)
	server := newClusterServer(t)
	resp := deleteCluster(t, server, &state, nil)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatal(errs)
	}
	if len(deleted) != 1 || !strings.HasPrefix(deleted[0], "default/dev via ") {
		t.Errorf("deleted = %v", deleted)
	}
	if _, ok := server.state(t, resp.NewState); ok {
		t.Error("the resource is gone")
	}
}

// Destroying an unfinished create whose status lost the bootstrap name
// finds it in the checkpoint, reaches the kind cluster through the
// bootstrapper's export, deletes the Cluster there and the bootstrap.
func TestClusterResource_DeleteUnfinishedCreateThroughTheCheckpoint(t *testing.T) {
	var deleted []string
	bs := &fakeBootstrapper{dir: t.TempDir(), exists: map[string]bool{"dev-bootstrap": true}}
	stubClusterManager(t, clusterStub{deleted: &deleted}, capi.WithBootstrapper(bs))
	onHost(t, "runner-a")
	state := selfManagedCluster(t, capi.PhaseControlPlaneInitialized, "")
	private := privateState(t, map[string]any{
		privateKeyCreate: capi.Checkpoint{
			Version:   capi.CheckpointVersion,
			Bootstrap: &capi.BootstrapRecord{Type: "kind", Name: "dev-bootstrap", Host: "runner-a"},
			Attempts:  1,
		},
	})
	server := newClusterServer(t)
	resp := deleteCluster(t, server, &state, private)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatal(errs)
	}
	want := "default/dev via " + filepath.Join(bs.dir, "dev-bootstrap-kubeconfig")
	if len(deleted) != 1 || deleted[0] != want {
		t.Errorf("deleted = %v, want [%s]", deleted, want)
	}
	if len(bs.deleted) != 1 || bs.deleted[0] != "dev-bootstrap" {
		t.Errorf("bootstrap clusters deleted = %v", bs.deleted)
	}
	if _, ok := server.state(t, resp.NewState); ok {
		t.Error("the resource is gone")
	}
}

// Destroying an unfinished create that started something, with no record of
// where, is an error: forgetting the resource would leave it running. One
// that started nothing has nothing to tear down.
func TestClusterResource_DeleteUnfinishedCreateWithoutABootstrapName(t *testing.T) {
	var deleted []string
	stubClusterManager(
		t,
		clusterStub{deleted: &deleted},
		capi.WithBootstrapper(&fakeBootstrapper{dir: t.TempDir()}),
	)
	server := newClusterServer(t)

	state := selfManagedCluster(t, capi.PhaseControlPlaneInitialized, "")
	resp := deleteCluster(t, server, &state, nil)
	errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError)
	if len(errs) != 1 || !strings.HasPrefix(errs[0], "Bootstrap cluster unknown: ") ||
		!strings.Contains(errs[0], "control_plane_initialized") {
		t.Fatalf("diagnostics = %+v", resp.Diagnostics)
	}
	if _, ok := server.state(t, resp.NewState); !ok {
		t.Error("a failed destroy keeps the resource")
	}

	state = selfManagedCluster(t, capi.PhaseBootstrapping, "")
	resp = deleteCluster(t, server, &state, nil)
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v", resp.Diagnostics)
	}
	if _, ok := server.state(t, resp.NewState); ok || len(deleted) != 0 {
		t.Error("nothing started: the resource just goes")
	}
}

// A kubeconfig derived from provider_secrets and status.endpoint reaches
// the cluster with a certificate the cluster CA issued.
func TestClusterResource_DerivedKubeconfig(t *testing.T) {
	ctx := context.Background()
	r := &clusterResource{}
	state := selfManagedCluster(t, capi.PhaseReady, "")

	if _, _, err := r.derivedKubeconfig(ctx, &state); err == nil ||
		!strings.Contains(err.Error(), "no root credential") {
		t.Errorf("without provider_secrets: %v", err)
	}
	withRootSecrets(t, &state)
	noEndpoint := state
	noEndpoint.Status = mustObject(t, ctx, statusAttrTypes(), nullStatusModel())
	if _, _, err := r.derivedKubeconfig(ctx, &noEndpoint); err == nil ||
		!strings.Contains(err.Error(), "status.endpoint") {
		t.Errorf("without an endpoint: %v", err)
	}

	p, cleanup, err := r.derivedKubeconfig(ctx, &state)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.LoadFromFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Clusters["dev"] == nil || cfg.Clusters["dev"].Server != "https://10.0.0.10:6443" {
		t.Errorf("kubeconfig = %+v", cfg)
	}
	user := cfg.AuthInfos["terraform-provider-capi"]
	if user == nil {
		t.Fatalf("kubeconfig users = %v", cfg.AuthInfos)
	}
	block, _ := pem.Decode(user.ClientCertificateData)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	caBlock, _ := pem.Decode(cfg.Clusters["dev"].CertificateAuthorityData)
	ca, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := cert.CheckSignatureFrom(ca); err != nil {
		t.Errorf("the client certificate must be signed by the cluster CA: %v", err)
	}
	cleanup()
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the cleanup removes the file: %v", err)
	}
}

func TestBootstrapNameFrom(t *testing.T) {
	status := &statusModel{BootstrapCluster: types.StringValue("from-status")}
	cp := &capi.Checkpoint{Bootstrap: &capi.BootstrapRecord{Name: "from-checkpoint"}}
	if got := bootstrapNameFrom(status, cp); got != "from-status" {
		t.Errorf("status first: %q", got)
	}
	if got := bootstrapNameFrom(
		&statusModel{BootstrapCluster: types.StringNull()},
		cp,
	); got != "from-checkpoint" {
		t.Errorf("then the checkpoint: %q", got)
	}
	if got := bootstrapNameFrom(nil, &capi.Checkpoint{}); got != "" {
		t.Errorf("neither: %q", got)
	}

	phase := func(p capi.Phase) *statusModel { return &statusModel{Phase: types.StringValue(string(p))} }
	if bootstrapStarted(nil, &capi.Checkpoint{}) ||
		bootstrapStarted(phase(capi.PhaseBootstrapping), nil) ||
		bootstrapStarted(&statusModel{Phase: types.StringNull()}, nil) {
		t.Error("nothing recorded, nothing started")
	}
	if !bootstrapStarted(phase(capi.PhaseInitialized), nil) ||
		!bootstrapStarted(phase(capi.PhaseBootstrapping), cp) {
		t.Error("a later phase, or a recorded bootstrap, means one was started")
	}
}

// kubeadmControlPlane is a live KubeadmControlPlane with a version and a
// replica count.
func kubeadmControlPlane(
	namespace, name, version string,
	replicas int64,
) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{}}
	obj.SetAPIVersion("controlplane.cluster.x-k8s.io/v1beta2")
	obj.SetKind("KubeadmControlPlane")
	obj.SetNamespace(namespace)
	obj.SetName(name)
	obj.Object["spec"] = map[string]any{"version": version, "replicas": replicas}
	return obj
}

// directClusterSpec is a direct-mode Cluster's spec naming its control plane.
func directClusterSpec(controlPlane string, network map[string]any) map[string]any {
	spec := map[string]any{
		"controlPlaneRef": map[string]any{
			"apiGroup": "controlplane.cluster.x-k8s.io",
			"kind":     "KubeadmControlPlane",
			"name":     controlPlane,
		},
	}
	if network != nil {
		spec["clusterNetwork"] = network
	}
	return spec
}

// A refresh reads the version and replica count back from the control
// plane: an edit out of band plans the revert (and the rollout warning)
// instead of being re-applied silently by the next update.
func TestClusterResource_ReadRefreshesDriftedInputs(t *testing.T) {
	ctx := context.Background()
	stubClusterManager(t, clusterStub{
		spec: directClusterSpec("dev-control-plane", map[string]any{
			"serviceDomain": "cluster.local",
			"pods":          map[string]any{"cidrBlocks": []any{"10.244.0.0/16"}},
		}),
		controlPlane: kubeadmControlPlane("default", "dev-control-plane", "v1.32.0", 3),
	})
	state := storedExternalCluster(t)
	var cp controlPlaneSpecModel
	if d := state.ControlPlane.As(ctx, &cp, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	cp.Replicas = types.Int64Value(1)
	state.ControlPlane = mustObject(t, ctx, controlPlaneSpecAttrTypes(), cp)
	server := newClusterServer(t)
	resp := readCluster(t, server, &state, nil)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatal(errs)
	}
	st, ok := server.state(t, resp.NewState)
	if !ok {
		t.Fatal("the resource must stay in state")
	}
	var got clusterResourceModel
	if d := st.Get(ctx, &got); d.HasError() {
		t.Fatal(d)
	}
	if got.KubernetesVersion.ValueString() != "v1.32.0" {
		t.Errorf("kubernetes_version = %v, want the live v1.32.0", got.KubernetesVersion)
	}
	if d := got.ControlPlane.As(ctx, &cp, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if cp.Replicas.ValueInt64() != 3 {
		t.Errorf("control_plane.replicas = %v, want the live 3", cp.Replicas)
	}
	// A network the configuration leaves out is the controller's default,
	// never drift.
	if !got.Network.IsNull() {
		t.Errorf("network = %v, want null as configured", got.Network)
	}

	// An unconfigured replica count is the controller's default too, and a
	// cluster whose create has not finished is not the truth yet.
	state = storedExternalCluster(t)
	var status statusModel
	if d := state.Status.As(ctx, &status, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	status.Phase = types.StringValue(string(capi.PhaseMoved))
	state.Status = mustObject(t, ctx, statusAttrTypes(), status)
	resp = readCluster(t, server, &state, nil)
	st, _ = server.state(t, resp.NewState)
	if d := st.Get(ctx, &got); d.HasError() {
		t.Fatal(d)
	}
	if got.KubernetesVersion.ValueString() != "v1.31.0" {
		t.Errorf("kubernetes_version = %v before the create finished, want the configured v1.31.0",
			got.KubernetesVersion)
	}
}

// The members of `network` and the topology variables the configuration
// sets are refreshed one by one; what it leaves out stays out, and an
// equal value keeps its spelling.
func TestRefreshInputs_ProjectsOntoTheConfiguration(t *testing.T) {
	ctx := context.Background()
	network := func(pods []string, domain types.String) types.Object {
		t.Helper()
		var cidrs types.Object
		if pods == nil {
			cidrs = types.ObjectNull(networkRangesAttrTypes())
		} else {
			cidrs = mustObject(t, ctx, networkRangesAttrTypes(), networkRangesModel{
				CIDRBlocks: types.ListValueMust(types.StringType, stringValues(pods)),
			})
		}
		return mustObject(t, ctx, clusterNetworkAttrTypes(), clusterNetworkModel{
			ControlPlaneEndpoint: types.ObjectNull(endpointAttrTypes()),
			Pods:                 cidrs,
			Services:             types.ObjectNull(networkRangesAttrTypes()),
			ServiceDomain:        domain,
		})
	}
	variables := func(m map[string]any) types.Dynamic {
		t.Helper()
		v, d := dynamicFromMap(m)
		if d.HasError() {
			t.Fatal(d)
		}
		return v
	}
	live := &capi.LiveInputs{
		Topology:          true,
		KubernetesVersion: "v1.31.0",
		Network: capi.NetworkConfig{
			PodCIDRs:      []string{"10.244.0.0/16"},
			ServiceCIDRs:  []string{"10.96.0.0/12"},
			ServiceDomain: "cluster.local",
		},
		Variables: map[string]any{"talosVersion": "v1.13", "defaulted": true},
	}
	data := storedExternalCluster(t)
	data.Network = network([]string{"10.244.0.0/16"}, types.StringNull())
	data.Variables = variables(map[string]any{"talosVersion": "v1.13"})
	before := data
	if d := refreshInputs(ctx, &data, live); d.HasError() {
		t.Fatal(d)
	}
	if !data.Network.Equal(before.Network) || !data.Variables.Equal(before.Variables) ||
		!data.KubernetesVersion.Equal(before.KubernetesVersion) {
		t.Errorf("an equal configuration changed: network %v, variables %v",
			data.Network, data.Variables)
	}

	// The pod range and the variable changed live; the service range and
	// the defaulted variable stay out of the configuration.
	live.Network.PodCIDRs = []string{"10.200.0.0/16"}
	live.Variables["talosVersion"] = "v1.14"
	if d := refreshInputs(ctx, &data, live); d.HasError() {
		t.Fatal(d)
	}
	if want := network([]string{"10.200.0.0/16"}, types.StringNull()); !data.Network.Equal(want) {
		t.Errorf("network = %v, want %v", data.Network, want)
	}
	if want := variables(
		map[string]any{"talosVersion": "v1.14"},
	); !sameInput(
		data.Variables,
		want,
	) {
		t.Errorf("variables = %v, want %v", data.Variables, want)
	}

	// A variable the Cluster lost is drift too: it leaves the state so the
	// plan adds it back.
	delete(live.Variables, "talosVersion")
	if d := refreshInputs(ctx, &data, live); d.HasError() {
		t.Fatal(d)
	}
	if want := variables(map[string]any{}); !sameInput(data.Variables, want) {
		t.Errorf("variables = %v, want none", data.Variables)
	}
}

func stringValues(in []string) []attr.Value {
	out := make([]attr.Value, len(in))
	for i, s := range in {
		out[i] = types.StringValue(s)
	}
	return out
}

// fakeMover (with provider_adoption_test.go's fakeInstaller) lets a
// self-managed destroy run its reverse pivot through the provider server
// without clusterctl.
type fakeMover struct{}

func (fakeMover) Move(context.Context, *capi.Cluster, *capi.Cluster, capi.MoveOptions) error {
	return nil
}

// A self-managed destroy whose reverse pivot deleted the cluster but could
// not delete its bootstrap cluster removes the resource with a warning: the
// cluster is gone, only the kind cluster is left for the operator.
func TestClusterResource_DeleteWarnsWhenTheBootstrapIsLeft(t *testing.T) {
	fb := &fakeBootstrapper{
		dir:       t.TempDir(),
		deleteErr: errors.New("docker: daemon not responding"),
	}
	stubClusterManager(
		t,
		clusterStub{},
		capi.WithBootstrapper(fb),
		capi.WithMover(fakeMover{}),
		capi.WithInstaller(&fakeInstaller{}),
		capi.WithQuiescer(fakeQuiescer{}),
		capi.WithAddonInstaller(fakeAddons{}),
	)
	state := selfManagedCluster(t, capi.PhaseReady, "")
	withRootSecrets(t, &state)
	server := newClusterServer(t)
	resp := deleteCluster(t, server, &state, nil)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatalf("errors = %v", errs)
	}
	warnings := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityWarning)
	if len(warnings) != 1 || !strings.HasPrefix(warnings[0], "Bootstrap cluster left running") ||
		!strings.Contains(warnings[0], "dev-bootstrap") {
		t.Errorf("warnings = %v, want one naming the bootstrap cluster", warnings)
	}
	if _, ok := server.state(t, resp.NewState); ok {
		t.Error("the deleted cluster must leave state")
	}
	if len(fb.deleted) != 1 || fb.deleted[0] != "dev-bootstrap" {
		t.Errorf("bootstrap deletions = %v", fb.deleted)
	}
}

// fakeQuiescer and fakeAddons stand in for the handover's Tinkerbell
// quiescence and addon stack on the reverse pivot.
type fakeQuiescer struct{}

func (fakeQuiescer) WaitForQuiescence(
	context.Context,
	*capi.Cluster,
	string,
	capi.WaitOptions,
) error {
	return nil
}

type fakeAddons struct{}

func (fakeAddons) Install(context.Context, *capi.Cluster, capi.AddonSet) error   { return nil }
func (fakeAddons) Uninstall(context.Context, *capi.Cluster, capi.AddonSet) error { return nil }
