// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// talosImportStack is the stack the talos fixture was rendered from, with
// the install Task the live control-plane template names.
func talosImportStack() TinkerbellTalosStack {
	s := talosStack()
	s.InstallTask = "talos-install"
	s.Actions = TinkerbellActions{Repository: "ghcr.io/example/actions", Tag: "v0.4.0"}
	return s
}

// talosControlPlaneMachine is one of the talos control planes.
func talosControlPlaneMachine() StackMachine {
	return StackMachine{
		Name:       "talos-10-1-40-31",
		MAC:        "B8:AE:ED:7E:3F:01",
		IP:         "10.1.40.31",
		IPXEBinary: "snp-x86_64.efi",
		Disk:       "/dev/nvme0n1",
		Arch:       "amd64",
		Variant:    "amd64_intel",
		Role:       "controlplane",
		BMC: &StackBMC{
			Host:        "10.0.147.7",
			Port:        443,
			Protocol:    BMCProtocolRedfish,
			InsecureTLS: true,
			BootMode:    "UEFI",
			Username:    "admin",
		},
	}
}

// talosImportObjects are the talos fixture with the topology variables the
// stack renders (the fixture's are redacted), the install Task the stack
// renders (task, when set, changes it) and one control plane's Hardware and
// BMC Secret.
func talosImportObjects(
	t *testing.T,
	task func(*unstructured.Unstructured),
) []*unstructured.Unstructured {
	t.Helper()
	s := talosImportStack()
	c := StackCluster{Name: "talos", Namespace: "tinkerbell", KubernetesVersion: "v1.37.0"}
	opts, err := s.Options(c, talosLiveCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(opts.Variables))
	for name := range opts.Variables {
		names = append(names, name)
	}
	slices.Sort(names)
	vars := make([]any, 0, len(names))
	for _, name := range names {
		vars = append(vars, map[string]any{"name": name, "value": opts.Variables[name]})
	}
	objs := liveTalosObjects(t)
	for _, o := range objs {
		if o.GetKind() == "Cluster" {
			if err := unstructured.SetNestedSlice(
				o.Object, vars, "spec", "topology", "variables",
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	installTask, err := s.InstallTaskObject(c)
	if err != nil {
		t.Fatal(err)
	}
	if task != nil {
		task(&installTask)
	}
	objs = append(objs, &installTask)
	machine, err := MachineObjects(
		"tinkerbell", "talos", talosControlPlaneMachine(), NetworkSeed{Prefix: 24}, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	for i := range machine {
		objs = append(objs, &machine[i])
	}
	return objs
}

// talosImportLive reads objs as the live talos cluster.
func talosImportLive(
	t *testing.T,
	objs []*unstructured.Unstructured,
) (*LiveCluster, *ObjectClient) {
	t.Helper()
	client, _ := newFakeObjectClient(t, runtimeObjects(objs)...)
	live, err := readLiveCluster(
		context.Background(), client, talosLiveCatalog(t), "tinkerbell", "talos",
	)
	if err != nil {
		t.Fatal(err)
	}
	return live, client
}

func TestTinkerbellTalosInputs_LiveFixture(t *testing.T) {
	live, client := talosImportLive(t, talosImportObjects(t, nil))
	s, machines, err := live.TinkerbellTalosInputs(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	want := talosImportStack()
	if s.Talos.Version != "v1.13.0" {
		t.Errorf("talos version = %q, want v1.13.0", s.Talos.Version)
	}
	if !reflect.DeepEqual(s.Talos.Image, want.Talos.Image) {
		t.Errorf("image = %+v, want %+v", s.Talos.Image, want.Talos.Image)
	}
	if len(s.Talos.ConfigPatches) != 1 {
		t.Errorf("config patches = %v, want 1", s.Talos.ConfigPatches)
	}
	if s.Addresses.Name != "talos-nodes" {
		t.Errorf("ipPool = %q, want talos-nodes", s.Addresses.Name)
	}
	if s.ControlPlane.RolloutStrategy != "RollingUpdate" {
		t.Errorf("rollout = %q, want RollingUpdate", s.ControlPlane.RolloutStrategy)
	}
	if s.ControlPlane.HealthCheck.Remediation.Enabled {
		t.Error("the control plane's remediation reads as enabled; the class disables it")
	}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("stack =\n%+v\nwant\n%+v", s, want)
	}

	wantMachine := talosControlPlaneMachine()
	if len(machines) != 1 || !reflect.DeepEqual(machines[0], wantMachine) {
		t.Errorf("machines = %+v, want [%+v]", machines, wantMachine)
	}

	// Re-rendering the stack equals the live class but for its worker
	// classes (pools own them) and the live selectors naming each worker
	// class where the stack selects "*".
	rec, kinds, err := live.StackRecord(s)
	if err != nil {
		t.Fatal(err)
	}
	wantNames := map[string]string{
		RoleClusterTemplate:      "talos",
		RoleControlPlaneTemplate: "talos-control-plane-8884ddc1",
		RoleControlPlaneMachine:  "talos-control-plane-6ec32ec0",
	}
	if len(rec) != len(wantNames) {
		t.Errorf("recorded = %v, want the cluster's own three templates", rec)
	}
	for role, name := range wantNames {
		if rec[role].Name != name || rec[role].Hash == "" {
			t.Errorf("recorded %s = %+v, want %s with its hash", role, rec[role], name)
		}
	}
	if kinds[KindRoleInfrastructure] != "TinkerbellClusterTemplate" ||
		kinds[KindRoleControlPlane] != "TalosControlPlaneTemplate" {
		t.Errorf("kinds = %v", kinds)
	}
}

// A class whose control-plane template the stack would render otherwise is
// refused, naming the template and the keys.
func TestStackRecord_NamesTheTemplateAndKeys(t *testing.T) {
	objs := talosImportObjects(t, nil)
	for _, o := range objs {
		if o.GetKind() == "TalosControlPlaneTemplate" {
			if err := unstructured.SetNestedField(
				o.Object, "kept", "spec", "template", "spec", "extraKey",
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	live, client := talosImportLive(t, objs)
	s, _, err := live.TinkerbellTalosInputs(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = live.StackRecord(s)
	if err == nil {
		t.Fatal("a template the stack renders otherwise was recorded")
	}
	for _, want := range []string{"TalosControlPlaneTemplate talos-control-plane-8884ddc1", "extraKey"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// A class the stack would render otherwise outside its worker classes is
// refused, naming the class and the keys.
func TestStackRecord_NamesTheClassAndKeys(t *testing.T) {
	objs := talosImportObjects(t, nil)
	for _, o := range objs {
		if o.GetKind() == "ClusterClass" {
			vars, _, _ := unstructured.NestedSlice(o.Object, "spec", "variables")
			vars = append(vars, map[string]any{
				"name": "extra", "required": false,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "string"}},
			})
			if err := unstructured.SetNestedSlice(o.Object, vars, "spec", "variables"); err != nil {
				t.Fatal(err)
			}
		}
	}
	live, client := talosImportLive(t, objs)
	s, _, err := live.TinkerbellTalosInputs(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = live.StackRecord(s)
	if err == nil {
		t.Fatal("a class the stack renders otherwise was recorded")
	}
	for _, want := range []string{"ClusterClass tinkerbell/talos", "variables"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}
