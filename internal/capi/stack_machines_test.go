// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8stesting "k8s.io/client-go/testing"
)

func testStackMachine() StackMachine {
	return StackMachine{
		Name:       "talos-10-1-40-32",
		MAC:        "B8:AE:ED:7E:3F:6E",
		IP:         "10.1.40.32",
		IPXEBinary: "snp-x86_64.efi",
		Disk:       "/dev/nvme0n1",
		Arch:       "amd64",
		Variant:    "amd64-amd",
		Role:       "controlplane",
		BMC: &StackBMC{
			Host:        "10.0.147.7",
			Port:        443,
			Protocol:    "redfish",
			InsecureTLS: true,
			BootMode:    "UEFI",
			Username:    "admin",
			Password:    "secret",
		},
	}
}

func testSeed() NetworkSeed {
	return NetworkSeed{
		Prefix:      24,
		Gateway:     "10.1.40.1",
		Nameservers: []string{"10.1.40.1", "1.1.1.1"},
		Routes:      []Route{{Destination: "10.1.40.10/32", Gateway: "10.1.40.1"}},
	}
}

// objectOfKind returns the one rendered object of kind, failing otherwise.
func objectOfKind(
	t *testing.T,
	objs []unstructured.Unstructured,
	kind string,
) unstructured.Unstructured {
	t.Helper()
	var found []unstructured.Unstructured
	for _, o := range objs {
		if o.GetKind() == kind {
			found = append(found, o)
		}
	}
	if len(found) != 1 {
		t.Fatalf("rendered %d %s objects, want 1", len(found), kind)
	}
	return found[0]
}

func TestMachineObjects_NewHardwareCarriesTheSeed(t *testing.T) {
	objs, err := MachineObjects("tinkerbell", "talos", testStackMachine(), testSeed(), nil)
	if err != nil {
		t.Fatal(err)
	}
	hw := objectOfKind(t, objs, "Hardware")
	if hw.GetAPIVersion() != "tinkerbell.org/v1alpha2" || hw.GetName() != "talos-10-1-40-32" ||
		hw.GetNamespace() != "tinkerbell" {
		t.Fatalf("hardware = %s %s/%s", hw.GetAPIVersion(), hw.GetNamespace(), hw.GetName())
	}
	wantLabels := map[string]string{
		"tinkerbell.org/role":    "controlplane",
		"tinkerbell.org/variant": "amd64-amd",
	}
	if !reflect.DeepEqual(hw.GetLabels(), wantLabels) {
		t.Errorf("labels = %v, want %v", hw.GetLabels(), wantLabels)
	}
	wantAnnotations := map[string]string{
		"cluster.x-k8s.io/cluster-name": "talos",
		"tinkerbell.org/talos-arch":     "amd64",
	}
	if !reflect.DeepEqual(hw.GetAnnotations(), wantAnnotations) {
		t.Errorf("annotations = %v, want %v", hw.GetAnnotations(), wantAnnotations)
	}

	iface, ok, _ := unstructured.NestedMap(
		hw.Object,
		"spec",
		"networkInterfaces",
		"b8:ae:ed:7e:3f:6e",
	)
	if !ok {
		t.Fatalf("no network interface keyed by the lower-case MAC: %v", hw.Object["spec"])
	}
	want := map[string]any{
		"dhcp": map[string]any{"ipv4": map[string]any{"leaseTimeSeconds": int64(86400)}},
		"ipam": map[string]any{
			"hostname": "talos-10-1-40-32",
			"ipv4": map[string]any{
				"address":     "10.1.40.32",
				"prefix":      int64(24),
				"gateway":     "10.1.40.1",
				"nameservers": []any{"10.1.40.1", "1.1.1.1"},
				"classlessStaticRoutes": []any{map[string]any{
					"destinationDescriptor": "10.1.40.10/32",
					"router":                "10.1.40.1",
				}},
			},
		},
		"netboot": map[string]any{"ipxe": map[string]any{"binary": "snp-x86_64.efi"}},
	}
	if !reflect.DeepEqual(iface, want) {
		t.Errorf("interface =\n%v\nwant\n%v", iface, want)
	}

	spec, _, _ := unstructured.NestedMap(hw.Object, "spec")
	if got, _, _ := unstructured.NestedString(spec, "agent", "id"); got != "B8:AE:ED:7E:3F:6E" {
		t.Errorf("agent.id = %q", got)
	}
	for _, old := range []string{"agentID", "auto", "arch"} {
		if _, ok := spec[old]; ok {
			t.Errorf("spec.%s is the fork's earlier v1alpha2 shape", old)
		}
	}
	if got, _, _ := unstructured.NestedString(
		hw.Object,
		"spec",
		"instance",
		"lookupID",
	); got != "B8:AE:ED:7E:3F:6E" {
		t.Errorf("instance.lookupID = %q", got)
	}
	if got, _, _ := unstructured.NestedBool(
		hw.Object, "spec", "workflows", "enrollmentEnabled",
	); !got {
		t.Error("workflows.enrollmentEnabled is not true")
	}
	if got, _, _ := unstructured.NestedSlice(
		hw.Object,
		"spec",
		"storageDevices",
	); !reflect.DeepEqual(
		got,
		[]any{map[string]any{"name": "/dev/nvme0n1"}},
	) {
		t.Errorf("storageDevices = %v", got)
	}
	// Tinkerbell v0.29's v1alpha2 (upstream's types): the connection is
	// spec.bmc itself, the port only the provider's, the credentials Secret
	// in the Hardware's namespace by name, the boot mode the platform's.
	bmc, _, _ := unstructured.NestedMap(hw.Object, "spec", "bmc")
	wantBMC := map[string]any{
		"host":                 "10.0.147.7",
		"tls":                  map[string]any{"verificationDisabled": true},
		"credentialsSecretRef": map[string]any{"name": "talos-10-1-40-32-auth"},
		"providerSelection": map[string]any{
			"policy":    "Prefer",
			"providers": []any{"Redfish"},
		},
		"providerOptions": map[string]any{
			"redfish": map[string]any{"useBasicAuth": true, "port": int64(443)},
		},
	}
	if !reflect.DeepEqual(bmc, wantBMC) {
		t.Errorf("bmc =\n%v\nwant\n%v", bmc, wantBMC)
	}
	if got, _, _ := unstructured.NestedString(
		hw.Object, "spec", "platform", "firmware",
	); got != "UEFI" {
		t.Errorf("platform.firmware = %q", got)
	}

	secret := objectOfKind(t, objs, "Secret")
	if secret.GetName() != "talos-10-1-40-32-auth" || secret.GetNamespace() != "tinkerbell" {
		t.Errorf("secret = %s/%s", secret.GetNamespace(), secret.GetName())
	}
	if secret.Object["type"] != "kubernetes.io/basic-auth" {
		t.Errorf("secret type = %v", secret.Object["type"])
	}
	data, _, _ := unstructured.NestedStringMap(secret.Object, "data")
	if data["username"] != base64.StdEncoding.EncodeToString([]byte("admin")) {
		t.Error("secret data does not carry the username")
	}
	if objs[0].GetKind() != "Secret" {
		t.Error("the Secret is not applied before the Hardware that names it")
	}
}

// B2: the seed is create-only. A Hardware that exists keeps the interfaces it
// carries (talos's boards route to the old VIP), so the apply renders none.
func TestMachineObjects_ExistingHardwareKeepsItsInterfaces(t *testing.T) {
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "tinkerbell.org/v1alpha2",
		"kind":       "Hardware",
		"metadata":   map[string]any{"name": "talos-10-1-40-32", "namespace": "tinkerbell"},
		"spec": map[string]any{"networkInterfaces": map[string]any{
			"b8:ae:ed:7e:3f:6e": map[string]any{"ipam": map[string]any{"ipv4": map[string]any{
				"classlessStaticRoutes": []any{map[string]any{
					"destinationDescriptor": "10.1.1.100/32",
					"router":                "10.1.40.1",
				}},
			}}},
		}},
	}}
	objs, err := MachineObjects("tinkerbell", "talos", testStackMachine(), testSeed(), live)
	if err != nil {
		t.Fatal(err)
	}
	hw := objectOfKind(t, objs, "Hardware")
	spec, _, _ := unstructured.NestedMap(hw.Object, "spec")
	for _, field := range []string{"networkInterfaces", "interfaces"} {
		if _, ok := spec[field]; ok {
			t.Errorf("existing Hardware renders spec.%s", field)
		}
	}
	if spec["bmc"] == nil || spec["agent"] == nil {
		t.Error("existing Hardware lost the rest of its spec")
	}
}

func TestMachineObjects_IntelAMT(t *testing.T) {
	m := testStackMachine()
	m.BMC.Protocol = "intel_amt"
	m.BMC.Port = 16993
	objs, err := MachineObjects("tinkerbell", "talos", m, testSeed(), nil)
	if err != nil {
		t.Fatal(err)
	}
	hw := objectOfKind(t, objs, "Hardware")
	opts, _, _ := unstructured.NestedMap(hw.Object, "spec", "bmc", "providerOptions")
	// v6's hardware.tf merged the node's provider_options over the Redfish
	// defaults key by key, so the live AMT Hardware keeps the redfish block.
	want := map[string]any{
		"intelAMT": map[string]any{"port": int64(16993), "hostScheme": "https"},
		"redfish":  map[string]any{"useBasicAuth": true, "port": int64(16993)},
	}
	if !reflect.DeepEqual(opts, want) {
		t.Errorf("providerOptions =\n%v\nwant\n%v", opts, want)
	}
	sel, _, _ := unstructured.NestedMap(hw.Object, "spec", "bmc", "providerSelection")
	if !reflect.DeepEqual(sel, map[string]any{"policy": "Prefer", "providers": []any{"IntelAMT"}}) {
		t.Errorf("providerSelection = %v, want IntelAMT preferred", sel)
	}
}

// A write-only password not sent this apply renders no password key, so the
// apply leaves the live one in place instead of blanking it.
func TestMachineObjects_NoPasswordNoSecretData(t *testing.T) {
	m := testStackMachine()
	m.BMC.Password = ""
	objs, err := MachineObjects("tinkerbell", "talos", m, testSeed(), nil)
	if err != nil {
		t.Fatal(err)
	}
	data, _, _ := unstructured.NestedStringMap(objectOfKind(t, objs, "Secret").Object, "data")
	if _, ok := data["password"]; ok {
		t.Error("secret renders a password key with no password")
	}
	if data["username"] == "" {
		t.Error("secret lost its username")
	}
}

func TestMachineObjects_NoBMCNoSecret(t *testing.T) {
	m := testStackMachine()
	m.BMC = nil
	objs, err := MachineObjects("tinkerbell", "talos", m, testSeed(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 1 || objs[0].GetKind() != "Hardware" {
		t.Fatalf("rendered %d objects, want the Hardware alone", len(objs))
	}
	if _, ok, _ := unstructured.NestedMap(objs[0].Object, "spec", "bmc"); ok {
		t.Error("a machine without a BMC renders spec.bmc")
	}
}

func TestMachineObjects_RefusesAnUnknownProtocol(t *testing.T) {
	m := testStackMachine()
	m.BMC.Protocol = "ipmi"
	if _, err := MachineObjects("tinkerbell", "talos", m, testSeed(), nil); err == nil {
		t.Error("an unknown BMC protocol renders")
	}
}

// The Secret the machine's own manager applies never carries the password:
// a server-side apply deletes a field its manager stops sending, so the
// next apply without a password (write-only, sent once) would remove it.
func TestMachineObjects_PasswordNeverInTheMachineApply(t *testing.T) {
	objs, err := MachineObjects("tinkerbell", "talos", testStackMachine(), testSeed(), nil)
	if err != nil {
		t.Fatal(err)
	}
	data, _, _ := unstructured.NestedStringMap(objectOfKind(t, objs, "Secret").Object, "data")
	if _, ok := data["password"]; ok {
		t.Error("the machine's Secret carries the password")
	}
}

func TestApplyCredentials_PasswordUnderItsOwnManager(t *testing.T) {
	ctx := context.Background()
	client, fake := newFakeObjectClient(t)
	pool := client.WithFieldManager("terraform-provider-capi/node-pool/workers")
	m := testStackMachine()
	objs, err := MachineObjects("tinkerbell", "talos", m, testSeed(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range objs {
		if _, err := pool.Apply(ctx, &objs[i], false); err != nil {
			t.Fatal(err)
		}
	}
	fake.ClearActions()
	if err := ApplyCredentials(ctx, pool, "tinkerbell", []StackMachine{m}); err != nil {
		t.Fatal(err)
	}
	var managers []string
	var body map[string]any
	for _, a := range fake.Actions() {
		if p, ok := a.(k8stesting.PatchActionImpl); ok {
			managers = append(managers, p.PatchOptions.FieldManager)
			if err := json.Unmarshal(p.GetPatch(), &body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(managers) != 1 ||
		managers[0] != "terraform-provider-capi/node-pool/workers/credentials" {
		t.Fatalf("credential applies by %v, want one by the pool's /credentials manager", managers)
	}
	data, _, _ := unstructured.NestedStringMap(body, "data")
	if data["password"] != base64.StdEncoding.EncodeToString([]byte("secret")) || len(data) != 1 {
		t.Errorf("credential apply data = %v, want the password alone", data)
	}

	// No password to send: nothing is applied.
	fake.ClearActions()
	m.BMC.Password = ""
	if err := ApplyCredentials(ctx, pool, "tinkerbell", []StackMachine{m}); err != nil {
		t.Fatal(err)
	}
	if n := len(fake.Actions()); n != 0 {
		t.Errorf("%d actions with no password to send", n)
	}
}

// Legacy (BIOS) firmware is upstream's BIOS; a verified certificate is no
// tls block (unset follows Rufio's --rufio-verify-bmc-tls).
func TestMachineObjects_BIOSAndVerifiedTLS(t *testing.T) {
	m := testStackMachine()
	m.BMC.BootMode, m.BMC.InsecureTLS = "Legacy", false
	objs, err := MachineObjects("tinkerbell", "talos", m, testSeed(), nil)
	if err != nil {
		t.Fatal(err)
	}
	hw := objectOfKind(t, objs, "Hardware")
	if got, _, _ := unstructured.NestedString(
		hw.Object, "spec", "platform", "firmware",
	); got != "BIOS" {
		t.Errorf("platform.firmware = %q, want BIOS", got)
	}
	if _, ok, _ := unstructured.NestedMap(hw.Object, "spec", "bmc", "tls"); ok {
		t.Error("a verified certificate renders a tls block")
	}
}

func TestMachineObjects_RefusesAnUnknownBootMode(t *testing.T) {
	m := testStackMachine()
	m.BMC.BootMode = "efi"
	if _, err := MachineObjects("tinkerbell", "talos", m, testSeed(), nil); err == nil {
		t.Error("an unknown boot mode renders")
	}
}
