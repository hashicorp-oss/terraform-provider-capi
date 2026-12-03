// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// The six object resources share one Create/Update contract (lifecycle.go):
// a failed update saves the prior state with only last_operation replaced,
// naming the resource's object; a failed create saves nothing. These cases
// are the gate for the shared helpers: they must pass unchanged before and
// after a resource moves onto them.

// lifecycleCase is one object resource as stored and as planned for an
// update that changes an input.
type lifecycleCase struct {
	typeName string
	resource func() resource.Resource
	// prior is the stored state; planned is prior with one input changed
	// and the observations an update refreshes unknown.
	prior, planned func(t *testing.T) any
	// subject is what last_operation names the object as.
	subject string
}

func schemaOf(t *testing.T, r resource.Resource) schema.Schema {
	t.Helper()
	resp := resource.SchemaResponse{}
	r.Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return resp.Schema
}

func unknownOperation() types.Object {
	return types.ObjectUnknown(lastOperationAttrTypes())
}

func lifecycleCases() []lifecycleCase {
	return []lifecycleCase{
		{
			typeName: "capi_object",
			resource: NewObjectResource,
			prior: func(t *testing.T) any {
				_, prior, _ := objectStatePair(t)
				return &prior
			},
			planned: func(t *testing.T) any {
				_, prior, _ := objectStatePair(t)
				spec, d := dynamicFromMap(map[string]any{"agentID": "aa:bb:cc:dd:ee:02"})
				if d.HasError() {
					t.Fatal(d)
				}
				prior.Spec = spec
				prior.Manifest = types.StringUnknown()
				prior.Status = types.DynamicUnknown()
				prior.LastOperation = unknownOperation()
				return &prior
			},
			subject: "Hardware tinkerbell/nuc",
		},
		{
			typeName: "capi_hardware",
			resource: NewHardwareResource,
			prior: func(t *testing.T) any {
				m := storedHardware(t)
				return &m
			},
			planned: func(t *testing.T) any {
				m := storedHardware(t)
				m.Labels = types.MapValueMust(
					types.StringType,
					map[string]attr.Value{"role": types.StringValue("worker")},
				)
				m.Manifest = types.StringUnknown()
				m.LastOperation = unknownOperation()
				return &m
			},
			subject: "Hardware capi/w1",
		},
		{
			typeName: "capi_machine_deployment",
			resource: NewMachineDeploymentResource,
			prior: func(t *testing.T) any {
				m := storedNodeGroup(t)
				return &m
			},
			planned: func(t *testing.T) any {
				m := storedNodeGroup(t)
				m.Replicas = types.Int64Value(3)
				m.Manifest = types.StringUnknown()
				m.Status = types.ObjectUnknown(nodeGroupStatusAttrTypes())
				m.Conditions = types.ListUnknown(types.ObjectType{AttrTypes: conditionAttrTypes()})
				m.LastOperation = unknownOperation()
				return &m
			},
			subject: "node group capi/prod/workers",
		},
		{
			typeName: "capi_machine_health_check",
			resource: NewMachineHealthCheckResource,
			prior: func(t *testing.T) any {
				m := storedHealthCheck(t)
				return &m
			},
			planned: func(t *testing.T) any {
				m := storedHealthCheck(t)
				m.NodeStartupTimeout = durationValueOf("20m")
				m.Manifest = types.StringUnknown()
				m.Status = types.ObjectUnknown(healthCheckStatusAttrTypes())
				m.Conditions = types.ListUnknown(types.ObjectType{AttrTypes: conditionAttrTypes()})
				m.LastOperation = unknownOperation()
				return &m
			},
			subject: "MachineHealthCheck capi/workers",
		},
		{
			typeName: "capi_helm_chart_proxy",
			resource: NewHelmChartProxyResource,
			prior: func(t *testing.T) any {
				m := storedHelmChartProxy(t)
				return &m
			},
			planned: func(t *testing.T) any {
				m := storedHelmChartProxy(t)
				m.Chart = mustObject(t, context.Background(), helmChartAttrTypes(), helmChartModel{
					Name:       types.StringValue("cilium"),
					Repository: types.StringValue("oci://quay.io/cilium/charts"),
					Version:    types.StringValue("1.18.3"),
				})
				m.Manifest = types.StringUnknown()
				m.Status = types.ObjectUnknown(helmChartProxyStatusAttrTypes())
				m.Conditions = types.ListUnknown(types.ObjectType{AttrTypes: conditionAttrTypes()})
				m.LastOperation = unknownOperation()
				return &m
			},
			subject: "HelmChartProxy capi/cilium",
		},
		{
			typeName: "capi_cluster_resource_set",
			resource: NewClusterResourceSetResource,
			prior: func(t *testing.T) any {
				m := storedResourceSet(t)
				return &m
			},
			planned: func(t *testing.T) any {
				m := storedResourceSet(t)
				m.Manifests = types.ListValueMust(types.StringType, []attr.Value{
					types.StringValue("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: b\n"),
				})
				m.Manifest = types.StringUnknown()
				m.Objects = types.ListUnknown(types.ObjectType{AttrTypes: appliedObjectAttrTypes()})
				m.Status = types.ObjectUnknown(resourceSetStatusAttrTypes())
				m.Conditions = types.ListUnknown(types.ObjectType{AttrTypes: conditionAttrTypes()})
				m.LastOperation = unknownOperation()
				return &m
			},
			subject: "ClusterResourceSet capi/addons",
		},
	}
}

// storedHardware is a capi_hardware as a successful create stored it.
func storedHardware(t *testing.T) hardwareResourceModel {
	t.Helper()
	m := plannedHardware(t, map[string]string{"role": "general"})
	m.ID = types.StringValue("capi/w1")
	m.Manifest = types.StringValue("apiVersion: tinkerbell.org/v1alpha1\nkind: Hardware\n")
	m.Status = types.ObjectNull(hardwareStatusAttrTypes())
	m.LastOperation = recordedOperation(t)
	return m
}

// storedNodeGroup is a direct-mode capi_machine_deployment as stored.
func storedNodeGroup(t *testing.T) machineDeploymentResourceModel {
	t.Helper()
	m := directNodeGroupModel(t)
	m.ID = types.StringValue("capi/workers")
	m.ObjectName = types.StringValue("prod-workers")
	m.Manifest = types.StringValue(
		"apiVersion: cluster.x-k8s.io/v1beta2\nkind: MachineDeployment\n",
	)
	m.LastOperation = recordedOperation(t)
	return m
}

// storedHealthCheck is a capi_machine_health_check as stored.
func storedHealthCheck(t *testing.T) machineHealthCheckResourceModel {
	t.Helper()
	return machineHealthCheckResourceModel{
		ID:                      types.StringValue("capi/workers"),
		Cluster:                 clusterRefValue(t, "prod", "capi", nullConnection()),
		Namespace:               types.StringValue("capi"),
		Name:                    types.StringValue("workers"),
		MachineDeployment:       types.StringValue("workers"),
		ControlPlane:            types.BoolNull(),
		Selector:                types.MapNull(types.StringType),
		NodeStartupTimeout:      durationValueOf("10m"),
		UnhealthyNodeConditions: unhealthyConditionList(t, "Ready", "Unknown", "5m"),
		UnhealthyMachineConditions: unhealthyConditionList(
			t,
			"HealthCheckSucceeded",
			"False",
			"1h",
		),
		Remediation: types.ObjectNull(remediationAttrTypes()),
		Wait:        types.ObjectNull(objectWaitAttrTypes()),
		Manifest: types.StringValue(
			"apiVersion: cluster.x-k8s.io/v1beta2\nkind: MachineHealthCheck\n",
		),
		Status:        types.ObjectNull(healthCheckStatusAttrTypes()),
		Conditions:    types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
		LastOperation: recordedOperation(t),
		Timeouts:      timeoutsNullValue(),
	}
}

// storedHelmChartProxy is a capi_helm_chart_proxy as stored.
func storedHelmChartProxy(t *testing.T) helmChartProxyResourceModel {
	t.Helper()
	ctx := context.Background()
	return helmChartProxyResourceModel{
		ID:              types.StringValue("capi/cilium"),
		Name:            types.StringValue("cilium"),
		Namespace:       types.StringValue("capi"),
		Cluster:         clusterRefValue(t, "prod", "capi", nullConnection()),
		ClusterSelector: types.MapNull(types.StringType),
		Chart: mustObject(t, ctx, helmChartAttrTypes(), helmChartModel{
			Name:       types.StringValue("cilium"),
			Repository: types.StringValue("oci://quay.io/cilium/charts"),
			Version:    types.StringValue("1.18.2"),
		}),
		Release:  types.ObjectNull(helmChartReleaseAttrTypes()),
		Strategy: types.StringValue("Continuous"),
		Options: mustObject(t, ctx, helmOptionsAttrTypes(), helmOptionsModel{
			Timeout:   durationValueOf("10m"),
			Install:   types.ObjectNull(helmInstallOptionsAttrTypes()),
			Upgrade:   types.ObjectNull(helmUpgradeOptionsAttrTypes()),
			Uninstall: types.ObjectNull(helmUninstallOptionsAttrTypes()),
		}),
		Credentials: types.ObjectNull(helmCredentialsAttrTypes()),
		TLS:         types.ObjectNull(helmTLSAttrTypes()),
		Wait:        types.ObjectNull(objectWaitAttrTypes()),
		ForceDelete: types.BoolValue(false),
		Manifest: types.StringValue(
			"apiVersion: addons.cluster.x-k8s.io/v1alpha1\nkind: HelmChartProxy\n",
		),
		Status:        types.ObjectNull(helmChartProxyStatusAttrTypes()),
		Conditions:    types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
		LastOperation: recordedOperation(t),
		Timeouts:      timeoutsNullValue(),
	}
}

// storedResourceSet is a capi_cluster_resource_set as stored.
func storedResourceSet(t *testing.T) clusterResourceSetResourceModel {
	t.Helper()
	return clusterResourceSetResourceModel{
		ID:              types.StringValue("capi/addons"),
		Name:            types.StringValue("addons"),
		Namespace:       types.StringValue("capi"),
		Cluster:         clusterRefValue(t, "prod", "capi", nullConnection()),
		ClusterSelector: types.MapNull(types.StringType),
		Strategy:        types.StringValue("ApplyOnce"),
		Manifests: types.ListValueMust(types.StringType, []attr.Value{
			types.StringValue("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\n"),
		}),
		Secrets: types.ListNull(types.StringType),
		Prune:   types.BoolValue(false),
		Wait:    types.ObjectNull(resourceSetWaitAttrTypes()),
		Manifest: types.StringValue(
			"apiVersion: addons.cluster.x-k8s.io/v1beta2\nkind: ClusterResourceSet\n",
		),
		Objects:       types.ListNull(types.ObjectType{AttrTypes: appliedObjectAttrTypes()}),
		Status:        types.ObjectNull(resourceSetStatusAttrTypes()),
		Conditions:    types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
		LastOperation: recordedOperation(t),
		Timeouts:      timeoutsNullValue(),
	}
}

// failingObjectClient makes every connection fail the way an unreachable
// management cluster does.
func failingObjectClient(t *testing.T) {
	t.Helper()
	prev := openObjectClient
	openObjectClient = func(context.Context, types.Object) (*capi.ObjectClient, func(), diag.Diagnostics) {
		var d diag.Diagnostics
		d.AddError("Management cluster connection", "dial tcp 10.0.0.1:6443: connection refused")
		return nil, func() {}, d
	}
	t.Cleanup(func() { openObjectClient = prev })
}

// A failed update saves the prior state with last_operation alone replaced,
// so the failure is in state and the next plan still shows the change.
func TestLifecycle_FailedUpdateKeepsThePriorState(t *testing.T) {
	for _, c := range lifecycleCases() {
		t.Run(c.typeName, func(t *testing.T) {
			ctx := context.Background()
			failingObjectClient(t)
			s := schemaOf(t, c.resource())
			priorRaw := modelRaw(t, s, c.prior(t))
			plannedRaw := modelRaw(t, s, c.planned(t))
			if priorRaw.Equal(plannedRaw) {
				t.Fatal("the planned state must change an input")
			}
			resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s, Raw: plannedRaw}}
			c.resource().Update(ctx, resource.UpdateRequest{
				Plan:  tfsdk.Plan{Schema: s, Raw: plannedRaw},
				State: tfsdk.State{Schema: s, Raw: priorRaw},
			}, resp)
			if !resp.Diagnostics.HasError() {
				t.Fatal("want the connection error")
			}
			prior := tfsdk.State{Schema: s, Raw: priorRaw}
			for name := range s.Attributes {
				if name == "last_operation" {
					continue
				}
				got, want := attrAt(
					t,
					resp.State,
					path.Root(name),
				), attrAt(
					t,
					prior,
					path.Root(name),
				)
				if !got.Equal(want) {
					t.Errorf(
						"%s changed by a failed update: %v, want the prior %v",
						name,
						got,
						want,
					)
				}
			}
			lo := lastOperationOf(t, resp.State)
			if lo.Action.ValueString() != operationUpdate ||
				lo.Outcome.ValueString() != outcomeFailed ||
				lo.Started.IsNull() || lo.Finished.IsNull() {
				t.Errorf("last_operation = %+v, want a finished update/failed", lo)
			}
			var failures []operationFailureModel
			if d := lo.Failures.ElementsAs(ctx, &failures, false); d.HasError() {
				t.Fatal(d)
			}
			if len(failures) != 1 || failures[0].Object.ValueString() != c.subject ||
				failures[0].Reason.ValueString() != "Management cluster connection" ||
				!strings.Contains(failures[0].Message.ValueString(), "connection refused") {
				t.Errorf("failures = %+v, want one naming %q", failures, c.subject)
			}
		})
	}
}

// A failed create saves nothing: there is no object to keep.
func TestLifecycle_FailedCreateSavesNothing(t *testing.T) {
	for _, c := range lifecycleCases() {
		t.Run(c.typeName, func(t *testing.T) {
			ctx := context.Background()
			failingObjectClient(t)
			s := schemaOf(t, c.resource())
			plannedRaw := modelRaw(t, s, c.planned(t))
			null := tftypes.NewValue(s.Type().TerraformType(ctx), nil)
			resp := &resource.CreateResponse{State: tfsdk.State{Schema: s, Raw: null}}
			c.resource().Create(ctx, resource.CreateRequest{
				Config: tfsdk.Config{Schema: s, Raw: configOf(t, s, plannedRaw)},
				Plan:   tfsdk.Plan{Schema: s, Raw: plannedRaw},
			}, resp)
			if !resp.Diagnostics.HasError() {
				t.Fatal("want the connection error")
			}
			if !resp.State.Raw.IsNull() {
				t.Errorf("a failed create saved state: %v", resp.State.Raw)
			}
		})
	}
}

// Every object resource plans its observations as they are in state when
// nothing it renders from changes, and unknown (returned fresh) when
// something does; last_operation is unknown for every update.
func TestLifecycle_PlanRefreshesObservationsOnlyOnChange(t *testing.T) {
	for _, c := range lifecycleCases() {
		t.Run(c.typeName, func(t *testing.T) {
			s := schemaOf(t, c.resource())
			priorRaw := modelRaw(t, s, c.prior(t))
			prior := tfsdk.State{Schema: s, Raw: priorRaw}
			// The planned model has its observations unknown already; the
			// configuration Terraform proposes has them null, which
			// proposedNew takes from the prior state.
			config := configOf(t, s, modelRaw(t, s, c.planned(t)))
			planned := planChange(t, c.typeName, s, priorRaw, config)
			wantUnknown(t, planned, "manifest", "last_operation")
			if c.typeName != "capi_hardware" {
				wantUnknown(t, planned, "status")
			}
			same := configOf(t, s, priorRaw)
			planned = planChange(t, c.typeName, s, priorRaw, same)
			wantCarried(t, planned, prior, "manifest", "status")
		})
	}
}

// configOf is a state as a configuration: every computed-only attribute
// null (Terraform never sends one in a configuration).
func configOf(t *testing.T, s schema.Schema, raw tftypes.Value) tftypes.Value {
	t.Helper()
	ctx := context.Background()
	out, err := tftypes.Transform(
		raw,
		func(p *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
			if len(p.Steps()) != 1 {
				return v, nil
			}
			a, err := s.AttributeAtTerraformPath(ctx, p)
			if err != nil {
				return v, nil //nolint:nilerr // not an attribute: kept
			}
			if a.IsComputed() && !a.IsOptional() {
				return tftypes.NewValue(v.Type(), nil), nil
			}
			return v, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
