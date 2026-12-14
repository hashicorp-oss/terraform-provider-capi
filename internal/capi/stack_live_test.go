// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// liveTalosObject is the fixture object of kind and name.
func liveTalosObject(t *testing.T, kind, name string) *unstructured.Unstructured {
	t.Helper()
	for _, o := range liveTalosObjects(t) {
		if o.GetKind() == kind && o.GetName() == name {
			return o
		}
	}
	t.Fatalf("no %s %s in the talos fixture", kind, name)
	return nil
}

func TestStackFromLive_TalosFixture(t *testing.T) {
	cluster := liveTalosObject(t, "Cluster", "talos")
	class := liveTalosObject(t, "ClusterClass", "talos")
	cpMT := liveTalosObject(t, "TinkerbellMachineTemplate", "talos-control-plane-6ec32ec0")
	s, c, err := StackFromLive(cluster, class, cpMT, talosLiveCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	talos, ok := s.(TinkerbellTalosStack)
	if !ok {
		t.Fatalf("stack = %T, want TinkerbellTalosStack", s)
	}
	want := AddressPool{
		APIGroup: "unifi.ipam.cluster.x-k8s.io",
		Kind:     "IPPool",
		Name:     "talos-nodes",
	}
	if talos.Addresses != want {
		t.Errorf("Addresses = %+v, want %+v", talos.Addresses, want)
	}
	if talos.InstallTask != "talos-install" {
		t.Errorf("InstallTask = %q", talos.InstallTask)
	}
	if c.Name != "talos" || c.Namespace != "tinkerbell" || c.KubernetesVersion == "" {
		t.Errorf("cluster = %+v", c)
	}
	if len(c.Network.PodCIDRs) == 0 || len(c.Network.ServiceCIDRs) == 0 {
		t.Errorf("network = %+v", c.Network)
	}
}

func TestStackFromLive_UnknownInfrastructure(t *testing.T) {
	cluster := liveTalosObject(t, "Cluster", "talos")
	class := liveTalosObject(t, "ClusterClass", "talos").DeepCopy()
	if err := unstructured.SetNestedField(
		class.Object, "FooClusterTemplate", "spec", "infrastructure", "templateRef", "kind",
	); err != nil {
		t.Fatal(err)
	}
	cpMT := liveTalosObject(t, "TinkerbellMachineTemplate", "talos-control-plane-6ec32ec0")
	_, _, err := StackFromLive(cluster, class, cpMT, talosLiveCatalog(t))
	if err == nil || !strings.Contains(err.Error(), "FooClusterTemplate") {
		t.Errorf("err = %v, want one naming FooClusterTemplate", err)
	}
}

func TestStackFromLive_Docker(t *testing.T) {
	cluster := liveTalosObject(t, "Cluster", "talos")
	class := liveTalosObject(t, "ClusterClass", "talos").DeepCopy()
	if err := unstructured.SetNestedField(
		class.Object, "DockerClusterTemplate", "spec", "infrastructure", "templateRef", "kind",
	); err != nil {
		t.Fatal(err)
	}
	s, _, err := StackFromLive(cluster, class, nil, talosLiveCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(DockerKubeadmStack); !ok {
		t.Errorf("stack = %T, want DockerKubeadmStack", s)
	}
}

func TestNodeNetwork_RoundTrip(t *testing.T) {
	seed := NetworkSeed{
		Prefix:      24,
		Gateway:     "10.1.40.1",
		Nameservers: []string{"10.1.40.1"},
		Routes:      []Route{{Destination: "10.1.40.10/32", Gateway: "10.1.40.1"}},
	}
	value, err := NodeNetworkAnnotationValue(seed)
	if err != nil {
		t.Fatal(err)
	}
	cluster := &unstructured.Unstructured{Object: map[string]any{}}
	cluster.SetAnnotations(map[string]string{NodeNetworkAnnotation: value})
	got, ok, err := NodeNetworkFromLive(cluster)
	if err != nil || !ok || !reflect.DeepEqual(got, seed) {
		t.Errorf("NodeNetworkFromLive() = %+v, %v, %v; want %+v", got, ok, err, seed)
	}
	if _, ok, err := NodeNetworkFromLive(
		&unstructured.Unstructured{Object: map[string]any{}},
	); ok ||
		err != nil {
		t.Errorf("a cluster without the annotation: ok %v, err %v", ok, err)
	}
}

// A worker class's board selection reads back from its machine template:
// talos's amd64 class also takes discovered boards, amd64_amd does not.
func TestPoolSelectorFromLive_TalosFixture(t *testing.T) {
	for _, tc := range []struct {
		template, variant string
		discovered        bool
	}{
		{"talos-workers-amd64-aa8364a9", "amd64", true},
		{"talos-workers-amd64-amd-c453d3d4", "amd64_amd", false},
	} {
		variant, discovered := PoolSelectorFromLive(
			liveTalosObject(t, "TinkerbellMachineTemplate", tc.template),
		)
		if variant != tc.variant || discovered != tc.discovered {
			t.Errorf("%s: variant %q, discovered %v; want %q, %v",
				tc.template, variant, discovered, tc.variant, tc.discovered)
		}
	}
}

// What WorkerClass renders reads back the same.
func TestPoolSelectorFromLive_RoundTrip(t *testing.T) {
	for _, p := range []PoolSpec{
		{Class: "a", Variant: "rpi5"},
		{Class: "a", Variant: "rpi5", AllowDiscovered: true},
	} {
		w, err := TinkerbellTalosStack{}.WorkerClass(StackCluster{Name: "c", Namespace: "n"}, p)
		if err != nil {
			t.Fatal(err)
		}
		mt := &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{"template": map[string]any{"spec": w.MachineSpec}},
		}}
		variant, discovered := PoolSelectorFromLive(mt)
		if variant != p.Variant || discovered != p.AllowDiscovered {
			t.Errorf("%+v read back as %q, %v", p, variant, discovered)
		}
	}
}

func TestPoolOverridesFromLive_RoundTrip(t *testing.T) {
	want := PoolOverrides{
		TalosImage: &TalosImage{
			Extensions:      []string{"siderolabs/amd-ucode"},
			ExtraKernelArgs: []string{"console=ttyS0"},
			Overlay: &TalosOverlay{
				Name:  "rpi_generic",
				Image: "siderolabs/sbc-raspberrypi",
			},
			Bootloader: "sd-boot",
		},
		ConfigPatches: []string{"machine:\n  sysctls: {}\n"},
	}
	vars, err := TinkerbellTalosStack{}.PoolVariables(want)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]any{}
	for _, v := range vars {
		m, _ := v.(map[string]any)
		name, _ := m["name"].(string)
		byName[name] = m["value"]
	}
	got, err := PoolOverridesFromLive(byName)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read back %+v, want %+v", got, want)
	}
	if got, err := PoolOverridesFromLive(nil); err != nil || got.TalosImage != nil ||
		got.ConfigPatches != nil {
		t.Errorf("no overrides read back as %+v, %v", got, err)
	}
	if _, err := PoolOverridesFromLive(map[string]any{"imageFactory": "redacted"}); err == nil {
		t.Error("an image that is not an object reads back")
	}
}

// A machine reads back from the Hardware MachineObjects renders, except its
// password (write-only) and its username (in the Secret).
func TestStackMachineFromLive_RoundTrip(t *testing.T) {
	redfish := testStackMachine()
	amt := testStackMachine()
	amt.BMC.Protocol, amt.BMC.Port = BMCProtocolIntelAMT, 16993
	bare := testStackMachine()
	bare.BMC = nil
	for _, m := range []StackMachine{redfish, amt, bare} {
		objs, err := MachineObjects("tinkerbell", "talos", m, testSeed(), nil)
		if err != nil {
			t.Fatal(err)
		}
		hw := objectOfKind(t, objs, "Hardware")
		got, secret := StackMachineFromLive(&hw)
		want := m
		if want.BMC != nil {
			b := *want.BMC
			b.Username, b.Password = "", ""
			want.BMC = &b
			if secret != StackBMCSecretName(m.Name) {
				t.Errorf("credentials Secret = %q", secret)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("read back\n%+v (bmc %+v)\nwant\n%+v (bmc %+v)", got, got.BMC, want, want.BMC)
		}
	}
}

// A Hardware as Tinkerbell v0.29's migration stored it on talos (upstream's
// v1alpha2): the machine reads back from spec.bmc itself, the port from the
// provider's options, the boot mode from the platform.
func TestStackMachineFromLive_TinkerbellV029Hardware(t *testing.T) {
	hw := func(selection string, options map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "tinkerbell.org/v1alpha2",
			"kind":       "Hardware",
			"metadata": map[string]any{
				"name":   "talos-10-1-40-32",
				"labels": map[string]any{"tinkerbell.org/role": "controlplane"},
			},
			"spec": map[string]any{
				"agent":    map[string]any{"id": "88:a2:9e:87:76:6c"},
				"instance": map[string]any{"lookupID": "88:a2:9e:87:76:6c"},
				"bmc": map[string]any{
					"host":                 "10.0.160.198",
					"credentialsSecretRef": map[string]any{"name": "talos-10-1-40-32-auth"},
					"tls":                  map[string]any{"verificationDisabled": true},
					"providerSelection": map[string]any{
						"policy":    "Prefer",
						"providers": []any{selection},
					},
					"providerOptions": options,
				},
				"platform": map[string]any{"firmware": "UEFI"},
				"networkInterfaces": map[string]any{"88:a2:9e:87:76:6c": map[string]any{
					"ipam": map[string]any{
						"hostname": "talos-10-1-40-32",
						"ipv4":     map[string]any{"address": "10.1.40.32", "prefix": int64(16)},
					},
					"netboot": map[string]any{"disabled": true},
				}},
				"storageDevices": []any{map[string]any{"name": "/dev/nvme0n1"}},
			},
		}}
	}
	got, secret := StackMachineFromLive(hw("Redfish", map[string]any{
		"redfish": map[string]any{"port": int64(443), "useBasicAuth": true},
	}))
	want := StackMachine{
		Name: "talos-10-1-40-32", MAC: "88:a2:9e:87:76:6c", IP: "10.1.40.32",
		Disk: "/dev/nvme0n1", Role: "controlplane",
		BMC: &StackBMC{
			Host: "10.0.160.198", Port: 443, Protocol: BMCProtocolRedfish,
			InsecureTLS: true, BootMode: "UEFI",
		},
	}
	if !reflect.DeepEqual(got, want) || secret != "talos-10-1-40-32-auth" {
		t.Errorf("read back\n%+v (bmc %+v), %q\nwant\n%+v (bmc %+v)",
			got, got.BMC, secret, want, want.BMC)
	}
	amt, _ := StackMachineFromLive(hw("IntelAMT", map[string]any{
		"intelAMT": map[string]any{"port": int64(16993), "hostScheme": "https"},
		"redfish":  map[string]any{"port": int64(16993), "useBasicAuth": true},
	}))
	if amt.BMC == nil || amt.BMC.Protocol != BMCProtocolIntelAMT || amt.BMC.Port != 16993 {
		t.Errorf("an Intel AMT Hardware reads back as %+v", amt.BMC)
	}
}
