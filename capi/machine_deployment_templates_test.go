// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func talosNodeGroup() nodeGroupInputs {
	in := directInputs("v1beta2")
	in.Cluster, in.Name = "talos", "general"
	in.Infrastructure, in.Bootstrap = nil, nil
	return in
}

func TestMachineDeployment_RenderTemplates_Talos(t *testing.T) {
	catalog := fixtureCatalog(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml")
	in := talosNodeGroup()
	infra, boot, used, err := nodeGroupTemplates(catalog, &in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if infra.GetKind() != "TinkerbellMachineTemplate" ||
		!strings.HasPrefix(infra.GetName(), "talos-general-") {
		t.Errorf("machine template = %s %s", infra.GetKind(), infra.GetName())
	}
	if boot.GetKind() != "TalosConfigTemplate" ||
		!strings.HasPrefix(boot.GetName(), "talos-general-") {
		t.Errorf("bootstrap template = %s %s", boot.GetKind(), boot.GetName())
	}
	gen, _, _ := unstructured.NestedString(boot.Object, "spec", "template", "spec", "generateType")
	tv, _, _ := unstructured.NestedString(boot.Object, "spec", "template", "spec", "talosVersion")
	if gen != "worker" || tv != "v1.13" {
		t.Errorf("bootstrap spec: generateType %q talosVersion %q", gen, tv)
	}
	md := renderMachineDeployment(in)
	name, _, _ := unstructured.NestedString(
		md.Object,
		"spec",
		"template",
		"spec",
		"infrastructureRef",
		"name",
	)
	cfg, _, _ := unstructured.NestedString(
		md.Object,
		"spec",
		"template",
		"spec",
		"bootstrap",
		"configRef",
		"name",
	)
	if name != infra.GetName() || cfg != boot.GetName() {
		t.Errorf(
			"MachineDeployment refs %s/%s, want %s/%s",
			name,
			cfg,
			infra.GetName(),
			boot.GetName(),
		)
	}
	if used["machine"].Name != infra.GetName() || used["bootstrap"].Kind != "TalosConfigTemplate" {
		t.Errorf("recorded = %+v", used)
	}
}

func TestMachineDeployment_SpecChangeRetiresOldTemplate(t *testing.T) {
	catalog := fixtureCatalog(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml")
	in := talosNodeGroup()
	_, _, first, err := nodeGroupTemplates(catalog, &in, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := &templateRecord{}
	rec.apply(first)

	in = talosNodeGroup()
	in.InfrastructureSpec = map[string]any{"bootOptions": map[string]any{"bootMode": "isoboot"}}
	infra, _, second, err := nodeGroupTemplates(catalog, &in, rec.Current)
	if err != nil {
		t.Fatal(err)
	}
	if infra.GetName() == first["machine"].Name {
		t.Fatal("a changed spec must get a new template")
	}
	if second["bootstrap"].Name != first["bootstrap"].Name {
		t.Error("an unchanged bootstrap spec keeps its template")
	}
	rec.apply(second)
	if len(rec.Retired) != 1 || rec.Retired[0].Name != first["machine"].Name {
		t.Errorf("retired = %+v", rec.Retired)
	}
}

func TestUpgradeMachineDeployment_V1TemplateRefused(t *testing.T) {
	_, err := upgradeNodeGroupV1JSON(
		[]byte(`{"name":"general","template":{"infrastructure":{"name":"x"}}}`),
	)
	if err == nil || !strings.Contains(err.Error(), "import") {
		t.Fatalf("err = %v", err)
	}
	out, err := upgradeNodeGroupV1JSON(
		[]byte(`{"name":"general","template":null,"class":{"name":"general"}}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"infrastructure":null`) ||
		strings.Contains(string(out), `"template"`) {
		t.Errorf("upgraded = %s", out)
	}
}
