// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/action"
	aschema "github.com/hashicorp/terraform-plugin-framework/action/schema"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	eschema "github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestUpgradeClusterNameToRefJSON(t *testing.T) {
	out, err := upgradeClusterNameToRefJSON(
		[]byte(`{"cluster":"talos","namespace":"tinkerbell","name":"general"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(out, &state); err != nil {
		t.Fatal(err)
	}
	if got := string(
		state["cluster"],
	); got != `{"ca_certificate":null,"endpoint":null,"name":"talos","namespace":"tinkerbell","token":null}` {
		t.Errorf("cluster = %s", got)
	}

	out, err = upgradeClusterNameToRefJSON([]byte(`{"name":"x","namespace":"default"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &state); err != nil {
		t.Fatal(err)
	}
	if got := string(state["cluster"]); got != "null" {
		t.Errorf("absent cluster = %s, want null", got)
	}
}

// dependentResources are the resources built from a cluster.
var dependentResources = map[string]func() resource.Resource{
	"capi_object":               NewObjectResource,
	"capi_helm_chart_proxy":     NewHelmChartProxyResource,
	"capi_cluster_resource_set": NewClusterResourceSetResource,
	"capi_machine_deployment":   NewMachineDeploymentResource,
	"capi_machine_health_check": NewMachineHealthCheckResource,
	"capi_hardware":             NewHardwareResource,
}

func TestDependents_ClusterRefSchema(t *testing.T) {
	ctx := context.Background()
	for name, newResource := range dependentResources {
		t.Run(name, func(t *testing.T) {
			resp := &resource.SchemaResponse{}
			newResource().Schema(ctx, resource.SchemaRequest{}, resp)
			if resp.Diagnostics.HasError() {
				t.Fatal(resp.Diagnostics)
			}
			c, ok := resp.Schema.Attributes["cluster"].(schema.SingleNestedAttribute)
			if !ok || !c.Required {
				t.Fatalf(
					"cluster = %T, want a required SingleNestedAttribute",
					resp.Schema.Attributes["cluster"],
				)
			}
			if tok, ok := c.Attributes["token"].(schema.StringAttribute); !ok || !tok.Sensitive {
				t.Error("cluster.token must be sensitive")
			}
			if resp.Schema.Version < 1 {
				t.Errorf(
					"schema version = %d, want >= 1 (cluster became a reference)",
					resp.Schema.Version,
				)
			}
			if name == "capi_machine_deployment" || name == "capi_machine_health_check" {
				ns, ok := resp.Schema.Attributes["namespace"].(schema.StringAttribute)
				if !ok || ns.Optional || !ns.Computed {
					t.Error("namespace must be computed from cluster.namespace")
				}
			}
		})
	}

	eresp := &ephemeral.SchemaResponse{}
	NewKubeconfigEphemeralResource().Schema(ctx, ephemeral.SchemaRequest{}, eresp)
	if _, ok := eresp.Schema.Attributes["cluster"].(eschema.SingleNestedAttribute); !ok {
		t.Error("ephemeral capi_kubeconfig: cluster must be a reference")
	}
	for _, gone := range []string{"namespace", "secrets", "endpoint"} {
		if _, ok := eresp.Schema.Attributes[gone]; ok {
			t.Errorf("ephemeral capi_kubeconfig: %s moved into cluster", gone)
		}
	}

	dresp := &datasource.SchemaResponse{}
	NewClusterDataSource().Schema(ctx, datasource.SchemaRequest{}, dresp)
	if _, ok := dresp.Schema.Attributes["cluster"].(dschema.SingleNestedAttribute); !ok {
		t.Error("data capi_cluster: cluster must be a reference")
	}
	if _, ok := dresp.Schema.Attributes["name"]; ok {
		t.Error("data capi_cluster: name moved into cluster")
	}

	for name, newAction := range map[string]func() action.Action{
		"capi_pause":             NewPauseAction,
		"capi_resume":            NewResumeAction,
		"capi_remediate_machine": NewRemediateMachineAction,
		"capi_rollout_restart":   NewRolloutRestartAction,
		"capi_move":              NewMoveAction,
	} {
		aresp := &action.SchemaResponse{}
		newAction().Schema(ctx, action.SchemaRequest{}, aresp)
		if _, ok := aresp.Schema.Attributes["cluster"].(aschema.SingleNestedAttribute); !ok {
			t.Errorf("%s: cluster must be a reference", name)
		}
		if _, ok := aresp.Schema.Attributes["from_kubeconfig"]; ok {
			t.Errorf("%s: from_kubeconfig is the cluster reference now", name)
		}
	}
}

// Review Focus 2: a resource planned in the same apply as the capi_cluster
// it builds from sees an unknown reference, and must neither fail on it nor
// try to reach a cluster.
func TestDependents_PlanWithUnknownClusterRef(t *testing.T) {
	ctx := context.Background()
	t.Setenv("KUBE_CONFIG_PATH", filepath.Join(t.TempDir(), "missing"))
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	for name, newResource := range dependentResources {
		t.Run(name, func(t *testing.T) {
			resp := &resource.SchemaResponse{}
			newResource().Schema(ctx, resource.SchemaRequest{}, resp)
			typ, ok := resp.Schema.Type().TerraformType(ctx).(tftypes.Object)
			if !ok {
				t.Fatal("schema type is not an object")
			}
			vals := map[string]tftypes.Value{}
			for k, at := range typ.AttributeTypes {
				vals[k] = tftypes.NewValue(at, nil)
			}
			vals["cluster"] = tftypes.NewValue(typ.AttributeTypes["cluster"], tftypes.UnknownValue)
			config := tftypes.NewValue(typ, vals)
			dv, err := tfprotov6.NewDynamicValue(typ, config)
			if err != nil {
				t.Fatal(err)
			}
			null, _ := tfprotov6.NewDynamicValue(typ, tftypes.NewValue(typ, nil))

			vresp, err := server.ValidateResourceConfig(
				ctx,
				&tfprotov6.ValidateResourceConfigRequest{
					TypeName: name,
					Config:   &dv,
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			presp, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
				TypeName:         name,
				PriorState:       &null,
				ProposedNewState: &dv,
				Config:           &dv,
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range append(vresp.Diagnostics, presp.Diagnostics...) {
				switch d.Summary {
				case "Cluster reference", "Cluster connection", "Management cluster connection":
					t.Errorf("%s: %s", d.Summary, d.Detail)
				}
			}
		})
	}
}

func TestAddonClusterSelector_FromRef(t *testing.T) {
	if got := addonClusterSelector("a", nil); len(got) != 1 || got[clusterNameLabel] != "a" {
		t.Errorf("name only = %v", got)
	}
	got := addonClusterSelector("a", map[string]string{"env": "prod"})
	if len(got) != 1 || got["env"] != "prod" {
		t.Errorf("with a selector = %v, want the selector alone", got)
	}
}

func TestParseNodeGroupImportID(t *testing.T) {
	t.Setenv("KUBE_CONFIG_PATH", "/etc/kube/config")
	ns, cluster, name, conn, err := parseNodeGroupImportID("tinkerbell/talos/general@admin@talos")
	if err != nil {
		t.Fatal(err)
	}
	if ns != "tinkerbell" || cluster != "talos" || name != "general" {
		t.Errorf("parsed %s/%s/%s", ns, cluster, name)
	}
	if got := conn.Kubernetes.Attributes()["config_context"]; got.String() != `"admin@talos"` {
		t.Errorf("context = %s", got)
	}
	if _, _, _, _, err := parseNodeGroupImportID("talos/general"); err == nil {
		t.Error("an ID without a namespace must be refused")
	}
}
