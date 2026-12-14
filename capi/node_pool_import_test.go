// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

// poolImportClients serves the import and the resource from client, and
// records the test token as the reference's (TestMain).
func poolImportClients(t *testing.T, client *capi.ObjectClient) {
	t.Helper()
	t.Setenv("KUBE_CONFIG_PATH", filepath.Join(t.TempDir(), "config"))
	stubNodeGroupClients(t, client)
}

// seedPoolMachine applies a machine's Secret and Hardware as a stack renders
// them, under manager.
func seedPoolMachine(t *testing.T, client *capi.ObjectClient, m capi.StackMachine) {
	t.Helper()
	objs, err := capi.MachineObjects("tinkerbell", "talos", m, capi.NetworkSeed{Prefix: 24}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range objs {
		if _, err := client.WithFieldManager("terraform").
			Apply(context.Background(), &objs[i], false); err != nil {
			t.Fatal(err)
		}
	}
}

func amdMachine() capi.StackMachine {
	return capi.StackMachine{
		Name:       "talos-10-1-40-41",
		MAC:        "B8:AE:ED:7E:3F:6E",
		IP:         "10.1.40.41",
		IPXEBinary: "snp-x86_64.efi",
		Disk:       "/dev/nvme0n1",
		Arch:       "amd64",
		Variant:    "amd64_amd",
		Role:       "worker",
		BMC: &capi.StackBMC{
			Host:        "10.0.147.9",
			Port:        443,
			Protocol:    capi.BMCProtocolRedfish,
			InsecureTLS: true,
			BootMode:    "UEFI",
			Username:    "admin",
			Password:    "secret",
		},
	}
}

func importPoolViaServer(t *testing.T, id string) (nodePoolResourceModel, []byte, tftypes.Value) {
	t.Helper()
	ctx := context.Background()
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.ImportResourceState(
		ctx,
		&tfprotov6.ImportResourceStateRequest{TypeName: "capi_node_pool", ID: id},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("%s: %s", d.Summary, d.Detail)
		}
	}
	if len(resp.ImportedResources) != 1 {
		t.Fatalf("imported %d resources", len(resp.ImportedResources))
	}
	s := schemaOf(t, NewNodePoolResource())
	raw, err := resp.ImportedResources[0].State.Unmarshal(s.Type().TerraformType(ctx))
	if err != nil {
		t.Fatal(err)
	}
	var m nodePoolResourceModel
	st := tfsdk.State{Schema: s, Raw: raw}
	if d := st.Get(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	return m, resp.ImportedResources[0].Private, raw
}

// liveOverrides replaces the fixture's redacted override values of the
// Cluster's topology entries with what PoolVariables renders.
func liveOverrides(t *testing.T, fake *dynamicfake.FakeDynamicClient) {
	t.Helper()
	gvr := k8sschema.GroupVersionResource{
		Group: "cluster.x-k8s.io", Version: "v1beta2", Resource: "clusters",
	}
	stored, err := fake.Tracker().Get(gvr, "tinkerbell", "talos")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := stored.(*unstructured.Unstructured)
	entries, _, _ := unstructured.NestedSlice(
		u.Object,
		"spec",
		"topology",
		"workers",
		"machineDeployments",
	)
	for _, e := range entries {
		m, _ := e.(map[string]any)
		_ = unstructured.SetNestedSlice(m, []any{
			map[string]any{"name": "imageFactory", "value": map[string]any{
				"extensions": []any{"siderolabs/amd-ucode"},
			}},
			map[string]any{"name": "workerStrategicPatches", "value": []any{"machine: {}\n"}},
		}, "variables", "overrides")
	}
	_ = unstructured.SetNestedSlice(
		u.Object,
		entries,
		"spec",
		"topology",
		"workers",
		"machineDeployments",
	)
	if err := fake.Tracker().Update(gvr, u, "tinkerbell"); err != nil {
		t.Fatal(err)
	}
}

func TestNodePoolImport_TalosFixture(t *testing.T) {
	ctx := context.Background()
	client, _, fake := talosPoolClient(t)
	poolImportClients(t, client)
	liveOverrides(t, fake)
	seedPoolMachine(t, client, amdMachine())
	intel := amdMachine()
	intel.Name, intel.MAC, intel.Variant = "talos-10-1-40-42", "B8:AE:ED:7E:3F:6F", "amd64_intel"
	seedPoolMachine(t, client, intel)

	m, private, _ := importPoolViaServer(t, "tinkerbell/talos/amd64-amd")
	if m.Class.ValueString() != "amd64_amd" {
		t.Errorf("class = %v, want amd64_amd", m.Class)
	}
	// The live class selects tinkerbell.org/variant=amd64_amd.
	if m.Variant.ValueString() != "amd64_amd" {
		t.Errorf("variant = %v, want amd64_amd", m.Variant)
	}
	if m.AllowDiscovered.IsNull() || m.AllowDiscovered.ValueBool() {
		t.Errorf("allow_discovered = %v, want false", m.AllowDiscovered)
	}
	if !m.Timeouts.IsNull() {
		t.Error("timeouts are not null")
	}
	if m.ObjectName.ValueString() != "talos-amd64-amd-abcde" {
		t.Errorf("object_name = %v", m.ObjectName)
	}
	var machines map[string]stackMachineModel
	if d := m.Machines.ElementsAs(ctx, &machines, false); d.HasError() {
		t.Fatal(d)
	}
	if len(machines) != 1 {
		t.Fatalf("machines = %v, want the amd64_amd Hardware alone", machines)
	}
	got := machines["talos-10-1-40-41"]
	if got.MAC.ValueString() != "B8:AE:ED:7E:3F:6E" || got.IP.ValueString() != "10.1.40.41" ||
		got.IPXEBinary.ValueString() != "snp-x86_64.efi" || got.Disk.ValueString() != "/dev/nvme0n1" ||
		got.Arch.ValueString() != "amd64" || got.Variant.ValueString() != "amd64_amd" {
		t.Errorf("machine = %+v", got)
	}
	var bmc stackBMCModel
	if d := got.BMC.As(ctx, &bmc, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	if bmc.Host.ValueString() != "10.0.147.9" || bmc.Port.ValueInt64() != 443 ||
		bmc.Protocol.ValueString() != "redfish" || !bmc.InsecureTLS.ValueBool() ||
		bmc.BootMode.ValueString() != "UEFI" || bmc.Username.ValueString() != "admin" {
		t.Errorf("bmc = %+v", bmc)
	}
	if !bmc.PasswordWO.IsNull() || !bmc.CredentialsVersion.IsNull() {
		t.Error("an import records a password or a credentials_version")
	}
	var talos poolTalosModel
	if d := m.Talos.As(ctx, &talos, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	var patches []string
	_ = talos.ConfigPatches.ElementsAs(ctx, &patches, false)
	var image talosImageModel
	_ = talos.Image.As(ctx, &image, basetypes.ObjectAsOptions{})
	var extensions []string
	_ = image.Extensions.ElementsAs(ctx, &extensions, false)
	if len(patches) != 1 || len(extensions) != 1 || extensions[0] != "siderolabs/amd-ucode" {
		t.Errorf("talos = patches %v, extensions %v", patches, extensions)
	}
	if !strings.Contains(string(private), privateKeyImport) {
		t.Error("the import is not marked for the takeover update")
	}

	m, _, _ = importPoolViaServer(t, "tinkerbell/talos/amd64")
	if m.Class.ValueString() != "amd64" || !m.AllowDiscovered.ValueBool() {
		t.Errorf("amd64: class = %v, allow_discovered = %v; want amd64, true",
			m.Class, m.AllowDiscovered)
	}
}

// claimEntry records manager as an applier of the Cluster's topology entry
// name, as the v6 provider's or a previous configuration's apply left it.
func claimEntry(t *testing.T, fake *dynamicfake.FakeDynamicClient, manager, name string) {
	t.Helper()
	gvr := k8sschema.GroupVersionResource{
		Group: "cluster.x-k8s.io", Version: "v1beta2", Resource: "clusters",
	}
	stored, err := fake.Tracker().Get(gvr, "tinkerbell", "talos")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := stored.(*unstructured.Unstructured)
	fields := `{"f:spec":{"f:topology":{"f:workers":{"f:machineDeployments":{` +
		`"k:{\"name\":\"` + name + `\"}":{".":{},"f:class":{},"f:name":{}}}}}}}`
	u.SetManagedFields(append(u.GetManagedFields(), meta_v1.ManagedFieldsEntry{
		Manager: manager, Operation: meta_v1.ManagedFieldsOperationApply,
		APIVersion: "cluster.x-k8s.io/v1beta2", FieldsType: "FieldsV1",
		FieldsV1: meta_v1.NewFieldsV1(fields),
	}))
	if err := fake.Tracker().Update(gvr, u, "tinkerbell"); err != nil {
		t.Fatal(err)
	}
}

func TestNodePoolImport_ThenUpdateTakesOver(t *testing.T) {
	ctx := context.Background()
	client, _, fake := talosPoolClient(t)
	poolImportClients(t, client)
	liveOverrides(t, fake)
	claimEntry(t, fake, "terraform", "amd64-amd")
	imported, private, raw := importPoolViaServer(t, "tinkerbell/talos/amd64-amd")

	// A plan equal to the imported state applies nothing (timeouts_only.go):
	// the takeover comes with the first change the configuration makes.
	s := schemaOf(t, NewNodePoolResource())
	planned := imported
	planned.Autoscaling = types.ObjectValueMust(autoscalingAttrTypes(), map[string]attr.Value{
		"min": types.Int64Value(1), "max": types.Int64Value(2),
	})
	plannedRaw := modelRaw(t, s, &planned)
	typ := s.Type().TerraformType(ctx)
	dv := func(v tftypes.Value) *tfprotov6.DynamicValue {
		d, err := tfprotov6.NewDynamicValue(typ, v)
		if err != nil {
			t.Fatal(err)
		}
		return &d
	}
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	update := func(prior tftypes.Value, private []byte) *tfprotov6.ApplyResourceChangeResponse {
		resp, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
			TypeName:       "capi_node_pool",
			PriorState:     dv(prior),
			PlannedState:   dv(plannedRaw),
			Config:         dv(plannedRaw),
			PlannedPrivate: private,
		})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	warnings := func(resp *tfprotov6.ApplyResourceChangeResponse) []string {
		var out []string
		for _, d := range resp.Diagnostics {
			if d.Severity == tfprotov6.DiagnosticSeverityError {
				t.Fatalf("%s: %s", d.Summary, d.Detail)
			}
			if d.Summary == "Fields taken over from other field managers" {
				out = append(out, d.Detail)
			}
		}
		return out
	}
	resp := update(raw, private)
	got := warnings(resp)
	if len(got) != 1 || !strings.Contains(got[0], "terraform") {
		t.Fatalf("takeover warnings = %v, want one naming terraform", got)
	}
	stored, err := fake.Tracker().Get(k8sschema.GroupVersionResource{
		Group: "cluster.x-k8s.io", Version: "v1beta2", Resource: "clusters",
	}, "tinkerbell", "talos")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := stored.(*unstructured.Unstructured)
	for _, e := range u.GetManagedFields() {
		if e.Manager == "terraform" &&
			strings.Contains(string(e.FieldsV1.GetRawBytes()), "amd64-amd") {
			t.Error("terraform still owns the entry after the takeover update")
		}
	}

	// The marker is cleared: the next update takes nothing over.
	var next map[string][]byte
	if len(resp.Private) > 0 {
		if err := json.Unmarshal(resp.Private, &next); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := next[privateKeyImport]; ok {
		t.Error("the import marker survives the takeover update")
	}
	again := planned
	again.Autoscaling = types.ObjectValueMust(autoscalingAttrTypes(), map[string]attr.Value{
		"min": types.Int64Value(1), "max": types.Int64Value(3),
	})
	prior := plannedRaw
	plannedRaw = modelRaw(t, s, &again)
	if got := warnings(update(prior, resp.Private)); len(got) != 0 {
		t.Errorf("a second update warns again: %v", got)
	}
}

// A pool imported before capi_cluster created the cluster's token carries a
// reference with no token: its Read keeps the imported state with a warning
// instead of failing the plan that imports it (talos's first v7 plan).
func TestNodePoolRead_ImportedBeforeTheTokenKeepsState(t *testing.T) {
	failingObjectClient(t)
	ctx := context.Background()
	s := schemaOf(t, NewNodePoolResource())
	m := nullNodePoolModel()
	m.ID = types.StringValue("tinkerbell/talos/amd64")
	m.Name = types.StringValue("amd64")
	m.Class = types.StringValue("amd64")
	m.Cluster = clusterRefValue(t, "talos", "tinkerbell", "")
	raw := modelRaw(t, s, &m)
	resp := &resource.ReadResponse{State: tfsdk.State{Schema: s, Raw: raw}}
	NewNodePoolResource().Read(ctx, resource.ReadRequest{
		State: tfsdk.State{Schema: s, Raw: raw},
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("a tokenless reference fails the read: %v", resp.Diagnostics)
	}
	if len(resp.Diagnostics.Warnings()) != 1 {
		t.Errorf("warnings = %v, want one saying the next apply records the token",
			resp.Diagnostics.Warnings())
	}
	if !resp.State.Raw.Equal(raw) {
		t.Error("the read changed the imported state")
	}
}
