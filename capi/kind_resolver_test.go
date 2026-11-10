// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// countingResolver serves a fixed catalog and counts the lookups, so a test
// can assert how many times an operation listed the CRDs.
type countingResolver struct {
	catalog *capi.KindCatalog
	calls   int
}

func (r *countingResolver) Kinds(context.Context, *capi.Cluster) (*capi.KindCatalog, error) {
	r.calls++
	return r.catalog, nil
}

// readThroughServer runs ReadResource through the provider server, as
// Terraform does, and returns the refreshed state. The server is where the
// framework applies semantic equality, which a direct Read call skips.
func readThroughServer(
	t *testing.T,
	typeName string,
	s schema.Schema,
	prior tftypes.Value,
) tfsdk.State {
	t.Helper()
	ctx := context.Background()
	typ := s.Type().TerraformType(ctx)
	dv, err := tfprotov6.NewDynamicValue(typ, prior)
	if err != nil {
		t.Fatal(err)
	}
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.ReadResource(ctx, &tfprotov6.ReadResourceRequest{
		TypeName:     typeName,
		CurrentState: &dv,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			t.Fatalf("read: %s: %s", d.Summary, d.Detail)
		}
	}
	raw, err := resp.NewState.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	return tfsdk.State{Schema: s, Raw: raw}
}
