// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
)

// testClusterToken is the token every apply in the tests creates.
const testClusterToken = "test-token"

// testClusterEndpoint is the endpoint every import in the tests records.
const testClusterEndpoint = "https://mgmt.test:6443"

// TestMain keeps every plan from reaching a cluster for its warnings: a
// test's derived endpoint answers nothing, and each plan would wait for it.
// The tests of those warnings stub planObjectChanges themselves. Applies
// create no token on a cluster: each gets testClusterToken, and imports
// record it with testClusterEndpoint; no reference's token is probed (the
// tests of the probe restore it with realTokenProbe).
func TestMain(m *testing.M) {
	probeToken = func(context.Context, *rest.Config, clusterRefModel) error { return nil }
	planObjectChanges = func(
		context.Context,
		capi.CreateClusterOptions,
	) (*capi.ObjectClient, []unstructured.Unstructured, error) {
		return nil, nil, errors.New("tests reach no cluster at plan time")
	}
	ensureClusterToken = func(
		context.Context,
		string,
		capi.Stack,
		capi.StackCluster,
	) (string, error) {
		return testClusterToken, nil
	}
	clusterTokenAt = func(context.Context, string, string, string) (string, error) {
		return testClusterToken, nil
	}
	importedRefConnection = func(
		context.Context,
		connectionModel,
		string,
		string,
	) (string, string, string) {
		return testClusterEndpoint, "test-ca", testClusterToken
	}
	os.Exit(m.Run())
}

// realTokenProbe restores the token probe for one test.
func realTokenProbe(t *testing.T) {
	t.Helper()
	prev := probeToken
	probeToken = realProbeToken
	t.Cleanup(func() { probeToken = prev })
}
