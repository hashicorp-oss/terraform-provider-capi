// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

func TestHardwareObjectsAndReadback(t *testing.T) {
	m := capi.InventoryMachine{
		Hostname:    "cp-1",
		IP:          "10.0.80.11",
		Netmask:     "255.255.255.0",
		Gateway:     "10.0.80.1",
		MAC:         "aa:bb:cc:dd:ee:01",
		Nameservers: []string{"10.0.80.1"},
		VLANID:      "80",
		Disk:        "/dev/nvme0n1",
		BMC: &capi.InventoryBMC{
			Address:  "10.0.80.101:16992",
			Username: "admin",
			Password: "secret",
		},
		Labels: map[string]string{"type": "cp"},
	}
	objs, err := capi.HardwareObjects("capi", "prod", m, capi.NetbootAllowed())
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 3 || objs[0].GetKind() != "Secret" ||
		objs[1].GetKind() != capi.RufioMachineKind ||
		objs[2].GetKind() != capi.HardwareKind {
		t.Fatalf("objects = %d", len(objs))
	}
	if objs[0].GetName() != capi.BMCSecretName("cp-1") || objs[0].GetNamespace() != "capi" {
		t.Errorf("secret = %s/%s", objs[0].GetNamespace(), objs[0].GetName())
	}
	hw := objs[2]
	if hw.GetLabels()[clusterNameLabel] != "prod" || hw.GetLabels()["type"] != "cp" {
		t.Errorf("hardware labels = %v", hw.GetLabels())
	}
	f := readHardware(&hw)
	if f.Cluster != "prod" || f.MAC != m.MAC || f.IP != m.IP || f.Netmask != m.Netmask ||
		f.Gateway != m.Gateway ||
		f.VLANID != "80" ||
		f.Disk != m.Disk {
		t.Errorf("facts = %+v", f)
	}
	if strings.Join(f.Nameservers, ",") != "10.0.80.1" || f.Labels["type"] != "cp" ||
		f.Labels[clusterNameLabel] != "" {
		t.Errorf("facts = %+v", f)
	}
	if f.Owner != "" || f.Provisioned || !f.AllowPXE || f.Adopted {
		t.Errorf("fresh hardware = %+v", f)
	}

	// Adopted: provisioned and off PXE.
	objs, _ = capi.HardwareObjects("capi", "prod", m, capi.NetbootAdopted())
	f = readHardware(&objs[2])
	if !f.Provisioned || f.AllowPXE || !f.Adopted {
		t.Errorf("adopted = %+v", f)
	}

	// Provisioned by CAPT: the marker is left out and allowPXE rendered as
	// the live Hardware carries it, so the atomic interface list CAPT took
	// over is applied unchanged.
	off := false
	for live, want := range map[*bool]any{nil: nil, &off: false} {
		objs, _ = capi.HardwareObjects("capi", "prod", m, capi.NetbootProvisioned(live))
		if _, ok := objs[2].GetAnnotations()[capi.HardwareProvisionedAnnotation]; ok {
			t.Errorf("provisioned hardware carries the marker: %v", objs[2].GetAnnotations())
		}
		netboot := netbootOf(t, &objs[2])
		if got, ok := netboot["allowPXE"]; ok != (want != nil) || got != want ||
			netboot["allowWorkflow"] != true {
			t.Errorf("provisioned netboot = %v, want allowPXE %v as live", netboot, want)
		}
	}

	// Claimed by CAPT: the owner labels are status, not user labels.
	claimed := objs[2].DeepCopy()
	labels := claimed.GetLabels()
	labels[capi.HardwareOwnerNameLabel] = "prod-workers-abc"
	labels[capi.HardwareOwnerNamespaceLabel] = "capi"
	claimed.SetLabels(labels)
	f = readHardware(claimed)
	if f.Owner != "prod-workers-abc" || f.OwnerNamespace != "capi" || len(f.Labels) != 1 {
		t.Errorf("claimed = %+v", f)
	}

	// No BMC: two objects fewer; a missing hostname is an error.
	m.BMC = nil
	objs, _ = capi.HardwareObjects("", "", m, capi.NetbootAllowed())
	if len(objs) != 1 || objs[0].GetNamespace() != "default" ||
		objs[0].GetLabels()[clusterNameLabel] != "" {
		t.Errorf("no bmc = %v", objs)
	}
	if _, err := capi.HardwareObjects(
		"capi",
		"prod",
		capi.InventoryMachine{},
		capi.NetbootAllowed(),
	); err == nil {
		t.Error("hostname is required")
	}
	if !addressesMatch("https://10.0.80.101:16992/", "10.0.80.101:16992") ||
		addressesMatch("10.0.80.101", "10.0.80.101:443") {
		t.Error("addressesMatch")
	}
}

func TestReadHardware_Legacy(t *testing.T) {
	hw := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": capi.HardwareAPIVersion,
		"kind":       capi.HardwareKind,
		"metadata":   map[string]any{"name": "x", "namespace": "capi"},
		"spec": map[string]any{
			"interfaces": []any{map[string]any{"dhcp": map[string]any{"mac": "aa"}}},
		},
	}}
	f := readHardware(hw)
	if f.MAC != "aa" || !f.AllowPXE || f.Disk != "" || len(f.Labels) != 0 {
		t.Errorf("sparse hardware = %+v", f)
	}
}

var (
	gvkTinkHardware = gvkFor(capi.HardwareAPIVersion, capi.HardwareKind)
	gvkRufioMachine = gvkFor(capi.RufioMachineAPIVersion, capi.RufioMachineKind)
)

// stubHardwareClient serves capi_hardware's connections from client.
func stubHardwareClient(t *testing.T, client *capi.ObjectClient) {
	t.Helper()
	prevResource, prevImport := hardwareResourceClient, hardwareImportClient
	hardwareResourceClient = func(context.Context, types.Object) (*capi.ObjectClient, func(), diag.Diagnostics) {
		return client, func() {}, nil
	}
	hardwareImportClient = func(context.Context, connectionModel, string) (*capi.ObjectClient, func(), diag.Diagnostics) {
		return client, func() {}, nil
	}
	t.Cleanup(func() { hardwareResourceClient, hardwareImportClient = prevResource, prevImport })
}

// netbootOf returns a Hardware's first interface's netboot block.
func netbootOf(t *testing.T, hw *unstructured.Unstructured) map[string]any {
	t.Helper()
	ifaces, _, _ := unstructured.NestedSlice(hw.Object, "spec", "interfaces")
	if len(ifaces) == 0 {
		t.Fatal("hardware has no interfaces")
	}
	iface, ok := ifaces[0].(map[string]any)
	if !ok {
		t.Fatalf("interface = %T", ifaces[0])
	}
	netboot, _, _ := unstructured.NestedMap(iface, "netboot")
	return netboot
}

func hardwareSchema(t *testing.T) resource.SchemaResponse {
	t.Helper()
	resp := resource.SchemaResponse{}
	NewHardwareResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return resp
}

// plannedHardware is a capi_hardware without a BMC as planned: labels set,
// adopted false (the default), the computed attributes unknown.
func plannedHardware(t *testing.T, labels map[string]string) hardwareResourceModel {
	t.Helper()
	ctx := context.Background()
	network, d := types.ObjectValueFrom(ctx, networkAttrTypes(), networkModel{
		IPAddress:   types.StringValue("10.0.80.11"),
		Netmask:     types.StringNull(),
		Gateway:     types.StringNull(),
		MACAddress:  types.StringValue("aa:bb:cc:dd:ee:01"),
		Nameservers: types.ListNull(types.StringType),
		VLANID:      types.StringNull(),
	})
	if d.HasError() {
		t.Fatal(d)
	}
	lv, d := types.MapValueFrom(ctx, types.StringType, labels)
	if d.HasError() {
		t.Fatal(d)
	}
	return hardwareResourceModel{
		ID:            types.StringUnknown(),
		Name:          types.StringValue("w1"),
		Namespace:     types.StringValue("capi"),
		Cluster:       clusterRefValue(t, "prod", "capi", nullConnection()),
		Network:       network,
		Disk:          types.ObjectNull(diskAttrTypes()),
		BMC:           types.ObjectNull(bmcAttrTypes()),
		Labels:        lv,
		Adopted:       types.BoolValue(false),
		Force:         types.BoolValue(false),
		Manifest:      types.StringUnknown(),
		Status:        types.ObjectUnknown(hardwareStatusAttrTypes()),
		LastOperation: types.ObjectUnknown(lastOperationAttrTypes()),
		Timeouts:      timeoutsNullValue(),
	}
}

func hardwareRaw(t *testing.T, s resource.SchemaResponse, m *hardwareResourceModel) tftypes.Value {
	t.Helper()
	ctx := context.Background()
	st := tfsdk.State{
		Schema: s.Schema,
		Raw:    tftypes.NewValue(s.Schema.Type().TerraformType(ctx), nil),
	}
	if d := st.Set(ctx, m); d.HasError() {
		t.Fatal(d)
	}
	return st.Raw
}

// provisionByCAPT marks the live Hardware the way CAPT does once its
// workflow ran: the provisioned annotation and allowPXE false, through an
// update of its own.
func provisionByCAPT(t *testing.T, client *capi.ObjectClient, fake *dynamicfake.FakeDynamicClient) {
	t.Helper()
	live, err := client.Get(context.Background(), gvkTinkHardware, "capi", "w1")
	if err != nil {
		t.Fatal(err)
	}
	live.SetAnnotations(map[string]string{capi.HardwareProvisionedAnnotation: "true"})
	ifaces, _, _ := unstructured.NestedSlice(live.Object, "spec", "interfaces")
	iface, _ := ifaces[0].(map[string]any)
	if err := unstructured.SetNestedField(iface, false, "netboot", "allowPXE"); err != nil {
		t.Fatal(err)
	}
	ifaces[0] = iface
	if err := unstructured.SetNestedSlice(live.Object, ifaces, "spec", "interfaces"); err != nil {
		t.Fatal(err)
	}
	gvr := gvkTinkHardware.GroupVersion().WithResource("hardwares")
	if err := fake.Tracker().Update(gvr, live, "capi"); err != nil {
		t.Fatal(err)
	}
}

func hardwareStatus(t *testing.T, m *hardwareResourceModel) hardwareStatusModel {
	t.Helper()
	var st hardwareStatusModel
	if d := m.Status.As(context.Background(), &st, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	return st
}

// Once CAPT has provisioned a Hardware, Read reports it in status and
// leaves the configured `adopted` alone, so nothing is planned; an update
// that changes a label renders allowPXE as CAPT left it and no marker, so it
// neither conflicts with CAPT nor puts the node back on PXE.
func TestHardwareResource_CAPTProvisionedIsStatusNotAdopted(t *testing.T) {
	ctx := context.Background()
	client, fake := mergingObjectClient(t, gvkTinkHardware, gvkRufioMachine, capi.SecretGVK)
	stubHardwareClient(t, client)
	s := hardwareSchema(t)

	planned := plannedHardware(t, map[string]string{"type": "cp"})
	createResp := &resource.CreateResponse{State: tfsdk.State{
		Schema: s.Schema,
		Raw:    tftypes.NewValue(s.Schema.Type().TerraformType(ctx), nil),
	}}
	NewHardwareResource().Create(ctx, resource.CreateRequest{
		Plan: tfsdk.Plan{Schema: s.Schema, Raw: hardwareRaw(t, s, &planned)},
	}, createResp)
	if createResp.Diagnostics.HasError() {
		t.Fatal(createResp.Diagnostics)
	}
	var prior hardwareResourceModel
	if d := createResp.State.Get(ctx, &prior); d.HasError() {
		t.Fatal(d)
	}
	if st := hardwareStatus(t, &prior); st.Provisioned.ValueBool() || !st.AllowPXE.ValueBool() {
		t.Errorf("fresh status = %+v", st)
	}

	provisionByCAPT(t, client, fake)

	readResp := &resource.ReadResponse{
		State: tfsdk.State{Schema: s.Schema, Raw: hardwareRaw(t, s, &prior)},
	}
	NewHardwareResource().Read(ctx, resource.ReadRequest{
		State: tfsdk.State{Schema: s.Schema, Raw: hardwareRaw(t, s, &prior)},
	}, readResp)
	if readResp.Diagnostics.HasError() {
		t.Fatal(readResp.Diagnostics)
	}
	var read hardwareResourceModel
	if d := readResp.State.Get(ctx, &read); d.HasError() {
		t.Fatal(d)
	}
	if read.Adopted.ValueBool() {
		t.Error("read set adopted = true: CAPT provisioning is status, not configuration")
	}
	if st := hardwareStatus(t, &read); !st.Provisioned.ValueBool() || st.AllowPXE.ValueBool() {
		t.Errorf("read status = %+v, want provisioned and off PXE", st)
	}
	if !read.Labels.Equal(prior.Labels) {
		t.Errorf("read labels = %v, want %v", read.Labels, prior.Labels)
	}

	// A label change: the apply renders netboot as CAPT left it, no marker.
	updated := plannedHardware(t, map[string]string{"type": "worker"})
	updated.ID = prior.ID
	updated.Status = read.Status
	before := len(appliesOf(fake))
	updatedRaw := hardwareRaw(t, s, &updated)
	updateResp := &resource.UpdateResponse{State: tfsdk.State{Schema: s.Schema, Raw: updatedRaw}}
	NewHardwareResource().Update(ctx, resource.UpdateRequest{
		Plan:  tfsdk.Plan{Schema: s.Schema, Raw: updatedRaw},
		State: tfsdk.State{Schema: s.Schema, Raw: hardwareRaw(t, s, &read)},
	}, updateResp)
	if updateResp.Diagnostics.HasError() {
		t.Fatal(updateResp.Diagnostics)
	}
	applies := appliesOf(fake)[before:]
	if len(applies) != 1 {
		t.Fatalf("update applied %d objects, want the Hardware", len(applies))
	}
	var applied unstructured.Unstructured
	if err := json.Unmarshal(applies[0].GetPatch(), &applied.Object); err != nil {
		t.Fatal(err)
	}
	if _, ok := applied.GetAnnotations()[capi.HardwareProvisionedAnnotation]; ok {
		t.Errorf("update applied the provisioned marker: %v", applied.GetAnnotations())
	}
	netboot := netbootOf(t, &applied)
	if v, ok := netboot["allowPXE"]; !ok || v != false {
		t.Errorf("update applied allowPXE = %v (%v), want CAPT's false", v, ok)
	}
	live, err := client.Get(ctx, gvkTinkHardware, "capi", "w1")
	if err != nil {
		t.Fatal(err)
	}
	f := readHardware(live)
	if !f.Provisioned || f.AllowPXE || f.Labels["type"] != "worker" {
		t.Errorf("live after update = %+v, want provisioned, off PXE, relabelled", f)
	}
	var after hardwareResourceModel
	if d := updateResp.State.Get(ctx, &after); d.HasError() {
		t.Fatal(d)
	}
	if after.Adopted.ValueBool() {
		t.Error("update stored adopted = true")
	}
	if st := hardwareStatus(t, &after); !st.Provisioned.ValueBool() || st.AllowPXE.ValueBool() {
		t.Errorf("status after update = %+v", st)
	}
}

// An import has no configured intent: it records a provisioned, off-PXE
// Hardware as adopted, so the canonical configuration plans no change.
func TestHardwareResource_ImportRecordsAdopted(t *testing.T) {
	ctx := context.Background()
	t.Setenv("KUBE_CONFIG_PATH", importKubeconfig)
	client, fake := mergingObjectClient(t, gvkTinkHardware, gvkRufioMachine, capi.SecretGVK)
	stubHardwareClient(t, client)
	objs, err := capi.HardwareObjects("capi", "prod", capi.InventoryMachine{
		Hostname: "w1",
		MAC:      "aa:bb:cc:dd:ee:01",
	}, capi.NetbootAllowed())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Apply(ctx, &objs[0], false); err != nil {
		t.Fatal(err)
	}
	provisionByCAPT(t, client, fake)

	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.ImportResourceState(ctx, &tfprotov6.ImportResourceStateRequest{
		TypeName: "capi_hardware",
		ID:       "capi/w1",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("import: %s: %s", d.Summary, d.Detail)
		}
	}
	if len(resp.ImportedResources) != 1 {
		t.Fatalf("imported = %+v", resp.ImportedResources)
	}
	s := hardwareSchema(t)
	state, err := resp.ImportedResources[0].State.Unmarshal(s.Schema.Type().TerraformType(ctx))
	if err != nil {
		t.Fatal(err)
	}
	var attrs map[string]tftypes.Value
	if err := state.As(&attrs); err != nil {
		t.Fatal(err)
	}
	var adopted bool
	if err := attrs["adopted"].As(&adopted); err != nil || !adopted {
		t.Errorf("imported adopted = %v (%v), want true", attrs["adopted"], err)
	}
}
