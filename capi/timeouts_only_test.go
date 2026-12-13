// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// withTimeouts is a configuration with `timeouts.update` set, and, like a
// configuration that leaves them out, every Optional+Computed top-level
// attribute null when unset is true.
func withTimeouts(
	t *testing.T,
	s schema.Schema,
	config tftypes.Value,
	update string,
	unset bool,
) tftypes.Value {
	t.Helper()
	ctx := context.Background()
	out, err := tftypes.Transform(
		config,
		func(p *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
			if len(p.Steps()) != 1 {
				return v, nil
			}
			if p.Equal(tftypes.NewAttributePath().WithAttributeName("timeouts")) {
				obj, ok := v.Type().(tftypes.Object)
				if !ok {
					t.Fatalf("timeouts is a %s", v.Type())
				}
				members := map[string]tftypes.Value{}
				for name, typ := range obj.AttributeTypes {
					members[name] = tftypes.NewValue(typ, nil)
				}
				members["update"] = tftypes.NewValue(tftypes.String, update)
				return tftypes.NewValue(obj, members), nil
			}
			a, err := s.AttributeAtTerraformPath(ctx, p)
			if err != nil {
				return v, nil //nolint:nilerr // not an attribute: kept
			}
			// Attributes with a default plan that default when left out,
			// which the stored fixtures do not hold: an input change.
			defaulted := p.String() == `AttributeName("namespace")` ||
				p.String() == `AttributeName("unhealthy_node_conditions")` ||
				p.String() == `AttributeName("unhealthy_machine_conditions")`
			if unset && a.IsComputed() && a.IsOptional() && !defaulted {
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

// An update of `timeouts` alone plans nothing else on any object resource:
// every other attribute, last_operation included, is planned as the state
// has it, also when the configuration leaves its Optional+Computed
// attributes to the provider. The update then records the plan without a
// connection: it succeeds on a management cluster that cannot be reached.
func TestTimeoutsOnly_PlansAndAppliesNothingElse(t *testing.T) {
	for _, c := range lifecycleCases() {
		for name, unset := range map[string]bool{"": false, "/computed left unset": true} {
			t.Run(c.typeName+name, func(t *testing.T) {
				ctx := context.Background()
				s := schemaOf(t, c.resource())
				priorRaw := modelRaw(t, s, c.prior(t))
				prior := tfsdk.State{Schema: s, Raw: priorRaw}
				config := withTimeouts(t, s, configOf(t, s, priorRaw), "45m", unset)
				planned := planChange(t, c.typeName, s, priorRaw, config)
				for attrName := range s.Attributes {
					got := attrAt(t, planned, path.Root(attrName))
					want := attrAt(t, prior, path.Root(attrName))
					if attrName == "timeouts" {
						if got.Equal(want) {
							t.Fatal("the plan must carry the new timeouts")
						}
						continue
					}
					if !got.Equal(want) {
						t.Errorf("%s planned %v, want the state's %v", attrName, got, want)
					}
				}

				failingObjectClient(t)
				resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s, Raw: priorRaw}}
				r, ok := c.resource().(resource.ResourceWithConfigure)
				if !ok {
					t.Fatal("not configurable")
				}
				r.Update(ctx, resource.UpdateRequest{
					Plan:  tfsdk.Plan{Schema: s, Raw: planned.Raw},
					State: prior,
				}, resp)
				if resp.Diagnostics.HasError() {
					t.Fatalf("a timeouts-only update must not connect: %v", resp.Diagnostics)
				}
				if !resp.State.Raw.Equal(planned.Raw) {
					t.Errorf("state = %v, want exactly the plan", resp.State.Raw)
				}
			})
		}
	}
}

// A change to an input next to the timeouts is an ordinary update, and an
// unknown the configuration itself carries stays unknown.
func TestTimeoutsOnlyPlan(t *testing.T) {
	typ := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"name":     tftypes.String,
		"version":  tftypes.String,
		"timeouts": tftypes.String,
		"status":   tftypes.String,
	}}
	val := func(name, version, timeouts, status any) tftypes.Value {
		return tftypes.NewValue(typ, map[string]tftypes.Value{
			"name":     tftypes.NewValue(tftypes.String, name),
			"version":  tftypes.NewValue(tftypes.String, version),
			"timeouts": tftypes.NewValue(tftypes.String, timeouts),
			"status":   tftypes.NewValue(tftypes.String, status),
		})
	}
	unknown := tftypes.UnknownValue
	state := val("a", "v1", nil, "Ready")

	kept, only, err := timeoutsOnlyPlan(
		val("a", unknown, "45m", unknown), state, val("a", nil, "45m", nil))
	if err != nil || !only || !kept.Equal(val("a", "v1", "45m", "Ready")) {
		t.Errorf("timeouts alone: only = %v, plan = %v, err = %v", only, kept, err)
	}
	if _, only, _ := timeoutsOnlyPlan(
		val("b", unknown, "45m", unknown), state, val("b", nil, "45m", nil)); only {
		t.Error("an input changed with the timeouts: an ordinary update")
	}
	if _, only, _ := timeoutsOnlyPlan(
		val("a", unknown, "45m", unknown), state, val("a", unknown, "45m", nil)); only {
		t.Error("an unknown from the configuration is an input, not carried over")
	}
	if _, only, _ := timeoutsOnlyPlan(state, state, state); only {
		t.Error("no change is not an update")
	}
}

// capi_cluster too: a finished cluster whose `timeouts` alone change plans
// nothing else, provider_secrets (null on an external cluster, so unknown
// by its own plan modifier) and last_operation included, and the update
// that follows is the one that applies nothing (tuningOnlyUpdate).
func TestTimeoutsOnly_Cluster(t *testing.T) {
	ctx := context.Background()
	stored := storedExternalCluster(t)
	// As an apply stores it: the schema's default, not the fixture's null.
	prior := setAt(
		t,
		ctx,
		clusterState(t, ctx, &stored),
		path.Root("management").AtName("self_managed"),
		types.BoolValue(false),
	)
	s := schemaOf(t, NewClusterResource())
	config := withTimeouts(t, s, configOf(t, s, prior.Raw), "90m", false)
	planned := planChange(t, "capi_cluster", s, prior.Raw, config)
	for name := range s.Attributes {
		got, want := attrAt(t, planned, path.Root(name)), attrAt(t, prior, path.Root(name))
		if name == "timeouts" {
			if got.Equal(want) {
				t.Fatal("the plan must carry the new timeouts")
			}
			continue
		}
		if !got.Equal(want) {
			t.Errorf("%s planned %v, want the state's %v", name, got, want)
		}
	}
	tuning, d := tuningOnlyUpdate(
		ctx,
		resource.UpdateRequest{Plan: tfsdk.Plan(planned), State: prior},
		&stored,
		false,
	)
	if d.HasError() || !tuning {
		t.Errorf("the update must apply nothing: tuning=%v diags=%v", tuning, d)
	}
}

// withClusterAt is config with the value at a path under `cluster` replaced.
func withClusterAt(
	t *testing.T,
	config tftypes.Value,
	value func(tftypes.Type) tftypes.Value,
	steps ...string,
) tftypes.Value {
	t.Helper()
	target := tftypes.NewAttributePath().WithAttributeName("cluster")
	for _, step := range steps {
		target = target.WithAttributeName(step)
	}
	found := false
	out, err := tftypes.Transform(
		config,
		func(p *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
			if !p.Equal(target) {
				return v, nil
			}
			found = true
			return value(v.Type()), nil
		},
	)
	if err != nil || !found {
		t.Fatalf("cluster.%v: found %v, %v", steps, found, err)
	}
	return out
}

func stringAt(s string) func(tftypes.Type) tftypes.Value {
	return func(typ tftypes.Type) tftypes.Value { return tftypes.NewValue(typ, s) }
}

// A change to how the management cluster is reached plans nothing else on
// any object resource and applies nothing: every other attribute,
// last_operation, manifest and status included, is planned as the state has
// it, and the update records the plan on a management cluster that cannot
// be reached.
func TestClusterOnly_PlansAndAppliesNothingElse(t *testing.T) {
	for _, c := range lifecycleCases() {
		t.Run(c.typeName, func(t *testing.T) {
			ctx := context.Background()
			s := schemaOf(t, c.resource())
			priorRaw := modelRaw(t, s, c.prior(t))
			prior := tfsdk.State{Schema: s, Raw: priorRaw}
			config := withClusterAt(
				t,
				configOf(t, s, priorRaw),
				stringAt("apiVersion: v1\nkind: Config\n"),
				"connection", "kubeconfig",
			)
			planned := planChange(t, c.typeName, s, priorRaw, config)
			for attrName := range s.Attributes {
				got := attrAt(t, planned, path.Root(attrName))
				want := attrAt(t, prior, path.Root(attrName))
				if attrName == "cluster" {
					if got.Equal(want) {
						t.Fatal("the plan must carry the new connection")
					}
					continue
				}
				if !got.Equal(want) {
					t.Errorf("%s planned %v, want the state's %v", attrName, got, want)
				}
			}

			failingObjectClient(t)
			resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s, Raw: priorRaw}}
			r, ok := c.resource().(resource.ResourceWithConfigure)
			if !ok {
				t.Fatal("not configurable")
			}
			r.Update(ctx, resource.UpdateRequest{
				Plan:  tfsdk.Plan{Schema: s, Raw: planned.Raw},
				State: prior,
			}, resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("a cluster-only update must not connect: %v", resp.Diagnostics)
			}
			if !resp.State.Raw.Equal(planned.Raw) {
				t.Errorf("state = %v, want exactly the plan", resp.State.Raw)
			}

			unknownAt := func(steps ...string) tftypes.Value {
				return withClusterAt(
					t,
					configOf(t, s, priorRaw),
					func(typ tftypes.Type) tftypes.Value {
						return tftypes.NewValue(typ, tftypes.UnknownValue)
					},
					steps...,
				)
			}
			// B4: a connection not known until apply, under the same name
			// and namespace, is the same cluster (a rotated token).
			planned = planChange(t, c.typeName, s, priorRaw, unknownAt("connection"))
			if attrAt(t, planned, path.Root("last_operation")).IsUnknown() {
				t.Error("an unknown connection to the same cluster must be record-only")
			}
			// A reference unknown as a whole belongs to a cluster being
			// created or replaced: the object has to be applied to it.
			planned = planChange(t, c.typeName, s, priorRaw, unknownAt())
			if !attrAt(t, planned, path.Root("last_operation")).IsUnknown() {
				t.Error("an unknown reference must plan an ordinary update")
			}
		})
	}
}

// capi_object uses only the connection of its cluster reference, so another
// cluster name is recorded like any other change to it.
func TestClusterOnly_ObjectIgnoresTheClusterName(t *testing.T) {
	s := schemaOf(t, NewObjectResource())
	_, model, _ := objectStatePair(t)
	priorRaw := modelRaw(t, s, &model)
	prior := tfsdk.State{Schema: s, Raw: priorRaw}
	config := withClusterAt(t, configOf(t, s, priorRaw), stringAt("another"), "name")
	planned := planChange(t, "capi_object", s, priorRaw, config)
	for attrName := range s.Attributes {
		got, want := attrAt(t, planned, path.Root(attrName)), attrAt(t, prior, path.Root(attrName))
		if attrName != "cluster" && !got.Equal(want) {
			t.Errorf("%s planned %v, want the state's %v", attrName, got, want)
		}
	}
}

// refPlan builds values of a resource with a v7-shaped cluster reference.
func refPlan() (func(name, namespace, token any, timeouts, status any) tftypes.Value, tftypes.Object) {
	ref := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"name":           tftypes.String,
		"namespace":      tftypes.String,
		"endpoint":       tftypes.String,
		"ca_certificate": tftypes.String,
		"token":          tftypes.String,
	}}
	typ := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"cluster":  ref,
		"timeouts": tftypes.String,
		"status":   tftypes.String,
	}}
	return func(name, namespace, token any, timeouts, status any) tftypes.Value {
		return tftypes.NewValue(typ, map[string]tftypes.Value{
			"cluster": tftypes.NewValue(ref, map[string]tftypes.Value{
				"name":           tftypes.NewValue(tftypes.String, name),
				"namespace":      tftypes.NewValue(tftypes.String, namespace),
				"endpoint":       tftypes.NewValue(tftypes.String, "https://10.1.40.10:6443"),
				"ca_certificate": tftypes.NewValue(tftypes.String, "ca"),
				"token":          tftypes.NewValue(tftypes.String, token),
			}),
			"timeouts": tftypes.NewValue(tftypes.String, timeouts),
			"status":   tftypes.NewValue(tftypes.String, status),
		})
	}, ref
}

// B4: capi_cluster plans its ref with only the token unknown on an update;
// a pool whose ref changes in that alone is the same cluster, recorded.
func TestTimeoutsOnlyPlan_TokenRotationIsRecordOnly(t *testing.T) {
	val, _ := refPlan()
	unknown := tftypes.UnknownValue
	state := val("talos", "tinkerbell", "a", nil, "Ready")
	config := val("talos", "tinkerbell", unknown, nil, nil)
	kept, only, err := timeoutsOnlyPlan(
		val("talos", "tinkerbell", unknown, nil, unknown), state, config)
	if err != nil || !only {
		t.Fatalf("a rotated token: only = %v, err = %v", only, err)
	}
	if want := val("talos", "tinkerbell", unknown, nil, "Ready"); !kept.Equal(want) {
		t.Errorf("plan = %v, want the state's status and the unknown token", kept)
	}
}

func TestTimeoutsOnlyPlan_UnknownNameStillApplies(t *testing.T) {
	val, ref := refPlan()
	unknown := tftypes.UnknownValue
	state := val("talos", "tinkerbell", "a", nil, "Ready")
	if _, only, _ := timeoutsOnlyPlan(
		val(unknown, "tinkerbell", unknown, nil, unknown), state,
		val(unknown, "tinkerbell", unknown, nil, nil)); only {
		t.Error("an unknown name is a cluster being created: an ordinary update")
	}
	if _, only, _ := timeoutsOnlyPlan(
		val("talos", unknown, unknown, nil, unknown), state,
		val("talos", unknown, unknown, nil, nil)); only {
		t.Error("an unknown namespace is a cluster being created: an ordinary update")
	}
	// A replaced capi_cluster plans its whole ref unknown.
	whole := func(status any) tftypes.Value {
		typ, _ := state.Type().(tftypes.Object)
		return tftypes.NewValue(typ, map[string]tftypes.Value{
			"cluster":  tftypes.NewValue(ref, unknown),
			"timeouts": tftypes.NewValue(tftypes.String, nil),
			"status":   tftypes.NewValue(tftypes.String, status),
		})
	}
	if _, only, _ := timeoutsOnlyPlan(whole(unknown), state, whole(nil)); only {
		t.Error("a wholly unknown ref is a cluster being replaced: an ordinary update")
	}
}

// B4 on the pool itself: an update whose cluster reference changes in its
// connection alone records the plan without reaching the cluster.
func TestNodePool_ConnectionChangeRecordsWithoutConnecting(t *testing.T) {
	ctx := context.Background()
	s := schemaOf(t, NewNodePoolResource())
	prior := nullNodePoolModel()
	prior.ID = types.StringValue("tinkerbell/talos/amd64")
	prior.Name = types.StringValue("amd64")
	prior.Class = types.StringValue("amd64")
	prior.ObjectName = types.StringValue("talos-amd64-abcde")
	prior.Cluster = clusterRefValue(t, "talos", "tinkerbell", connectionModel{
		Kubeconfig:     types.StringValue("old"),
		Kubernetes:     types.ObjectNull(kubernetesConfigAttrTypes()),
		Endpoint:       types.StringNull(),
		Secrets:        types.MapNull(types.StringType),
		SecretsCluster: types.StringNull(),
	})
	planned := prior
	planned.Cluster = clusterRefValue(t, "talos", "tinkerbell", connectionModel{
		Kubeconfig:     types.StringValue("rotated"),
		Kubernetes:     types.ObjectNull(kubernetesConfigAttrTypes()),
		Endpoint:       types.StringNull(),
		Secrets:        types.MapNull(types.StringType),
		SecretsCluster: types.StringNull(),
	})
	priorRaw, plannedRaw := modelRaw(t, s, &prior), modelRaw(t, s, &planned)
	failingObjectClient(t)
	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s, Raw: priorRaw}}
	(&nodePoolResource{}).Update(ctx, resource.UpdateRequest{
		Config: tfsdk.Config{Schema: s, Raw: plannedRaw},
		Plan:   tfsdk.Plan{Schema: s, Raw: plannedRaw},
		State:  tfsdk.State{Schema: s, Raw: priorRaw},
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("a connection-only update must not connect: %v", resp.Diagnostics)
	}
	if !resp.State.Raw.Equal(plannedRaw) {
		t.Errorf("state = %v, want exactly the plan", resp.State.Raw)
	}
}
