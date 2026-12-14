// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func installTaskStack() TinkerbellTalosStack {
	s := talosStack()
	s.Actions = TinkerbellActions{Repository: "ghcr.io/example/actions", Tag: "v1.2.3"}
	return s
}

func taskAction(t *testing.T, task unstructured.Unstructured, name string) map[string]any {
	t.Helper()
	actions, _, _ := unstructured.NestedSlice(task.Object, "spec", "actions")
	for _, a := range actions {
		if action, _ := a.(map[string]any); action["name"] == name {
			return action
		}
	}
	t.Fatalf("Task has no action %q", name)
	return nil
}

func TestInstallTask_FillsEveryVariable(t *testing.T) {
	c := StackCluster{Name: "talos", Namespace: "tinkerbell"}
	task, err := installTaskStack().InstallTaskObject(c)
	if err != nil {
		t.Fatal(err)
	}
	if task.GetName() != "talos-install" || task.GetNamespace() != "tinkerbell" {
		t.Errorf(
			"Task is %s/%s, want tinkerbell/talos-install",
			task.GetNamespace(),
			task.GetName(),
		)
	}
	if task.GetKind() != "Task" || task.GetAPIVersion() != "tinkerbell.org/v1alpha2" {
		t.Errorf("rendered %s %s", task.GetAPIVersion(), task.GetKind())
	}
	if img := taskAction(t, task, "set-kernel-arguments")["image"]; img != "ghcr.io/example/actions/taloscmdline:v1.2.3" {
		t.Errorf("set-kernel-arguments image = %v", img)
	}
	if img := taskAction(t, task, "write-network-configuration")["image"]; img != "ghcr.io/example/actions/talosmeta:v1.2.3" {
		t.Errorf("write-network-configuration image = %v", img)
	}
	args, _, _ := unstructured.NestedString(
		taskAction(t, task, "set-kernel-arguments"),
		"env",
		"KERNEL_ARGS",
	)
	want := "talos.config={{ .metadata_url }}/nocloud/{{ .hardware.spec.instance.lookupID }}/user-data"
	if !strings.Contains(args, want) {
		t.Errorf("KERNEL_ARGS = %q, want it to contain %q", args, want)
	}
	raw, err := json.Marshal(task.Object)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "${") {
		t.Errorf("a template variable is left: %s", raw)
	}

	named := installTaskStack()
	named.InstallTask = "talos-install-v2"
	task, err = named.InstallTaskObject(c)
	if err != nil || task.GetName() != "talos-install-v2" {
		t.Errorf("InstallTask names the Task: %v %v", task.GetName(), err)
	}
}

// The reboot action is the one talos runs: an operator edited it by hand and
// the owner adopted it into the stack on 2026-12-13.
func TestInstallTask_MatchesLiveTalos(t *testing.T) {
	task, err := installTaskStack().InstallTaskObject(StackCluster{Name: "talos", Namespace: "tinkerbell"})
	if err != nil {
		t.Fatal(err)
	}
	reboot := taskAction(t, task, "reboot")
	const waitdaemon = "ghcr.io/jacobweinstock/waitdaemon:0.4.3"
	image, _, _ := unstructured.NestedString(reboot, "env", "IMAGE")
	timeout, _, _ := unstructured.NestedInt64(reboot, "timeoutSeconds")
	retries, _, _ := unstructured.NestedInt64(reboot, "retries")
	if reboot["image"] != waitdaemon || image != waitdaemon || timeout != 300 || retries != 3 {
		t.Errorf("reboot = image %v, env.IMAGE %v, timeout %d, retries %d; want %s, %s, 300, 3",
			reboot["image"], image, timeout, retries, waitdaemon, waitdaemon)
	}
}

func TestInstallTask_RefusesAnUnknownVariable(t *testing.T) {
	_, err := renderInstallTask(
		[]byte("metadata:\n  name: ${other}\n"),
		map[string]string{"name": "x"},
	)
	if err == nil || !strings.Contains(err.Error(), "other") {
		t.Errorf("err = %v, want one naming the unknown variable", err)
	}
}

func TestInstallTask_NeedsTheActions(t *testing.T) {
	s := talosStack()
	if _, err := s.InstallTaskObject(
		StackCluster{Name: "talos", Namespace: "tinkerbell"},
	); err == nil ||
		!strings.Contains(err.Error(), "actions") {
		t.Errorf("err = %v, want one naming the actions", err)
	}
}

// The Task renders exactly as talos stores it since Tinkerbell v0.29.0's
// migration rewrote its template paths (instance.userData,
// platform.arch): an apply that sent the earlier paths would put them back,
// and the strict CRDs leave them reading nothing.
func TestInstallTask_MatchesTheMigratedLiveTask(t *testing.T) {
	raw, err := os.ReadFile("testdata/live/talos/install-task.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var live map[string]any
	if err := yaml.Unmarshal(raw, &live); err != nil {
		t.Fatal(err)
	}
	s := talosStack()
	s.InstallTask = "talos-install"
	s.Actions = TinkerbellActions{
		Repository: "ghcr.io/sidero-community/actions",
		Tag:        "cc07c6e48b97d1fe4b3ae106875df4046d10d10f",
	}
	task, err := s.InstallTaskObject(StackCluster{Name: "talos", Namespace: "tinkerbell"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(task.Object["spec"])
	want, _ := json.Marshal(live["spec"])
	if string(got) != string(want) {
		t.Errorf("rendered Task spec differs from the live one:\n got %s\nwant %s", got, want)
	}
	if strings.Contains(string(got), `"userdata"`) ||
		strings.Contains(string(got), `"spec" "arch"`) {
		t.Error("the Task reads the fork's earlier v1alpha2 paths")
	}
}
