// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func testClusterCA(t *testing.T) (certPEM, keyPEM string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kubernetes"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(240 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(
			pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		), string(
			pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		)
}

// openKubeconfig opens capi_kubeconfig for talos in tinkerbell on s with
// token.
func openKubeconfig(
	t *testing.T,
	s *tokenServer,
	token string,
) (kubeconfigEphemeralModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	e := NewKubeconfigEphemeralResource()
	schemaResp := &ephemeral.SchemaResponse{}
	e.Schema(ctx, ephemeral.SchemaRequest{}, schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatal(schemaResp.Diagnostics)
	}
	typ := schemaResp.Schema.Type().TerraformType(ctx)
	cfg := tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(typ, nil)}
	if d := cfg.Set(ctx, &kubeconfigEphemeralModel{
		Cluster:              tokenRef(t, s.URL, s.ca(), token),
		Raw:                  types.StringNull(),
		Host:                 types.StringNull(),
		ClusterCACertificate: types.StringNull(),
		ClientCertificate:    types.StringNull(),
		ClientKey:            types.StringNull(),
		Token:                types.StringNull(),
	}); d.HasError() {
		t.Fatal(d)
	}
	resp := &ephemeral.OpenResponse{
		Result: tfsdk.EphemeralResultData{
			Schema: schemaResp.Schema,
			Raw:    tftypes.NewValue(typ, nil),
		},
	}
	e.Open(ctx, ephemeral.OpenRequest{
		Config: tfsdk.Config{Schema: schemaResp.Schema, Raw: cfg.Raw},
	}, resp)
	var out kubeconfigEphemeralModel
	if !resp.Diagnostics.HasError() {
		if d := resp.Result.Get(ctx, &out); d.HasError() {
			t.Fatal(d)
		}
	}
	return out, resp.Diagnostics
}

// The kubeconfig Cluster API writes is read from <name>-kubeconfig with the
// reference's token, and every output comes from it.
func TestKubeconfigEphemeral_ReadsTheSecretThroughTheToken(t *testing.T) {
	s := newTokenServer(t)
	b64 := func(v string) string { return base64.StdEncoding.EncodeToString([]byte(v)) }
	kubeconfig := "apiVersion: v1\nkind: Config\nclusters:\n- name: talos\n  cluster:\n" +
		"    server: https://10.1.40.100:6443\n    certificate-authority-data: " + b64("CA") + "\n" +
		"users:\n- name: admin\n  user:\n    client-certificate-data: " + b64("CERT") + "\n" +
		"    client-key-data: " + b64("KEY") + "\n" +
		"contexts:\n- name: admin@talos\n  context:\n    cluster: talos\n    user: admin\n" +
		"current-context: admin@talos\n"
	s.serve("/api/v1/namespaces/tinkerbell/secrets/talos-kubeconfig", `{"kind":"Secret",`+
		`"apiVersion":"v1","metadata":{"name":"talos-kubeconfig","namespace":"tinkerbell"},`+
		`"data":{"value":"`+b64(kubeconfig)+`"}}`)

	out, d := openKubeconfig(t, s, "tok-123")
	if d.HasError() {
		t.Fatal(d)
	}
	if out.Raw.ValueString() != kubeconfig ||
		out.Host.ValueString() != "https://10.1.40.100:6443" ||
		out.ClusterCACertificate.ValueString() != "CA" ||
		out.ClientCertificate.ValueString() != "CERT" ||
		out.ClientKey.ValueString() != "KEY" ||
		!out.Token.IsNull() {
		t.Errorf("outputs = host %v ca %v cert %v key %v token %v",
			out.Host, out.ClusterCACertificate, out.ClientCertificate, out.ClientKey, out.Token)
	}
	for _, a := range s.authorizations() {
		if a != "Bearer tok-123" {
			t.Errorf("Authorization = %q, want the reference's token on every call", a)
		}
	}
}

// Before Cluster API writes <name>-kubeconfig, the error names the Secret
// and the cluster's phase (Review Focus 5).
func TestKubeconfigEphemeral_MissingSecretNamesIt(t *testing.T) {
	s := newTokenServer(t)
	s.serveCAPIDiscovery()
	s.serve("/apis/cluster.x-k8s.io/v1beta2/namespaces/tinkerbell/clusters/talos",
		`{"apiVersion":"cluster.x-k8s.io/v1beta2","kind":"Cluster",`+
			`"metadata":{"name":"talos","namespace":"tinkerbell"},"status":{"phase":"Provisioning"}}`)
	_, d := openKubeconfig(t, s, "tok-123")
	if !d.HasError() {
		t.Fatal("want an error for a missing kubeconfig Secret")
	}
	got := d[0].Detail()
	if !strings.Contains(got, "tinkerbell/talos-kubeconfig") ||
		!strings.Contains(got, "Provisioning") {
		t.Errorf("detail = %q, want the Secret and the cluster's phase", got)
	}

	// No Cluster at all: the error says so instead of a phase.
	s = newTokenServer(t)
	s.serveCAPIDiscovery()
	_, d = openKubeconfig(t, s, "tok-123")
	if !d.HasError() || !strings.Contains(d[0].Detail(), "tinkerbell/talos-kubeconfig") ||
		!strings.Contains(d[0].Detail(), "Cluster tinkerbell/talos does not exist") {
		t.Errorf("diags = %v, want the Secret and the missing Cluster named", d)
	}
}
