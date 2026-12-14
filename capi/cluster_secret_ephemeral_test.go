// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// secretServer is an API server holding the given Secrets, by
// "<namespace>/<name>", and nothing else.
func secretServer(t *testing.T, secrets map[string]map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var ns, name string
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/"), "/")
		if len(parts) == 3 && parts[1] == "secrets" && r.Method == http.MethodGet {
			ns, name = parts[0], parts[2]
		}
		secret, ok := secrets[ns+"/"+name]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"kind": "Status", "apiVersion": "v1", "status": "Failure",
				"reason": "NotFound", "code": http.StatusNotFound,
				"message": `secrets "` + name + `" not found`,
				"details": map[string]any{"name": name, "kind": "secrets"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(secret)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func secretObject(namespace, name, typ string, data map[string]string) map[string]any {
	encoded := map[string]any{}
	for k, v := range data {
		encoded[k] = base64.StdEncoding.EncodeToString([]byte(v))
	}
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": name, "namespace": namespace},
		"type":       typ,
		"data":       encoded,
	}
}

// openClusterSecret opens capi_cluster_secret for cluster talos in
// tinkerbell on the API server at server.
func openClusterSecret(
	t *testing.T,
	server *httptest.Server,
	purpose string,
) (clusterSecretEphemeralModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	e := NewClusterSecretEphemeralResource()
	schemaResp := &ephemeral.SchemaResponse{}
	e.Schema(ctx, ephemeral.SchemaRequest{}, schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatal(schemaResp.Diagnostics)
	}
	ca := string(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
	)
	typ := schemaResp.Schema.Type().TerraformType(ctx)
	config := tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(typ, nil)}
	if d := config.Set(ctx, &clusterSecretEphemeralModel{
		Cluster: tokenRef(t, server.URL, ca, "test"),
		Purpose: types.StringValue(purpose),
		Name:    types.StringNull(),
		Type:    types.StringNull(),
		Data:    types.MapNull(types.StringType),
	}); d.HasError() {
		t.Fatal(d)
	}
	resp := &ephemeral.OpenResponse{
		Result: tfsdk.EphemeralResultData{
			Schema: schemaResp.Schema,
			Raw:    tftypes.NewValue(typ, nil),
		},
	}
	e.Open(
		ctx,
		ephemeral.OpenRequest{Config: tfsdk.Config{Schema: schemaResp.Schema, Raw: config.Raw}},
		resp,
	)
	var out clusterSecretEphemeralModel
	if !resp.Diagnostics.HasError() {
		if d := resp.Result.Get(ctx, &out); d.HasError() {
			t.Fatal(d)
		}
	}
	return out, resp.Diagnostics
}

// The Secret <cluster>-<purpose> is read from the cluster's namespace, with
// its type and its data decoded.
func TestClusterSecretEphemeral_ReadsTheDecodedSecret(t *testing.T) {
	bundle := "cluster:\n  id: abc\nsecrets:\n  bootstraptoken: x.y\n"
	srv := secretServer(t, map[string]map[string]any{
		"tinkerbell/talos-talos": secretObject(
			"tinkerbell", "talos-talos", "Opaque", map[string]string{"bundle": bundle},
		),
		"tinkerbell/talos-ca": secretObject(
			"tinkerbell", "talos-ca", "cluster.x-k8s.io/secret",
			map[string]string{"tls.crt": "CERT", "tls.key": "KEY"},
		),
	})

	out, d := openClusterSecret(t, srv, "talos")
	if d.HasError() {
		t.Fatal(d)
	}
	if out.Name.ValueString() != "talos-talos" || out.Type.ValueString() != "Opaque" {
		t.Errorf("name %v type %v, want talos-talos Opaque", out.Name, out.Type)
	}
	data := map[string]string{}
	if d := out.Data.ElementsAs(context.Background(), &data, false); d.HasError() {
		t.Fatal(d)
	}
	if len(data) != 1 || data["bundle"] != bundle {
		t.Errorf("data = %v, want the decoded bundle", data)
	}

	out, d = openClusterSecret(t, srv, "ca")
	if d.HasError() {
		t.Fatal(d)
	}
	data = map[string]string{}
	if d := out.Data.ElementsAs(context.Background(), &data, false); d.HasError() {
		t.Fatal(d)
	}
	if out.Type.ValueString() != "cluster.x-k8s.io/secret" || data["tls.crt"] != "CERT" ||
		data["tls.key"] != "KEY" {
		t.Errorf("type %v data %v", out.Type, data)
	}
}

// A missing Secret is an error naming it.
func TestClusterSecretEphemeral_NotFound(t *testing.T) {
	srv := secretServer(t, nil)
	_, d := openClusterSecret(t, srv, "talosconfig")
	if !d.HasError() {
		t.Fatal("want an error for a missing Secret")
	}
	if got := d[0].Detail(); !strings.Contains(got, "tinkerbell/talos-talosconfig") {
		t.Errorf("detail = %q, want the Secret's namespace/name", got)
	}
}

// purpose keeps <cluster>-<purpose> a valid Secret name.
func TestClusterSecretEphemeral_PurposeValidation(t *testing.T) {
	ctx := context.Background()
	schemaResp := &ephemeral.SchemaResponse{}
	NewClusterSecretEphemeralResource().Schema(ctx, ephemeral.SchemaRequest{}, schemaResp)
	attr, ok := schemaResp.Schema.Attributes["purpose"].(interface {
		StringValidators() []validator.String
	})
	if !ok {
		t.Fatal("purpose has no string validators")
	}
	for purpose, valid := range map[string]bool{
		"talos":                 true,
		"talosconfig":           true,
		"apiserver-etcd-client": true,
		"a.b":                   true,
		"":                      false,
		"Talos":                 false,
		"-ca":                   false,
		"ca-":                   false,
		"a..b":                  false,
		"a/b":                   false,
	} {
		var diags diag.Diagnostics
		for _, v := range attr.StringValidators() {
			resp := &validator.StringResponse{}
			v.ValidateString(
				ctx,
				validator.StringRequest{ConfigValue: types.StringValue(purpose)},
				resp,
			)
			diags.Append(resp.Diagnostics...)
		}
		if diags.HasError() == valid {
			t.Errorf("purpose %q: valid = %v, diags %v", purpose, !diags.HasError(), diags)
		}
	}
}

// The Secret is read with the reference's scoped token, on every call.
func TestClusterSecretEphemeral_ThroughTheToken(t *testing.T) {
	s := newTokenServer(t)
	s.serve("/api/v1/namespaces/tinkerbell/secrets/talos-talosconfig", `{"kind":"Secret",`+
		`"apiVersion":"v1","metadata":{"name":"talos-talosconfig","namespace":"tinkerbell"},`+
		`"type":"Opaque","data":{"talosconfig":"`+
		base64.StdEncoding.EncodeToString([]byte("context: talos"))+`"}}`)
	out, d := openClusterSecret(t, s.Server, "talosconfig")
	if d.HasError() {
		t.Fatal(d)
	}
	if out.Name.ValueString() != "talos-talosconfig" {
		t.Errorf("name = %v", out.Name)
	}
	auth := s.authorizations()
	if len(auth) == 0 {
		t.Fatal("the API server saw no request")
	}
	for _, a := range auth {
		if a != "Bearer test" {
			t.Errorf("Authorization = %q, want the reference's token", a)
		}
	}
}
