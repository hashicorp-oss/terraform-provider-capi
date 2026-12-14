// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

// withCaptured gives a stored cluster a captured root credential and the
// endpoint it is used with.
func withCaptured(t *testing.T, state *clusterV6Model, secrets map[string]string) {
	t.Helper()
	ctx := context.Background()
	var status statusModel
	if d := state.Status.As(ctx, &status, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatal(d)
	}
	status.Endpoint = types.StringValue("https://10.0.0.100:6443")
	state.Status = mustObject(t, ctx, statusAttrTypes(), status)
	v, d := providerSecretsToDynamic(ctx, secrets)
	if d.HasError() {
		t.Fatal(d)
	}
	state.ProviderSecrets = v
}
