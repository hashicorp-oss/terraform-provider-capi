// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// tokenRef is a cluster reference to talos in tinkerbell on endpoint, with
// token (null when "").
func tokenRef(t *testing.T, endpoint, ca, token string) types.Object {
	t.Helper()
	tok := types.StringNull()
	if token != "" {
		tok = types.StringValue(token)
	}
	ref, d := types.ObjectValue(clusterRefAttrTypes(), map[string]attr.Value{
		"name":           types.StringValue("talos"),
		"namespace":      types.StringValue("tinkerbell"),
		"endpoint":       types.StringValue(endpoint),
		"ca_certificate": types.StringValue(ca),
		"token":          tok,
	})
	if d.HasError() {
		t.Fatal(d)
	}
	return ref
}

// tokenServer is an API server that serves the talos token Secret to
// authorized callers, records each Authorization header, and refuses
// every request with 401 once revoked.
type tokenServer struct {
	*httptest.Server
	mu      sync.Mutex
	auth    []string
	revoked bool
}

func newTokenServer(t *testing.T) *tokenServer {
	t.Helper()
	s := &tokenServer{}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		revoked := s.revoked
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if revoked {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure",` +
				`"reason":"Unauthorized","code":401,"message":"Unauthorized"}`))
			return
		}
		if r.URL.Path == "/api/v1/namespaces/tinkerbell/secrets/talos-capi-token" {
			_, _ = w.Write([]byte(`{"kind":"Secret","apiVersion":"v1",` +
				`"metadata":{"name":"talos-capi-token","namespace":"tinkerbell"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure",` +
			`"reason":"NotFound","code":404}`))
	}))
	t.Cleanup(s.Close)
	return s
}

// ca is the server's certificate, PEM encoded.
func (s *tokenServer) ca() string {
	return string(pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Bytes: s.Certificate().Raw,
	}))
}

func TestObjectClientFor_UsesTheToken(t *testing.T) {
	realTokenProbe(t)
	s := newTokenServer(t)
	ctx := context.Background()
	client, cleanup, diags := objectClientFor(ctx, tokenRef(t, s.URL, s.ca(), "tok-123"))
	defer cleanup()
	if diags.HasError() {
		t.Fatalf("objectClientFor: %v", diags)
	}
	if client == nil {
		t.Fatal("no client")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.auth) == 0 {
		t.Fatal("the API server saw no request")
	}
	for _, a := range s.auth {
		if a != "Bearer tok-123" {
			t.Errorf("Authorization = %q, want Bearer tok-123", a)
		}
	}
}

// Review Focus 3: a revoked token fails with one diagnostic naming the
// Secret and what recreates it.
func TestObjectClientFor_RevokedTokenNamesTheSecret(t *testing.T) {
	realTokenProbe(t)
	s := newTokenServer(t)
	s.revoked = true
	_, cleanup, diags := objectClientFor(
		context.Background(), tokenRef(t, s.URL, s.ca(), "tok-123"),
	)
	defer cleanup()
	if len(diags) != 1 || !diags.HasError() {
		t.Fatalf("want one error, got %v", diags)
	}
	text := diags[0].Summary() + " " + diags[0].Detail()
	for _, want := range []string{"tinkerbell/talos-capi-token", "apply capi_cluster to recreate it"} {
		if !strings.Contains(text, want) {
			t.Errorf("diagnostic %q does not say %q", text, want)
		}
	}
}

// A reference without a token names what creates it.
func TestObjectClientFor_NoTokenYet(t *testing.T) {
	_, cleanup, diags := objectClientFor(
		context.Background(), tokenRef(t, "https://10.1.40.100:6443", "ca", ""),
	)
	defer cleanup()
	if !diags.HasError() || !strings.Contains(diags[0].Detail(), "Apply capi_cluster") {
		t.Errorf("diags = %v, want an error saying to apply capi_cluster", diags)
	}
}

// B4: the first apply after an import plans the ref known but for the
// token, which that apply creates.
func TestPlannedRef_FirstApplyAfterImport(t *testing.T) {
	ctx := context.Background()
	state := baseModel(t, ctx)
	state.Name = types.StringValue("talos")
	state.Namespace = types.StringValue("tinkerbell")
	state.Management = selfManaged(t, ctx)
	st := nullStatusModel()
	st.Phase = types.StringValue(string(capi.PhaseReady))
	st.Endpoint = types.StringValue("https://10.1.40.100:6443")
	st.CACertificate = types.StringValue("talos-ca")
	state.Status = mustObject(t, ctx, statusAttrTypes(), st)
	ref, d := refValue(ctx, state)
	if d.HasError() {
		t.Fatal(d)
	}
	state.Ref = ref
	if attrs := ref.Attributes(); !attrs["token"].IsNull() {
		t.Fatalf("an imported ref carries a token: %v", attrs["token"])
	}

	plan := *state
	plan.Ref = types.ObjectUnknown(clusterRefAttrTypes())
	got := plannedRef(ctx, state, &plan)
	if got.IsUnknown() || got.IsNull() {
		t.Fatalf("planned ref = %v, want an object", got)
	}
	attrs := got.Attributes()
	for name, want := range map[string]string{
		"name":           "talos",
		"namespace":      "tinkerbell",
		"endpoint":       "https://10.1.40.100:6443",
		"ca_certificate": "talos-ca",
	} {
		if !attrs[name].Equal(types.StringValue(want)) {
			t.Errorf("planned ref %s = %v, want %q", name, attrs[name], want)
		}
	}
	if !attrs["token"].IsUnknown() {
		t.Errorf("planned ref token = %v, want unknown", attrs["token"])
	}

	// Once the token exists, an update that changes nothing it is made of
	// keeps the ref.
	withToken := *state
	withToken.Ref = tokenRef(t, "https://10.1.40.100:6443", "talos-ca", "tok")
	plan.Ref = types.ObjectUnknown(clusterRefAttrTypes())
	if got := plannedRef(ctx, &withToken, &plan); !got.Equal(withToken.Ref) {
		t.Errorf("planned ref = %v, want the prior %v", got, withToken.Ref)
	}
}
