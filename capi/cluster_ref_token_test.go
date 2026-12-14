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
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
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
	// objects are the JSON bodies served by URL path, the token Secret's
	// among them.
	objects map[string]string
}

func newTokenServer(t *testing.T) *tokenServer {
	t.Helper()
	s := &tokenServer{objects: map[string]string{
		"/api/v1/namespaces/tinkerbell/secrets/talos-capi-token": `{"kind":"Secret",` +
			`"apiVersion":"v1","metadata":{"name":"talos-capi-token","namespace":"tinkerbell"}}`,
	}}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		revoked := s.revoked
		body, found := s.objects[r.URL.Path]
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if revoked {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure",` +
				`"reason":"Unauthorized","code":401,"message":"Unauthorized"}`))
			return
		}
		if found {
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure",` +
			`"reason":"NotFound","code":404}`))
	}))
	t.Cleanup(s.Close)
	return s
}

// serve adds an object at path.
func (s *tokenServer) serve(path, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[path] = body
}

// serveCAPIDiscovery serves the discovery documents that map
// cluster.x-k8s.io/Cluster (v1beta2) and core Secrets.
func (s *tokenServer) serveCAPIDiscovery() {
	s.serve("/api", `{"kind":"APIVersions","versions":["v1"]}`)
	s.serve("/api/v1", `{"kind":"APIResourceList","groupVersion":"v1","resources":[`+
		`{"name":"secrets","namespaced":true,"kind":"Secret","verbs":["get"]}]}`)
	s.serve("/apis", `{"kind":"APIGroupList","apiVersion":"v1","groups":[`+
		`{"name":"cluster.x-k8s.io","versions":[{"groupVersion":"cluster.x-k8s.io/v1beta2",`+
		`"version":"v1beta2"}],"preferredVersion":{"groupVersion":"cluster.x-k8s.io/v1beta2",`+
		`"version":"v1beta2"}}]}`)
	s.serve("/apis/cluster.x-k8s.io/v1beta2", `{"kind":"APIResourceList",`+
		`"groupVersion":"cluster.x-k8s.io/v1beta2","resources":[`+
		`{"name":"clusters","namespaced":true,"kind":"Cluster","verbs":["get"]}]}`)
}

// authorizations returns the Authorization headers received so far.
func (s *tokenServer) authorizations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.auth...)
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
	for _, want := range []string{"tinkerbell/talos-capi-token", "apply capi_cluster to recreate it", "-target=capi_cluster."} {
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

// A finished self-hosted cluster whose token Secret is gone (revoked) is
// read with no token in its ref, so the next plan recreates it; a Secret
// that still holds the token leaves the ref as it was.
func TestClusterResource_ReadDropsARevokedToken(t *testing.T) {
	stubClusterManager(t, clusterStub{})
	state := selfManagedCluster(t, capi.PhaseReady, "")
	withRootSecrets(t, &state)
	server := newClusterServer(t)
	ctx := context.Background()
	tokenAt := func(live string) types.String {
		t.Helper()
		prev := clusterTokenAt
		clusterTokenAt = func(context.Context, string, string, string) (string, error) {
			return live, nil
		}
		t.Cleanup(func() { clusterTokenAt = prev })
		resp := readCluster(t, server, &state, nil)
		if errs := diagnosticsOf(
			resp.Diagnostics,
			tfprotov6.DiagnosticSeverityError,
		); len(
			errs,
		) != 0 {
			t.Fatal(errs)
		}
		got, ok := server.state(t, resp.NewState)
		if !ok {
			t.Fatal("the cluster left state")
		}
		var token types.String
		if d := got.GetAttribute(ctx, path.Root("ref").AtName("token"), &token); d.HasError() {
			t.Fatal(d)
		}
		return token
	}
	if got := tokenAt(""); !got.IsNull() {
		t.Errorf("ref token after the Secret was deleted = %v, want null", got)
	}
	if got := tokenAt(testClusterToken); got.ValueString() != testClusterToken {
		t.Errorf("ref token with the Secret in place = %v, want it kept", got)
	}
	if got := tokenAt("reissued"); got.ValueString() != "reissued" {
		t.Errorf("ref token after the Secret was re-issued = %v, want the live one", got)
	}
}

// The plan of a finished cluster whose ref lost its token plans the token
// unknown (the apply recreates it) instead of carrying the null over as a
// change of nothing.
func TestClusterResource_ModifyPlan_RecreatesAMissingToken(t *testing.T) {
	state := selfManagedCluster(t, capi.PhaseReady, "")
	withRootSecrets(t, &state)
	ref := objectAttrs(state.Ref)
	attrs := map[string]attr.Value{}
	for k, v := range ref {
		attrs[k] = v
	}
	attrs["token"] = types.StringNull()
	state.Ref = types.ObjectValueMust(clusterRefAttrTypes(), attrs)
	config := state
	planComputedNull = true
	t.Cleanup(func() { planComputedNull = false })
	if diags := planViaServer(t, &state, &config, nil); hasError(diags) {
		t.Fatalf("plan: %+v", diags)
	}
	token, _, err := tftypes.WalkAttributePath(lastPlanned,
		tftypes.NewAttributePath().WithAttributeName("ref").WithAttributeName("token"))
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := token.(tftypes.Value); !ok || v.IsKnown() {
		t.Errorf("planned ref.token = %v, want unknown", token)
	}
}
