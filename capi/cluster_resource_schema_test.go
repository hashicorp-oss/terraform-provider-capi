// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

// The provider server builds every schema when it starts: capi_cluster's v7
// schema starts, carries the design §5.1 attributes and nothing of v6's
// observations.
func TestClusterSchemaV7_StartsAndValidates(t *testing.T) {
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.GetProviderSchema(
		context.Background(),
		&tfprotov6.GetProviderSchemaRequest{},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("%s: %s", d.Summary, d.Detail)
		}
	}
	s, ok := resp.ResourceSchemas["capi_cluster"]
	if !ok {
		t.Fatal("capi_cluster is not registered")
	}
	if s.Version != 7 {
		t.Errorf("schema version %d, want 7", s.Version)
	}
	var names []string
	byName := map[string]*tfprotov6.SchemaAttribute{}
	for _, a := range s.Block.Attributes {
		names = append(names, a.Name)
		byName[a.Name] = a
	}
	slices.Sort(names)
	want := []string{
		"addresses", "bootstrap", "ca_certificate", "cni",
		"control_plane", "deletion_protection", "endpoint", "id", "kubernetes_version",
		"management", "manifests", "name", "namespace", "network", "overrides", "phase",
		"provider_secrets", "providers", "ref", "stack", "timeouts",
	}
	if !slices.Equal(names, want) {
		t.Errorf("attributes =\n%v\nwant\n%v", names, want)
	}
	if a := byName["stack"]; a == nil || !a.Required {
		t.Error("stack is not required")
	}
	if a := byName["control_plane"]; a == nil || !a.Required {
		t.Error("control_plane is not required")
	}
	for _, computed := range []string{"id", "endpoint", "ca_certificate", "phase", "ref", "provider_secrets"} {
		if a := byName[computed]; a == nil || !a.Computed || a.Optional || a.Required {
			t.Errorf("%s is not computed only", computed)
		}
	}
	if a := byName["provider_secrets"]; a == nil || !a.Sensitive {
		t.Error("provider_secrets is not sensitive")
	}
	nested := func(a *tfprotov6.SchemaAttribute, name string) *tfprotov6.SchemaAttribute {
		t.Helper()
		if a == nil || a.NestedType == nil {
			t.Fatalf("%s has no nested attributes", name)
		}
		for _, c := range a.NestedType.Attributes {
			if c.Name == name {
				return c
			}
		}
		t.Fatalf("no %s", name)
		return nil
	}
	machines := nested(byName["control_plane"], "machines")
	if bmc := nested(machines, "bmc"); nested(bmc, "password_wo").WriteOnly != true {
		t.Error("control_plane.machines.bmc.password_wo is not write-only")
	}
	coreos := nested(byName["bootstrap"], "coreos")
	if nested(nested(coreos, "machine"), "name") == nil {
		t.Error("bootstrap.coreos.machine has no name")
	}
	if nested(nested(coreos, "machine"), "bmc") == nil {
		t.Error("bootstrap.coreos.machine has no bmc")
	}
	talos := nested(nested(byName["stack"], "tinkerbell_talos"), "talos")
	for _, n := range []string{"version", "image", "config_patches"} {
		nested(talos, n)
	}
	for _, n := range []string{"core", "infrastructure", "bootstrap", "control_plane", "ipam", "addon"} {
		nested(byName["providers"], n)
	}
}

// Every older schema refuses with the remove-and-import path: schema 7
// renders a typed stack that no earlier state records.
func TestClusterUpgrade_V6Refuses(t *testing.T) {
	upgraders := (&clusterResource{}).UpgradeState(context.Background())
	for v := int64(0); v <= 6; v++ {
		u, ok := upgraders[v]
		if !ok {
			t.Errorf("no upgrader for schema %d", v)
			continue
		}
		resp := &resource.UpgradeStateResponse{}
		u.StateUpgrader(context.Background(), resource.UpgradeStateRequest{
			RawState: &tfprotov6.RawState{
				JSON: []byte(`{"name":"talos","namespace":"tinkerbell","id":"tinkerbell/talos"}`),
			},
		}, resp)
		if !resp.Diagnostics.HasError() {
			t.Errorf("schema %d upgraded", v)
			continue
		}
		detail := resp.Diagnostics.Errors()[0].Detail()
		for _, want := range []string{
			fmt.Sprintf("schema-%d state", v),
			"terraform state rm",
			"terraform import",
			"tinkerbell/talos@<context>",
		} {
			if !strings.Contains(detail, want) {
				t.Errorf("schema %d: %q does not say %q", v, detail, want)
			}
		}
	}
}

// currentSchema is capi_cluster's schema.
func currentSchema(t *testing.T, ctx context.Context) schema.Schema {
	t.Helper()
	resp := &resource.SchemaResponse{}
	NewClusterResource().Schema(ctx, resource.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	return resp.Schema
}
