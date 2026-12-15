// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

// addManagedFields adds a managedFields entry for manager to the stored
// object, owning fields (a FieldsV1 set).
func addManagedFields(
	t *testing.T,
	fake *dynamicfake.FakeDynamicClient,
	gvr k8sschema.GroupVersionResource,
	namespace, name, manager string,
	op meta_v1.ManagedFieldsOperationType,
	fields map[string]any,
) {
	t.Helper()
	stored, err := fake.Tracker().Get(gvr, namespace, name)
	if err != nil {
		t.Fatal(err)
	}
	obj, _ := stored.(*unstructured.Unstructured)
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	obj.SetManagedFields(append(obj.GetManagedFields(), meta_v1.ManagedFieldsEntry{
		Manager:    manager,
		Operation:  op,
		APIVersion: obj.GetAPIVersion(),
		FieldsType: "FieldsV1",
		FieldsV1:   meta_v1.NewFieldsV1(string(raw)),
	}))
	if err := fake.Tracker().Update(gvr, obj, namespace); err != nil {
		t.Fatal(err)
	}
}

// tokenObjects stand in for the scoped token's objects (Task 22).
func tokenObjects() []unstructured.Unstructured {
	var out []unstructured.Unstructured
	for _, kind := range []struct{ apiVersion, kind string }{
		{"v1", "ServiceAccount"},
		{"v1", "Secret"},
	} {
		o := unstructured.Unstructured{Object: map[string]any{}}
		o.SetAPIVersion(kind.apiVersion)
		o.SetKind(kind.kind)
		o.SetNamespace("tinkerbell")
		o.SetName("talos-capi-token")
		out = append(out, o)
	}
	return out
}

// talosFirstApply is what the first apply after importing talos renders,
// with the control plane's BMC password sent again, and the fixture's
// managers as on talos: `terraform` on the topology entries and the BMC
// Secret, `kubectl-patch` updating the install Task.
func talosFirstApply(
	t *testing.T,
) (*capi.ObjectClient, []unstructured.Unstructured) {
	t.Helper()
	client, rendered, _, _ := talosFirstApplyImported(t)
	return client, rendered
}

// talosFirstApplyImported is talosFirstApply with the imported state and
// private keys.
func talosFirstApplyImported(
	t *testing.T,
) (*capi.ObjectClient, []unstructured.Unstructured, clusterResourceModel, map[string][]byte) {
	t.Helper()
	ctx := context.Background()
	client, fake := talosImportCluster(t, nil)
	m, private, diags := importClusterViaServer(t)
	if hasError(diags) {
		t.Fatalf("import failed:\n%s", diagText(diags))
	}
	addManagedFields(
		t,
		fake,
		k8sschema.GroupVersionResource{
			Group:    "cluster.x-k8s.io",
			Version:  "v1beta2",
			Resource: "clusters",
		},
		"tinkerbell",
		"talos",
		"terraform",
		meta_v1.ManagedFieldsOperationApply,
		map[string]any{"f:spec": map[string]any{"f:topology": map[string]any{
			"f:workers": map[string]any{"f:machineDeployments": map[string]any{}},
		}}},
	)
	addManagedFields(
		t,
		fake,
		k8sschema.GroupVersionResource{
			Group:    "tinkerbell.org",
			Version:  "v1alpha2",
			Resource: "tasks",
		},
		"tinkerbell",
		"talos-install",
		"kubectl-patch",
		meta_v1.ManagedFieldsOperationUpdate,
		map[string]any{"f:spec": map[string]any{"f:actions": map[string]any{}}},
	)

	mgr := capi.NewManager(
		capi.WithManifestGenerator(capi.NewManifestGenerator(fixtureKinds{
			fixtureCatalog(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"),
		})),
		capi.WithObjectClients(func(*capi.Cluster) (*capi.ObjectClient, error) {
			return client, nil
		}),
	)
	opts, d := buildCreateOptionsV7(ctx, &m, &m, map[string]string{"talos-10-1-40-31": "new"})
	if d.HasError() {
		t.Fatal(d)
	}
	rec, d := loadTemplateRecord(ctx, fakePrivate(private))
	if d.HasError() {
		t.Fatal(d)
	}
	opts.Recorded, opts.RecordedKinds = rec.Current, rec.Kinds
	opts.ManagementKubeconfig = "/tmp/mgmt"
	rendered, err := mgr.RenderObjects(ctx, *opts)
	if err != nil {
		t.Fatal(err)
	}
	return client, append(rendered, tokenObjects()...), m, private
}

// warningText is the one warning's detail; it fails unless there is
// exactly one.
func warningText(t *testing.T, diags diag.Diagnostics) string {
	t.Helper()
	if diags.HasError() || len(diags.Warnings()) != 1 {
		t.Fatalf("want one warning, got %v", diags)
	}
	return diags.Warnings()[0].Detail()
}

func TestClusterPlanWarnings_TalosFirstApply(t *testing.T) {
	client, rendered := talosFirstApply(t)
	text := warningText(t, clusterPlanWarnings(context.Background(), client, rendered, true))
	// The live worker classes stand in for the placeholder: no worker class
	// and none of its templates are added.
	if strings.Contains(text, capi.PlaceholderWorkerClass) {
		t.Errorf("warning names the placeholder beside the live worker classes:\n%s", text)
	}
	for _, want := range []string{
		// The "*" selectors.
		`"*"`,
		// The token objects.
		"ServiceAccount tinkerbell/talos-capi-token",
		// Takeovers, naming the managers.
		"Cluster tinkerbell/talos (terraform)",
		"Secret tinkerbell/talos-10-1-40-31-auth (terraform)",
		// The BMC password sent again.
		"re-sends the BMC password in Secret tinkerbell/talos-10-1-40-31-auth",
		// The install Task's Update-owned fields (B5).
		"Task tinkerbell/talos-install: kubectl-patch (spec.actions)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("warning does not say %q:\n%s", want, text)
		}
	}
	// The cluster's own templates keep their live names: not created.
	if strings.Contains(text, "talos-control-plane-8884ddc1") {
		t.Errorf("warning lists a template that exists:\n%s", text)
	}
}

func TestClusterPlanWarnings_NothingToSay(t *testing.T) {
	ctx := context.Background()
	client, _ := talosImportCluster(t, nil)
	var rendered []unstructured.Unstructured
	for _, ref := range []struct {
		gvk  k8sschema.GroupVersionKind
		name string
	}{
		{k8sschema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "ClusterClass"}, "talos"},
		{k8sschema.GroupVersionKind{Group: "tinkerbell.org", Version: "v1alpha2", Kind: "Task"}, "talos-install"},
	} {
		live, err := client.Get(ctx, ref.gvk, "tinkerbell", ref.name)
		if err != nil {
			t.Fatal(err)
		}
		rendered = append(rendered, *live)
	}
	if diags := clusterPlanWarnings(ctx, client, rendered, false); len(diags) > 0 {
		t.Errorf("rendered equals live, yet: %v", diags)
	}
}

// hasWarning reports whether resp warns with summary.
func hasWarning(resp *tfprotov6.PlanResourceChangeResponse, summary string) bool {
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityWarning && d.Summary == summary {
			return true
		}
	}
	return false
}

// An update plan of a ready cluster warns with what it changes beside the
// plan; a plan with no change reaches nothing.
func TestClusterResource_ModifyPlan_WarnsObjectChanges(t *testing.T) {
	ctx := context.Background()
	client, rendered, m, private := talosFirstApplyImported(t)
	var reached int
	prev := planObjectChanges
	planObjectChanges = func(
		context.Context,
		capi.CreateClusterOptions,
	) (*capi.ObjectClient, []unstructured.Unstructured, error) {
		reached++
		return client, rendered, nil
	}
	t.Cleanup(func() { planObjectChanges = prev })

	s := schemaOf(t, NewClusterResource())
	prior := tfsdk.State{Schema: s}
	if d := prior.Set(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	same := planThroughServer(t, ctx, prior, prior, prior, private)
	if hasWarning(same, "Object changes the plan does not show") || reached != 0 {
		t.Errorf("a plan with no change warned (reached the cluster %d times)", reached)
	}

	changed := setAt(t, ctx, prior, path.Root("kubernetes_version"), types.StringValue("v1.37.1"))
	update := planThroughServer(t, ctx, prior, changed, changed, private)
	if !hasWarning(update, "Object changes the plan does not show") {
		t.Errorf("an update plan did not warn: %v", update.Diagnostics)
	}
}

// The token objects the apply creates after its run (design §7) are listed
// by the plan that leads to it, though the stack does not render them (B3).
func TestClusterResource_ModifyPlan_WarnsTheTokenObjects(t *testing.T) {
	ctx := context.Background()
	client, rendered, m, private := talosFirstApplyImported(t)
	var stackOnly []unstructured.Unstructured
	for _, o := range rendered {
		if o.GetName() != "talos-capi-token" {
			stackOnly = append(stackOnly, o)
		}
	}
	prev := planObjectChanges
	planObjectChanges = func(
		context.Context,
		capi.CreateClusterOptions,
	) (*capi.ObjectClient, []unstructured.Unstructured, error) {
		return client, stackOnly, nil
	}
	t.Cleanup(func() { planObjectChanges = prev })

	s := schemaOf(t, NewClusterResource())
	prior := tfsdk.State{Schema: s}
	if d := prior.Set(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	changed := setAt(t, ctx, prior, path.Root("kubernetes_version"), types.StringValue("v1.37.1"))
	update := planThroughServer(t, ctx, prior, changed, changed, private)
	var text string
	for _, d := range update.Diagnostics {
		if d.Summary == "Object changes the plan does not show" {
			text = d.Detail
		}
	}
	for _, want := range []string{
		"ServiceAccount tinkerbell/" + capi.TokenAccount("talos"),
		"Secret tinkerbell/" + capi.TokenSecretName("talos"),
		"Role tinkerbell/" + capi.TokenAccount("talos"),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("warning does not name %q:\n%s", want, text)
		}
	}
}
