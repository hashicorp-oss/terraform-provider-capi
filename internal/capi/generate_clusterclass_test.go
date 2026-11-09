// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// classOptions is tinkerbell/talos in class mode: the control plane on its
// own template spec, two worker classes, a variable and a patch.
func classOptions() GenerateOptions {
	opts := tinkerbellTalosOptions()
	opts.ControlPlane.Template = nil
	opts.ControlPlane.TemplateSpec = map[string]any{
		"hardwareAffinity": map[string]any{
			"required": []any{
				map[string]any{
					"labelSelector": map[string]any{"matchLabels": map[string]any{"type": "cp"}},
				},
			},
		},
	}
	opts.Class = &ClassSpec{
		ControlPlaneDeletion: map[string]any{"nodeDrainTimeoutSeconds": int64(600)},
		ControlPlaneHealthCheck: map[string]any{
			"checks": map[string]any{"nodeStartupTimeoutSeconds": int64(1800)},
			"remediation": map[string]any{
				"triggerIf": map[string]any{"unhealthyLessThanOrEqualTo": int64(1)},
			},
		},
		Variables: []any{map[string]any{
			"name":     "talosVersion",
			"required": true,
			"schema":   map[string]any{"openAPIV3Schema": map[string]any{"type": "string"}},
		}},
		Patches: []any{map[string]any{
			"name": "talos-version",
			"definitions": []any{map[string]any{
				"selector": map[string]any{
					"apiVersion": "bootstrap.cluster.x-k8s.io/v1alpha3",
					"kind":       "TalosConfigTemplate",
					"matchResources": map[string]any{
						"machineDeploymentClass": map[string]any{"names": []any{"md-0"}},
					},
				},
				"jsonPatches": []any{map[string]any{
					"op":        "replace",
					"path":      "/spec/template/spec/talosVersion",
					"valueFrom": map[string]any{"variable": "talosVersion"},
				}},
			}},
		}},
		Workers: map[string]WorkerClassSpec{
			"md-0": {
				MachineSpec: map[string]any{
					"hardwareAffinity": map[string]any{
						"required": []any{
							map[string]any{
								"labelSelector": map[string]any{
									"matchLabels": map[string]any{"type": "worker"},
								},
							},
						},
					},
				},
				BootstrapSpec: map[string]any{"talosVersion": "v1.13"},
			},
			"gpu": {
				Deletion:    map[string]any{"nodeVolumeDetachTimeoutSeconds": int64(300)},
				HealthCheck: map[string]any{"remediation": map[string]any{"maxInFlight": int64(1)}},
				MachineSpec: map[string]any{
					"hardwareAffinity": map[string]any{
						"required": []any{
							map[string]any{
								"labelSelector": map[string]any{
									"matchLabels": map[string]any{"type": "gpu"},
								},
							},
						},
					},
				},
				BootstrapSpec: map[string]any{"talosVersion": "v1.13"},
				FailureDomain: "rack-a",
				Labels:        map[string]string{"gpu": "true"},
			},
		},
	}
	opts.Variables = map[string]any{"talosVersion": "v1.13"}
	return opts
}

func renderClass(t *testing.T, opts GenerateOptions) *Generated {
	t.Helper()
	gen := generatorFor(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml")
	got, err := gen.Render(context.Background(), &Cluster{Name: "mgmt"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestGenerate_ClusterClass_TinkerbellTalos(t *testing.T) {
	got := renderClass(t, classOptions())
	assertManifestMatchesGolden(t, "clusterclass-tinkerbell-talos", got.Manifest)

	// The same spec names the control-plane template as in direct mode.
	if mt := findObject(
		t,
		got.Manifest,
		"TinkerbellMachineTemplate",
		"acc-control-plane-06d80c2f",
	); mt == nil {
		t.Errorf("control-plane template renamed:\n%s", got.Manifest)
	}
	cluster := findObject(t, got.Manifest, "Cluster", "acc")
	if cluster == nil {
		t.Fatal("no Cluster")
	}
	vars, _, _ := unstructured.NestedSlice(cluster.Object, "spec", "topology", "variables")
	first, _ := vars[0].(map[string]any)
	if len(vars) != 1 || first["name"] != "talosVersion" || first["value"] != "v1.13" {
		t.Errorf("topology variables = %v", vars)
	}
	if _, found, _ := unstructured.NestedFieldNoCopy(
		cluster.Object,
		"spec",
		"topology",
		"workers",
	); found {
		t.Error("node groups are capi_machine_deployment entries: the Cluster carries no workers")
	}
	for _, role := range []string{
		RoleClusterTemplate, RoleControlPlaneTemplate, RoleControlPlaneMachine,
		RoleWorkerMachine("md-0"), RoleWorkerBootstrap("md-0"),
		RoleWorkerMachine("gpu"), RoleWorkerBootstrap("gpu"),
	} {
		if got.Templates[role].Name == "" || got.Templates[role].Hash == "" {
			t.Errorf("template %s not recorded: %+v", role, got.Templates[role])
		}
	}
}

func TestGenerate_ClusterClass_RecordedNameKept(t *testing.T) {
	first := renderClass(t, classOptions())
	opts := classOptions()
	opts.Recorded = map[string]RecordedTemplate{
		RoleClusterTemplate: {Name: "talos", Hash: first.Templates[RoleClusterTemplate].Hash},
	}
	got := renderClass(t, opts)
	if findObject(t, got.Manifest, "TinkerbellClusterTemplate", "talos") == nil {
		t.Fatalf("the recorded name is not used:\n%s", got.Manifest)
	}
	cc := findObject(t, got.Manifest, "ClusterClass", "acc")
	name, _, _ := unstructured.NestedString(
		cc.Object,
		"spec",
		"infrastructure",
		"templateRef",
		"name",
	)
	if name != "talos" {
		t.Errorf("class infrastructure ref = %q, want talos", name)
	}
	if got.Templates[RoleClusterTemplate].Name != "talos" {
		t.Errorf("recorded = %+v", got.Templates[RoleClusterTemplate])
	}
}

func TestGenerate_ClusterClass_RecordedNameReplacedOnSpecChange(t *testing.T) {
	opts := classOptions()
	opts.Recorded = map[string]RecordedTemplate{
		RoleClusterTemplate: {Name: "talos", Hash: "deadbeef"},
	}
	got := renderClass(t, opts)
	if findObject(t, got.Manifest, "TinkerbellClusterTemplate", "talos") != nil {
		t.Error("a changed spec must leave the recorded name")
	}
	if n := got.Templates[RoleClusterTemplate].Name; !strings.HasPrefix(n, "acc-") {
		t.Errorf("new name = %q, want acc-<hash>", n)
	}
}

func TestGenerate_ClusterClass_BootstrapDefaultsToControlPlane(t *testing.T) {
	got := renderClass(t, classOptions())
	name := got.Templates[RoleWorkerBootstrap("md-0")].Name
	tmpl := findObject(t, got.Manifest, "TalosConfigTemplate", name)
	if tmpl == nil {
		t.Fatalf("no TalosConfigTemplate %s", name)
	}
	gen, _, _ := unstructured.NestedString(tmpl.Object, "spec", "template", "spec", "generateType")
	if gen != "worker" {
		t.Errorf("bootstrap defaults not applied: generateType = %q", gen)
	}
}

func TestGenerate_ClusterClass_MissingConfigTemplateKind(t *testing.T) {
	gen := generatorFor(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml")
	opts := classOptions()
	opts.Class.BootstrapProvider = "kubeadm"
	_, err := gen.Render(context.Background(), &Cluster{}, opts)
	if err == nil || !strings.Contains(err.Error(), "set class.bootstrap.provider") {
		t.Fatalf("err = %v, want one naming class.bootstrap.provider", err)
	}
}

func TestGenerate_ClusterClass_RequiresKubernetesVersion(t *testing.T) {
	gen := generatorFor(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml")
	opts := classOptions()
	opts.KubernetesVersion = ""
	if _, err := gen.Render(context.Background(), &Cluster{}, opts); err == nil ||
		!strings.Contains(err.Error(), "kubernetes_version") {
		t.Fatalf("err = %v", err)
	}
}

func TestGenerate_ClusterClass_LegacyCoreFails(t *testing.T) {
	gen := generatorFor(t, "legacy-v1beta1.yaml")
	if _, err := gen.Render(context.Background(), &Cluster{}, classOptions()); err == nil ||
		!strings.Contains(err.Error(), "v1beta2") {
		t.Fatalf("err = %v, want the v1beta2 contract requirement", err)
	}
}

func TestGenerate_ClusterClass_DeletionAndHealthCheck(t *testing.T) {
	got := renderClass(t, classOptions())
	cc := findObject(t, got.Manifest, "ClusterClass", "acc")
	if v, _, _ := unstructured.NestedInt64(
		cc.Object,
		"spec",
		"controlPlane",
		"deletion",
		"nodeDrainTimeoutSeconds",
	); v != 600 {
		t.Errorf("controlPlane.deletion = %v", v)
	}
	if v, _, _ := unstructured.NestedInt64(
		cc.Object,
		"spec",
		"controlPlane",
		"healthCheck",
		"checks",
		"nodeStartupTimeoutSeconds",
	); v != 1800 {
		t.Errorf("controlPlane.healthCheck = %v", v)
	}
	mds, _, _ := unstructured.NestedSlice(cc.Object, "spec", "workers", "machineDeployments")
	for _, item := range mds {
		md, _ := item.(map[string]any)
		if md["class"] != "gpu" {
			continue
		}
		if v, _, _ := unstructured.NestedInt64(
			md,
			"deletion",
			"nodeVolumeDetachTimeoutSeconds",
		); v != 300 {
			t.Errorf("gpu deletion = %v", v)
		}
		if v, _, _ := unstructured.NestedInt64(
			md,
			"healthCheck",
			"remediation",
			"maxInFlight",
		); v != 1 {
			t.Errorf("gpu healthCheck = %v", v)
		}
	}
}
