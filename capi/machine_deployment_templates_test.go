// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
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

// P3: a topology entry reads back with its variable overrides, autoscaler
// bounds, rollout and metadata, so an import of talos's groups plans no
// change.
func talosTopologyEntry() map[string]any {
	return map[string]any{
		"name":  "amd64-amd",
		"class": "amd64_amd",
		"metadata": map[string]any{"annotations": map[string]any{
			"cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size": "1",
			"cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size": "2",
			"team": "infra",
		}},
		"rollout": map[string]any{"strategy": map[string]any{
			"type":          "RollingUpdate",
			"rollingUpdate": map[string]any{"maxSurge": int64(0), "maxUnavailable": int64(1)},
		}},
		"variables": map[string]any{"overrides": []any{
			map[string]any{
				"name":  "imageFactory",
				"value": map[string]any{"extensions": []any{"siderolabs/nvme-cli"}},
			},
			map[string]any{"name": "workerStrategicPatches", "value": []any{}},
		}},
	}
}

func TestReadLiveTopologyEntry_Fidelity(t *testing.T) {
	live := readLiveTopologyEntry(talosTopologyEntry())
	if live.Class != "amd64_amd" || live.Replicas != nil {
		t.Errorf("class %q replicas %v", live.Class, live.Replicas)
	}
	if live.AutoscalingMin == nil || *live.AutoscalingMin != 1 || live.AutoscalingMax == nil ||
		*live.AutoscalingMax != 2 {
		t.Errorf("autoscaling = %v..%v", live.AutoscalingMin, live.AutoscalingMax)
	}
	if live.Strategy != "RollingUpdate" || live.MaxSurge == nil || *live.MaxSurge != 0 ||
		*live.MaxUnavailable != 1 {
		t.Errorf("rollout = %q %v %v", live.Strategy, live.MaxSurge, live.MaxUnavailable)
	}
	if len(live.Annotations) != 1 || live.Annotations["team"] != "infra" {
		t.Errorf("annotations = %v, want the autoscaler bounds left out", live.Annotations)
	}
	if _, ok := live.Variables["imageFactory"]; !ok || len(live.Variables) != 2 {
		t.Errorf("variables = %v", live.Variables)
	}
}

func TestMachineDeployment_TopologyImportFields(t *testing.T) {
	ctx := context.Background()
	data := machineDeploymentResourceModel{
		Class:       types.ObjectNull(nodeGroupClassAttrTypes()),
		Replicas:    types.Int64Null(),
		Autoscaling: types.ObjectNull(autoscalingAttrTypes()),
		Rollout:     types.ObjectNull(rolloutAttrTypes()),
		Labels:      types.MapNull(types.StringType),
		Annotations: types.MapNull(types.StringType),
	}
	if d := setTopologyImportFields(
		ctx,
		&data,
		readLiveTopologyEntry(talosTopologyEntry()),
	); d.HasError() {
		t.Fatal(d)
	}
	var c nodeGroupClassModel
	data.Class.As(ctx, &c, basetypes.ObjectAsOptions{})
	if c.Name.ValueString() != "amd64_amd" || c.Variables.IsNull() {
		t.Errorf("class = %+v", c)
	}
	var a autoscalingModel
	data.Autoscaling.As(ctx, &a, basetypes.ObjectAsOptions{})
	if a.Min.ValueInt64() != 1 || a.Max.ValueInt64() != 2 || !data.Replicas.IsNull() {
		t.Errorf("autoscaling = %+v replicas %v", a, data.Replicas)
	}
	var r rolloutModel
	data.Rollout.As(ctx, &r, basetypes.ObjectAsOptions{})
	if r.Strategy.ValueString() != "RollingUpdate" || r.MaxSurge.ValueInt64() != 0 ||
		r.MaxUnavailable.ValueInt64() != 1 {
		t.Errorf("rollout = %+v", r)
	}
	if data.Annotations.IsNull() || len(data.Annotations.Elements()) != 1 {
		t.Errorf("annotations = %v", data.Annotations)
	}
}

// An explicit kind renders the group's template under it; without one the
// heuristic must still answer what the recorded template was rendered
// under, else the attribute to set is named.
func TestMachineDeployment_RenderTemplates_ExplicitKind(t *testing.T) {
	catalog := fixtureCatalog(t, "core.yaml", "docker-kubeadm.yaml")
	in := talosNodeGroup()
	in.InfrastructureProvider, in.BootstrapProvider = "docker", "kubeadm"
	in.InfrastructureKind = "DevMachineTemplate"
	in.BootstrapSpec = nil
	infra, boot, used, err := nodeGroupTemplates(catalog, &in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if infra.GetKind() != "DevMachineTemplate" || boot.GetKind() != "KubeadmConfigTemplate" ||
		used[nodeGroupRoleMachine].Kind != "DevMachineTemplate" {
		t.Errorf("rendered %s and %s, recorded %+v", infra.GetKind(), boot.GetKind(), used)
	}

	in.InfrastructureKind = ""
	_, _, _, err = nodeGroupTemplates(catalog, &in, used)
	if err == nil || !strings.Contains(err.Error(), `infrastructure.kind = "DevMachineTemplate"`) ||
		!strings.Contains(err.Error(), "DockerMachineTemplate") {
		t.Errorf("err = %v, want a refusal naming infrastructure.kind and both kinds", err)
	}
}
