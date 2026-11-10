// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func healthInputs(core string) healthCheckInputs {
	return healthCheckInputs{
		Cluster:            "prod",
		Namespace:          "capi",
		Name:               "workers",
		CoreVersion:        core,
		MatchLabels:        map[string]string{deploymentNameLabel: "workers"},
		NodeStartupTimeout: dur(15 * time.Minute),
		NodeConditions: []unhealthyCondition{
			{Type: "Ready", Status: "False", Timeout: 3 * time.Minute},
		},
		MachineConditions: []unhealthyCondition{
			{Type: "HealthCheckSucceeded", Status: "False", Timeout: time.Minute},
		},
		MaxUnhealthy: "40%",
		RemediationTemplate: &objectRef{
			APIVersion: "infrastructure.cluster.x-k8s.io/v1beta1",
			Kind:       "Metal3RemediationTemplate",
			Name:       "reboot",
		},
	}
}

func TestRenderMachineHealthCheck_V1Beta2(t *testing.T) {
	obj := renderMachineHealthCheck(healthInputs("v1beta2"))
	if obj.GetAPIVersion() != "cluster.x-k8s.io/v1beta2" || obj.GetKind() != "MachineHealthCheck" ||
		obj.GetLabels()[clusterNameLabel] != "prod" {
		t.Errorf("identity = %s %s %v", obj.GetAPIVersion(), obj.GetKind(), obj.GetLabels())
	}
	if nested(t, obj.Object, "spec", "clusterName") != "prod" ||
		nestedMap(t, obj.Object, "spec", "selector", "matchLabels")[deploymentNameLabel] != "workers" {
		t.Errorf("spec = %v", obj.Object["spec"])
	}
	if nested(t, obj.Object, "spec", "checks", "nodeStartupTimeoutSeconds") != int64(900) {
		t.Error("nodeStartupTimeoutSeconds")
	}
	nodeConds := nestedSlice(t, obj.Object, "spec", "checks", "unhealthyNodeConditions")
	if len(nodeConds) != 1 || asMap(t, nodeConds[0])["timeoutSeconds"] != int64(180) ||
		asMap(t, nodeConds[0])["status"] != "False" {
		t.Errorf("node conditions = %v", nodeConds)
	}
	if got := nestedSlice(
		t,
		obj.Object,
		"spec",
		"checks",
		"unhealthyMachineConditions",
	); len(
		got,
	) != 1 {
		t.Errorf("machine conditions = %v", got)
	}
	if nested(
		t,
		obj.Object,
		"spec",
		"remediation",
		"triggerIf",
		"unhealthyLessThanOrEqualTo",
	) != "40%" {
		t.Error("triggerIf")
	}
	ref := nestedMap(t, obj.Object, "spec", "remediation", "templateRef")
	if ref["kind"] != "Metal3RemediationTemplate" || ref["name"] != "reboot" {
		t.Errorf("templateRef = %v", ref)
	}
	for _, legacy := range []string{"unhealthyConditions", "maxUnhealthy", "nodeStartupTimeout", "remediationTemplate"} {
		if _, ok, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", legacy); ok {
			t.Errorf("v1beta2 shape has no %s", legacy)
		}
	}
	// Round trip.
	back := readLiveHealthCheck(obj)
	if back.Cluster != "prod" || back.MatchLabels[deploymentNameLabel] != "workers" ||
		back.NodeStartupTimeout == nil ||
		*back.NodeStartupTimeout != 15*time.Minute {
		t.Errorf("read back = %+v", back)
	}
	if len(back.NodeConditions) != 1 || back.NodeConditions[0].Timeout != 3*time.Minute ||
		len(back.MachineConditions) != 1 ||
		back.MaxUnhealthy != "40%" ||
		back.RemediationTemplate == nil ||
		back.RemediationTemplate.Name != "reboot" {
		t.Errorf("read back = %+v", back)
	}
}

func TestRenderMachineHealthCheck_V1Beta1(t *testing.T) {
	in := healthInputs("v1beta1")
	in.MaxUnhealthy, in.UnhealthyRange = "", "[1-3]"
	obj := renderMachineHealthCheck(in)
	if obj.GetAPIVersion() != "cluster.x-k8s.io/v1beta1" {
		t.Errorf("apiVersion = %s", obj.GetAPIVersion())
	}
	conds := nestedSlice(t, obj.Object, "spec", "unhealthyConditions")
	if len(conds) != 1 || asMap(t, conds[0])["timeout"] != "3m0s" {
		t.Errorf("legacy conditions = %v", conds)
	}
	if nested(t, obj.Object, "spec", "nodeStartupTimeout") != "15m0s" ||
		nested(t, obj.Object, "spec", "unhealthyRange") != "[1-3]" {
		t.Errorf("legacy spec = %v", obj.Object["spec"])
	}
	ref := nestedMap(t, obj.Object, "spec", "remediationTemplate")
	if ref["namespace"] != "capi" ||
		ref["apiVersion"] != "infrastructure.cluster.x-k8s.io/v1beta1" {
		t.Errorf("legacy remediationTemplate = %v", ref)
	}
	if _, ok, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "checks"); ok {
		t.Error("legacy shape has no checks")
	}
	back := readLiveHealthCheck(obj)
	if back.UnhealthyRange != "[1-3]" || back.MaxUnhealthy != "" || len(back.NodeConditions) != 1 ||
		back.NodeConditions[0].Timeout != 3*time.Minute ||
		back.NodeStartupTimeout == nil {
		t.Errorf("read back = %+v", back)
	}
}

func TestRenderMachineHealthCheck_DefaultsAndCount(t *testing.T) {
	in := healthCheckInputs{
		Cluster:      "prod",
		Namespace:    "capi",
		Name:         "cp",
		CoreVersion:  "v1beta2",
		MatchLabels:  map[string]string{controlPlaneLabel: ""},
		MaxUnhealthy: "2",
	}
	obj := renderMachineHealthCheck(in)
	conds := nestedSlice(t, obj.Object, "spec", "checks", "unhealthyNodeConditions")
	if len(conds) != 2 || asMap(t, conds[0])["status"] != "Unknown" ||
		asMap(t, conds[1])["timeoutSeconds"] != int64(300) {
		t.Errorf("defaults = %v", conds)
	}
	if nested(
		t,
		obj.Object,
		"spec",
		"remediation",
		"triggerIf",
		"unhealthyLessThanOrEqualTo",
	) != int64(
		2,
	) {
		t.Error("a count renders as an integer")
	}
	if _, ok, _ := unstructured.NestedFieldNoCopy(
		obj.Object,
		"spec",
		"checks",
		"unhealthyMachineConditions",
	); ok {
		t.Error("no machine conditions unless set")
	}
	if back := readLiveHealthCheck(obj); back.MaxUnhealthy != "2" {
		t.Errorf("count reads back as %q", back.MaxUnhealthy)
	}
}

func TestHealthCheckSelectorAndValidate(t *testing.T) {
	if got := healthCheckSelector(
		"workers",
		true,
		false,
		nil,
	); got[topologyDeploymentLabel] != "workers" {
		t.Errorf("topology selector = %v", got)
	}
	if got := healthCheckSelector(
		"workers",
		false,
		false,
		nil,
	); got[deploymentNameLabel] != "workers" {
		t.Errorf("direct selector = %v", got)
	}
	if got := healthCheckSelector("", false, true, nil); !hasKey(got, controlPlaneLabel) {
		t.Errorf("control plane selector = %v", got)
	}
	if got := healthCheckSelector(
		"",
		false,
		false,
		map[string]string{"tier": "w"},
	); got["tier"] != "w" {
		t.Errorf("label selector = %v", got)
	}
	for name, tc := range map[string]struct {
		mutate func(*healthCheckInputs)
		want   string
	}{
		"ok":          {func(*healthCheckInputs) {}, ""},
		"no selector": {func(in *healthCheckInputs) { in.MatchLabels = nil }, "one of machine_deployment"},
		"both triggers": {func(in *healthCheckInputs) {
			in.UnhealthyRange = "[1-2]"
		}, "exclusive"},
		"bad max":   {func(in *healthCheckInputs) { in.MaxUnhealthy = "many" }, "not a count or a percentage"},
		"bad range": {func(in *healthCheckInputs) { in.MaxUnhealthy = ""; in.UnhealthyRange = "1-2" }, "not of the form"},
		"bad condition": {func(in *healthCheckInputs) {
			in.NodeConditions = []unhealthyCondition{{Type: "Ready", Status: "False"}}
		}, "positive timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			in := healthInputs("v1beta2")
			tc.mutate(&in)
			err := in.validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

func healthCheckSchema(t *testing.T) schema.Schema {
	t.Helper()
	resp := resource.SchemaResponse{}
	NewMachineHealthCheckResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return resp.Schema
}

// unhealthyConditionList is one condition as the attribute value, with the
// timeout spelled as given.
func unhealthyConditionList(t *testing.T, typ, status, timeout string) types.List {
	t.Helper()
	v, d := types.ListValueFrom(
		context.Background(),
		types.ObjectType{AttrTypes: unhealthyConditionAttrTypes()},
		[]unhealthyConditionModel{{
			Type:    types.StringValue(typ),
			Status:  types.StringValue(status),
			Timeout: durationValueOf(timeout),
		}},
	)
	if d.HasError() {
		t.Fatal(d)
	}
	return v
}

// conditionTimeouts lists the timeouts of a conditions attribute as spelled.
func conditionTimeouts(t *testing.T, list types.List) []string {
	t.Helper()
	var models []unhealthyConditionModel
	if d := list.ElementsAs(context.Background(), &models, false); d.HasError() {
		t.Fatal(d)
	}
	out := make([]string, 0, len(models))
	for _, m := range models {
		out = append(out, m.Timeout.ValueString())
	}
	return out
}

// A refresh finds the object's canonical durations ("10m0s"): the state
// keeps the configured spelling ("10m") when it is the same duration, so the
// next plan is clean, and reports a different duration as drift.
func TestMachineHealthCheckResource_ReadKeepsTheConfiguredDurationSpelling(t *testing.T) {
	ctx := context.Background()
	clusterGVK := gvkFor("cluster.x-k8s.io/v1beta2", "Cluster")
	mhcGVK := gvkFor("cluster.x-k8s.io/v1beta2", "MachineHealthCheck")
	client, fake := fakeObjectClient(t, clusterGVK, mhcGVK)
	client = client.WithKindResolver(&countingResolver{catalog: fixtureCatalog(t, "core.yaml")})
	prev := healthCheckClient
	healthCheckClient = func(context.Context, types.Object) (*capi.ObjectClient, func(), diag.Diagnostics) {
		return client, func() {}, nil
	}
	t.Cleanup(func() { healthCheckClient = prev })
	live := renderMachineHealthCheck(healthCheckInputs{
		Cluster:            "prod",
		Namespace:          "capi",
		Name:               "workers",
		CoreVersion:        "v1beta2",
		MatchLabels:        map[string]string{deploymentNameLabel: "workers"},
		NodeStartupTimeout: dur(10 * time.Minute),
		NodeConditions: []unhealthyCondition{
			{Type: "Ready", Status: "False", Timeout: 5 * time.Minute},
		},
		MachineConditions: []unhealthyCondition{
			{Type: "HealthCheckSucceeded", Status: "False", Timeout: time.Hour},
		},
	})
	// Added straight to the tracker: an apply through the fake decodes the
	// integer seconds as floats, which a real API server never serves.
	for _, obj := range []*unstructured.Unstructured{clusterObject("v1beta2", nil, nil), live} {
		if err := fake.Tracker().Add(obj); err != nil {
			t.Fatal(err)
		}
	}
	s := healthCheckSchema(t)
	prior := machineHealthCheckResourceModel{
		ID:                      types.StringValue("capi/workers"),
		Cluster:                 clusterRefValue(t, "prod", "capi", nullConnection()),
		Namespace:               types.StringValue("capi"),
		Name:                    types.StringValue("workers"),
		MachineDeployment:       types.StringValue("workers"),
		ControlPlane:            types.BoolNull(),
		Selector:                types.MapNull(types.StringType),
		NodeStartupTimeout:      durationValueOf("10m"),
		UnhealthyNodeConditions: unhealthyConditionList(t, "Ready", "False", "5m"),
		UnhealthyMachineConditions: unhealthyConditionList(
			t,
			"HealthCheckSucceeded",
			"False",
			"1h",
		),
		Remediation: types.ObjectNull(remediationAttrTypes()),
		Wait:        types.ObjectNull(objectWaitAttrTypes()),
		Manifest:    types.StringValue("x"),
		Status:      types.ObjectNull(healthCheckStatusAttrTypes()),
		Conditions: types.ListNull(
			types.ObjectType{AttrTypes: conditionAttrTypes()},
		),
		LastOperation: lastOperationNull(),
		Timeouts:      timeoutsNullValue(),
	}

	// What the read itself finds is the canonical spelling...
	canonical := prior
	if d := (&machineHealthCheckResource{}).setFromLive(
		ctx,
		&canonical,
		readLiveHealthCheck(live),
	); d.HasError() {
		t.Fatal(d)
	}
	if got := canonical.NodeStartupTimeout.ValueString(); got != "10m0s" {
		t.Fatalf("live node_startup_timeout = %q, want the canonical 10m0s", got)
	}

	// ...and the framework keeps the configured one, being the same duration.
	state := readThroughServer(t, "capi_machine_health_check", s, modelRaw(t, s, &prior))
	var got machineHealthCheckResourceModel
	if d := state.Get(ctx, &got); d.HasError() {
		t.Fatal(d)
	}
	if v := got.NodeStartupTimeout.ValueString(); v != "10m" {
		t.Errorf("node_startup_timeout = %q after a refresh, want the configured 10m", v)
	}
	if v := conditionTimeouts(t, got.UnhealthyNodeConditions); len(v) != 1 || v[0] != "5m" {
		t.Errorf("unhealthy_node_conditions timeouts = %v, want the configured [5m]", v)
	}
	if v := conditionTimeouts(t, got.UnhealthyMachineConditions); len(v) != 1 || v[0] != "1h" {
		t.Errorf("unhealthy_machine_conditions timeouts = %v, want the configured [1h]", v)
	}

	// A different duration is drift, reported as the object has it.
	drifted := prior
	drifted.NodeStartupTimeout = durationValueOf("15m")
	drifted.UnhealthyNodeConditions = unhealthyConditionList(t, "Ready", "False", "3m")
	state = readThroughServer(t, "capi_machine_health_check", s, modelRaw(t, s, &drifted))
	if d := state.Get(ctx, &got); d.HasError() {
		t.Fatal(d)
	}
	if v := got.NodeStartupTimeout.ValueString(); v != "10m0s" {
		t.Errorf("node_startup_timeout = %q after a refresh, want the live 10m0s", v)
	}
	if v := conditionTimeouts(t, got.UnhealthyNodeConditions); len(v) != 1 || v[0] != "5m0s" {
		t.Errorf("unhealthy_node_conditions timeouts = %v, want the live [5m0s]", v)
	}
}
