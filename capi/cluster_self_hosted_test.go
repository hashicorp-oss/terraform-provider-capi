// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// selfHostedStub serves a Cluster that declares its endpoint, a management
// connection that finds it managing itself (or not), and its root secrets.
// proven answers the check made through the certificate derived from them.
func selfHostedStub(
	t *testing.T,
	self, proven bool,
	secrets map[string]string,
	readErr error,
) {
	t.Helper()
	spec := directClusterSpec("dev-control-plane", nil)
	spec["controlPlaneEndpoint"] = map[string]any{"host": "10.0.0.100", "port": int64(6443)}
	stubClusterManager(t, clusterStub{spec: spec})
	prevSelf, prevRead := managesItselfAt, readRootSecretsAt
	checks := 0
	managesItselfAt = func(context.Context, string, string, string) (bool, error) {
		// The first check of a Read goes through the connection it read
		// with; a second one proves a credential about to be captured.
		if checks++; checks == 1 {
			return self, nil
		}
		return proven, nil
	}
	readRootSecretsAt = func(
		context.Context, *capi.Manager, string, string, string,
	) (map[string]string, error) {
		return secrets, readErr
	}
	t.Cleanup(func() { managesItselfAt, readRootSecretsAt = prevSelf, prevRead })
}

// readSelfHosted refreshes state and returns the root secrets it holds and
// its ref's connection.
func readSelfHosted(
	t *testing.T,
	state *clusterResourceModel,
) (map[string]string, connectionModel) {
	t.Helper()
	ctx := context.Background()
	server := newClusterServer(t)
	resp := readCluster(t, server, state, nil)
	if errs := diagnosticsOf(resp.Diagnostics, tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Fatal(errs)
	}
	st, ok := server.state(t, resp.NewState)
	if !ok {
		t.Fatal("the resource must stay in state")
	}
	var got clusterResourceModel
	if d := st.Get(ctx, &got); d.HasError() {
		t.Fatal(d)
	}
	secrets, d := providerSecretsFromDynamic(ctx, got.ProviderSecrets)
	if d.HasError() {
		t.Fatal(d)
	}
	_, conn, d := readClusterRef(ctx, got.Ref)
	if d.HasError() {
		t.Fatal(d)
	}
	return secrets, conn
}

// withCaptured gives a stored cluster a captured root credential and the
// endpoint it is used with.
func withCaptured(t *testing.T, state *clusterResourceModel, secrets map[string]string) {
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

// A cluster imported through its own kubeconfig manages itself: a refresh
// captures its root credential, and the ref carries the cluster's declared
// endpoint and those secrets instead of the kubeconfig.
func TestClusterResource_ReadCapturesTheRootCredentialOfAClusterThatManagesItself(t *testing.T) {
	crt, key := testClusterCA(t)
	root := map[string]string{"dev-ca/tls.crt": crt, "dev-ca/tls.key": key}
	selfHostedStub(t, true, true, root, nil)
	state := storedExternalCluster(t)
	secrets, conn := readSelfHosted(t, &state)
	if secrets["dev-ca/tls.crt"] != crt || secrets["dev-ca/tls.key"] != key {
		t.Fatalf("provider_secrets keys = %d, want the root credential", len(secrets))
	}
	if conn.Endpoint.ValueString() != "https://10.0.0.100:6443" ||
		conn.SecretsCluster.ValueString() != "dev" || len(conn.Secrets.Elements()) != 2 {
		t.Errorf("ref.connection = endpoint %v, secrets_cluster %v, %d secrets",
			conn.Endpoint, conn.SecretsCluster, len(conn.Secrets.Elements()))
	}
	if !conn.Kubeconfig.IsNull() || !conn.Kubernetes.IsNull() {
		t.Error("the ref still carries the kubeconfig the cluster was imported with")
	}
	// What the ref carries opens without any kubeconfig file.
	opened, cleanup, err := conn.open(context.Background(), "dev", managesItselfTimeout)
	defer cleanup()
	if err != nil {
		t.Fatal(err)
	}
	if got := currentServer(t, opened.KubeconfigPath); got != "https://10.0.0.100:6443" {
		t.Errorf("server = %q, want the cluster's endpoint", got)
	}
}

// Nothing is captured for a cluster managed from elsewhere, when the read
// of the secrets fails or finds none, or when a certificate derived from
// them does not reach the cluster: the ref keeps the configured connection.
func TestClusterResource_ReadCapturesNothingItCannotProve(t *testing.T) {
	crt, key := testClusterCA(t)
	root := map[string]string{"dev-ca/tls.crt": crt, "dev-ca/tls.key": key}
	for name, stub := range map[string]func(){
		"managed from elsewhere": func() { selfHostedStub(t, false, true, root, nil) },
		"unreadable secrets":     func() { selfHostedStub(t, true, true, nil, errors.New("forbidden")) },
		"no root secrets":        func() { selfHostedStub(t, true, true, nil, nil) },
		"unusable secrets": func() {
			selfHostedStub(t, true, true, map[string]string{"dev-ca/tls.crt": "x"}, nil)
		},
		"unproven": func() { selfHostedStub(t, true, false, root, nil) },
	} {
		stub()
		state := storedExternalCluster(t)
		secrets, conn := readSelfHosted(t, &state)
		if len(secrets) != 0 || !conn.Endpoint.IsNull() || conn.Kubeconfig.IsNull() {
			t.Errorf("%s: %d secrets captured, endpoint %v", name, len(secrets), conn.Endpoint)
		}
	}
}

// A captured credential is used as it is, dropped once the cluster is
// managed from elsewhere, and replaced through the configured connection
// when it no longer opens.
func TestClusterResource_ReadKeepsDropsAndReplacesACapturedCredential(t *testing.T) {
	crt, key := testClusterCA(t)
	root := map[string]string{"dev-ca/tls.crt": crt, "dev-ca/tls.key": key}

	selfHostedStub(t, true, true, nil, errors.New("must not be read again"))
	state := storedExternalCluster(t)
	withCaptured(t, &state, root)
	if secrets, conn := readSelfHosted(t, &state); len(secrets) != 2 || conn.Endpoint.IsNull() {
		t.Errorf("kept: %d secrets, endpoint %v", len(secrets), conn.Endpoint)
	}

	selfHostedStub(t, false, true, root, nil)
	state = storedExternalCluster(t)
	withCaptured(t, &state, root)
	if secrets, conn := readSelfHosted(t, &state); len(secrets) != 0 || conn.Kubeconfig.IsNull() {
		t.Errorf("managed from elsewhere: %d secrets, kubeconfig %v", len(secrets), conn.Kubeconfig)
	}

	selfHostedStub(t, true, true, root, nil)
	state = storedExternalCluster(t)
	withCaptured(t, &state, map[string]string{"dev-ca/tls.crt": "rotated away"})
	secrets, conn := readSelfHosted(t, &state)
	if secrets["dev-ca/tls.key"] != key || conn.Endpoint.IsNull() {
		t.Errorf("replaced: %d secrets, endpoint %v", len(secrets), conn.Endpoint)
	}
}
