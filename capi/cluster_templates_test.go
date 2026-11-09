// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

func mustDynamic(t *testing.T, v any) types.Dynamic {
	t.Helper()
	d, diags := dynamicFromGo(v)
	if diags.HasError() {
		t.Fatal(diags)
	}
	return d
}

// classModelValue builds the class block; nil fields stay null.
func classModelValue(
	t *testing.T,
	ctx context.Context,
	name string,
	workers map[string]any,
) types.Object {
	t.Helper()
	m := classModel{
		Name:         types.StringNull(),
		Variables:    types.DynamicNull(),
		Patches:      types.DynamicNull(),
		Workers:      types.DynamicNull(),
		Bootstrap:    types.ObjectNull(classBootstrapAttrTypes()),
		ControlPlane: types.ObjectNull(classControlPlaneAttrTypes()),
	}
	if name != "" {
		m.Name = types.StringValue(name)
	}
	if workers != nil {
		m.Workers = mustDynamic(t, workers)
	}
	m.Variables = mustDynamic(t, []any{map[string]any{"name": "talosVersion"}})
	return mustObject(t, ctx, classAttrTypes(), m)
}

// talosClassModel is a talos-shaped class-mode cluster on an external
// management cluster.
func talosClassModel(t *testing.T, ctx context.Context) *clusterResourceModel {
	t.Helper()
	data := externalModel(t, ctx, "admin@talos")
	data.KubernetesVersion = types.StringValue("v1.34.0")
	data.Infrastructure = mustObject(t, ctx, infrastructureSpecAttrTypes(), infrastructureSpecModel{
		Provider: types.StringValue("tinkerbell"),
		Spec:     types.DynamicNull(),
	})
	data.ControlPlane = mustObject(t, ctx, controlPlaneSpecAttrTypes(), controlPlaneSpecModel{
		Provider:       types.StringValue("talos"),
		Replicas:       types.Int64Value(3),
		Infrastructure: types.ObjectNull(templateRefAttrTypes()),
		MachineSpec:    mustDynamic(t, map[string]any{"hardwareAffinity": map[string]any{}}),
		Spec:           types.DynamicNull(),
	})
	data.Class = classModelValue(t, ctx, "", map[string]any{
		"general": map[string]any{
			"machine_spec":   map[string]any{"templateInline": "x"},
			"bootstrap_spec": map[string]any{"talosVersion": "v1.13"},
		},
	})
	data.Variables = mustDynamic(t, map[string]any{"talosVersion": "v1.13"})
	return data
}

func TestClusterResource_ValidateConfig_Class(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		mutate func(*clusterResourceModel)
		want   string
	}{
		"talos-shaped": {func(*clusterResourceModel) {}, ""},
		"no version": {func(d *clusterResourceModel) {
			d.KubernetesVersion = types.StringNull()
		}, "kubernetes_version"},
		"template ref": {func(d *clusterResourceModel) {
			d.ControlPlane = controlPlaneValue(t, ctx, "talos", 3,
				templateRef(t, ctx, "TinkerbellMachineTemplate", "cp-1"), types.DynamicNull())
		}, "control_plane.infrastructure"},
		"variables without class": {func(d *clusterResourceModel) {
			d.Class = types.ObjectNull(classAttrTypes())
		}, "variables sets spec.topology.variables and needs class"},
		"worker without bootstrap_spec": {func(d *clusterResourceModel) {
			d.Class = classModelValue(t, ctx, "", map[string]any{
				"general": map[string]any{"machine_spec": map[string]any{}},
			})
		}, "class.workers.general: machine_spec and bootstrap_spec are required"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			data := talosClassModel(t, ctx)
			tc.mutate(data)
			diags := validateConfig(t, ctx, data)
			if tc.want == "" {
				if diags.HasError() {
					t.Errorf("want valid, got %v", diags)
				}
				return
			}
			if !hasErrorContaining(diags, tc.want) {
				t.Errorf("want %q, got %v", tc.want, diags)
			}
		})
	}
}

func TestBuildCreateOptions_Class(t *testing.T) {
	ctx := context.Background()
	opts, diags := buildCreateOptions(ctx, talosClassModel(t, ctx))
	if diags.HasError() {
		t.Fatal(diags)
	}
	if opts.Class == nil || opts.ClassRef != nil {
		t.Fatalf("class = %+v, ref = %+v", opts.Class, opts.ClassRef)
	}
	w, ok := opts.Class.Workers["general"]
	if !ok || w.MachineSpec["templateInline"] != "x" || w.BootstrapSpec["talosVersion"] != "v1.13" {
		t.Errorf("workers = %+v", opts.Class.Workers)
	}
	if opts.Class.BootstrapProvider != "" {
		t.Errorf("bootstrap provider = %q, want the engine's default", opts.Class.BootstrapProvider)
	}
	if len(opts.Class.Variables) != 1 {
		t.Errorf("class variables = %v", opts.Class.Variables)
	}
	if opts.TopologyVariables["talosVersion"] != "v1.13" {
		t.Errorf("topology variables = %v", opts.TopologyVariables)
	}
	if opts.Infrastructure.Provider != "tinkerbell" || opts.ControlPlane.TemplateSpec == nil {
		t.Errorf("class mode keeps the infrastructure and control-plane inputs: %+v %+v",
			opts.Infrastructure, opts.ControlPlane)
	}
}

func TestRetire(t *testing.T) {
	prev := map[string]capi.RecordedTemplate{
		"cluster": {Name: "talos", Hash: "a", Kind: "TinkerbellClusterTemplate"},
		"control-plane-machine": {
			Name: "talos-control-plane-1",
			Hash: "b",
			Kind: "TinkerbellMachineTemplate",
		},
		"worker/old/machine": {
			Name: "talos-old-1",
			Hash: "c",
			Kind: "TinkerbellMachineTemplate",
		},
	}
	next := map[string]capi.RecordedTemplate{
		"cluster":               {Name: "talos", Hash: "a"},
		"control-plane-machine": {Name: "talos-control-plane-2", Hash: "d"},
	}
	got := retire(prev, next)
	names := []string{}
	for _, r := range got {
		names = append(names, r.Name)
	}
	if strings.Join(names, ",") != "talos-control-plane-1,talos-old-1" {
		t.Errorf("retired = %v", names)
	}
}

func TestApplyTemplateResult(t *testing.T) {
	rec := &templateRecord{Current: map[string]capi.RecordedTemplate{
		"control-plane-machine": {Name: "cp-1", Hash: "b"},
	}}
	rec.apply(map[string]capi.RecordedTemplate{
		"control-plane-machine": {Name: "cp-2", Hash: "d"},
	})
	if rec.Current["control-plane-machine"].Name != "cp-2" {
		t.Errorf("current = %+v", rec.Current)
	}
	if len(rec.Retired) != 1 || rec.Retired[0].Name != "cp-1" {
		t.Errorf("retired = %+v", rec.Retired)
	}
	priv := fakePrivate{}
	if d := saveTemplateRecord(context.Background(), priv, rec); d.HasError() {
		t.Fatal(d)
	}
	var raw map[string]any
	if err := json.Unmarshal(
		priv[privateKeyTemplates],
		&raw,
	); err != nil ||
		raw["v"] != float64(1) {
		t.Errorf("saved = %s (%v)", priv[privateKeyTemplates], err)
	}
	back, d := loadTemplateRecord(context.Background(), priv)
	if d.HasError() || back.Current["control-plane-machine"].Name != "cp-2" {
		t.Errorf("loaded = %+v %v", back, d)
	}
}

func TestUpgradeState_V5ClassRefRefused(t *testing.T) {
	raw := `{"name":"talos","namespace":"tinkerbell","class":{"name":"talos","namespace":"tinkerbell"},"management":null}`
	_, err := upgradeV5JSON([]byte(raw))
	if err == nil || !strings.Contains(err.Error(), "state rm") ||
		!strings.Contains(err.Error(), "@<context>") {
		t.Fatalf("err = %v", err)
	}
}

func TestBuildCreateOptions_ClassDeletionAndHealthCheck(t *testing.T) {
	ctx := context.Background()
	data := talosClassModel(t, ctx)
	cp, d := types.ObjectValue(classControlPlaneAttrTypes(), map[string]attr.Value{
		"deletion": mustDynamic(t, map[string]any{"nodeDrainTimeoutSeconds": 600}),
		"health_check": mustDynamic(
			t,
			map[string]any{"checks": map[string]any{"nodeStartupTimeoutSeconds": 1800}},
		),
	})
	if d.HasError() {
		t.Fatal(d)
	}
	var m classModel
	data.Class.As(ctx, &m, basetypes.ObjectAsOptions{})
	m.ControlPlane = cp
	m.Workers = mustDynamic(t, map[string]any{"general": map[string]any{
		"machine_spec":   map[string]any{},
		"bootstrap_spec": map[string]any{},
		"deletion":       map[string]any{"nodeVolumeDetachTimeoutSeconds": 300},
		"health_check":   map[string]any{"remediation": map[string]any{"maxInFlight": 1}},
	}})
	data.Class = mustObject(t, ctx, classAttrTypes(), m)

	if diags := validateConfig(t, ctx, data); diags.HasError() {
		t.Fatalf("deletion and health_check are valid worker keys: %v", diags)
	}
	opts, diags := buildCreateOptions(ctx, data)
	if diags.HasError() {
		t.Fatal(diags)
	}
	if opts.Class.ControlPlaneDeletion["nodeDrainTimeoutSeconds"] != int64(600) ||
		opts.Class.ControlPlaneHealthCheck["checks"] == nil {
		t.Errorf(
			"control plane = %+v / %+v",
			opts.Class.ControlPlaneDeletion,
			opts.Class.ControlPlaneHealthCheck,
		)
	}
	w := opts.Class.Workers["general"]
	if w.Deletion["nodeVolumeDetachTimeoutSeconds"] != int64(300) ||
		w.HealthCheck["remediation"] == nil {
		t.Errorf("worker = %+v", w)
	}

	obj, d2 := importedClass(ctx, opts.Class)
	if d2.HasError() {
		t.Fatal(d2)
	}
	var back classModel
	obj.As(ctx, &back, basetypes.ObjectAsOptions{})
	if back.ControlPlane.IsNull() {
		t.Error("import must write class.control_plane")
	}
}
