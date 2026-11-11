// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-log/tfsdklog"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// providerLogContext is a context with a provider root logger writing JSON
// lines to a file, the way go-plugin's serve path sets one up; the lines
// are returned by the reader.
func providerLogContext(
	t *testing.T,
	level hclog.Level,
) (context.Context, func() []map[string]any) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "provider-*.log")
	if err != nil {
		t.Fatal(err)
	}
	// The root logger's default output is os.Stderr as it is when the
	// logger is built.
	orig := os.Stderr
	os.Stderr = f
	ctx := tfsdklog.NewRootProviderLogger(context.Background(), tfsdklog.WithLevel(level))
	os.Stderr = orig
	return ctx, func() []map[string]any {
		t.Helper()
		data, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		var out []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("not a JSON log line: %s", line)
			}
			out = append(out, m)
		}
		return out
	}
}

// The engine logs through the `engine` subsystem of the provider logger,
// at the line's own level, with the resource, cluster and namespace every
// line carries; a refresh whose management cluster cannot be read logs the
// error the engine tolerated at WARN.
func TestEngineLogger_LinesCarryTheResourceAndCluster(t *testing.T) {
	stubClusterManager(
		t,
		clusterStub{getErr: errors.New("connection refused")},
		capi.WithLogger(newEngineLogger()),
	)
	state := storedExternalCluster(t)
	server := newClusterServer(t)
	ctx, lines := providerLogContext(t, hclog.Info)
	if _, err := server.ReadResource(ctx, &tfprotov6.ReadResourceRequest{
		TypeName:     "capi_cluster",
		CurrentState: server.dv(t, &state),
	}); err != nil {
		t.Fatal(err)
	}
	// The stub's Describe answers, its kubeconfig Secret does not: the
	// manager warns about the Secret and goes on.
	stubClusterManager(t, clusterStub{}, capi.WithLogger(newEngineLogger()))
	if _, err := server.ReadResource(ctx, &tfprotov6.ReadResourceRequest{
		TypeName:     "capi_cluster",
		CurrentState: server.dv(t, &state),
	}); err != nil {
		t.Fatal(err)
	}
	var engine []map[string]any
	for _, l := range lines() {
		if l["@module"] == "provider.engine" {
			engine = append(engine, l)
		}
	}
	if len(engine) == 0 {
		t.Fatalf("no engine lines in %v", lines())
	}
	for _, l := range engine {
		if l["resource"] != "capi_cluster" || l["cluster"] != "dev" || l["namespace"] != "default" {
			t.Errorf("engine line without the RPC's fields: %v", l)
		}
	}
	warned := false
	for _, l := range engine {
		if l["@level"] == "warn" && l["@message"] == "could not retrieve the kubeconfig" &&
			l["error"] != nil {
			warned = true
		}
	}
	if !warned {
		t.Errorf("no WARN for the missing kubeconfig Secret in %v", engine)
	}
}
