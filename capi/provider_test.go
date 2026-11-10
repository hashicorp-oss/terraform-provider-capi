// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

// testAccProtoV6ProviderFactories is used to instantiate a provider during acceptance testing.
// The factory function is called for each Terraform CLI command to create a provider
// server that the CLI can connect to and interact with.
var testAccProtoV6ProviderFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"capi": providerserver.NewProtocol6WithError(New("test")()),
}

// testAccKubeconfigEnv names the kubeconfig of the management cluster the
// acceptance tests run against. It is the variable imports read too, so an
// ImportState step reaches the same cluster. Nothing is stumbled into: with
// it unset, or naming no file, every acceptance test skips.
const testAccKubeconfigEnv = "KUBE_CONFIG_PATH"

// testAccKubeconfig is the kubeconfig path the acceptance tests use, "" when
// none is configured or the file does not exist.
func testAccKubeconfig() string {
	p := os.Getenv(testAccKubeconfigEnv)
	if p == "" {
		return ""
	}
	expanded, err := expandHome(p)
	if err != nil {
		return ""
	}
	if info, err := os.Stat(expanded); err != nil || info.IsDir() {
		return ""
	}
	return expanded
}

// testAccPreCheck skips an acceptance test that has no management cluster to
// run against, so `TF_ACC=1 make testacc` on a machine without one reports
// skipped tests instead of failing in Create.
func testAccPreCheck(t *testing.T) {
	t.Helper()
	if testAccKubeconfig() == "" {
		t.Skipf(
			"set %s to the kubeconfig of a management cluster with the docker and kubeadm providers installed",
			testAccKubeconfigEnv,
		)
	}
}

func TestAccPreCheck_SkipsWithoutKubeconfig(t *testing.T) {
	existing := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(existing, []byte("apiVersion: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		env  string
		skip bool
	}{
		{name: "unset", env: "", skip: true},
		{name: "missing file", env: filepath.Join(t.TempDir(), "missing"), skip: true},
		{name: "directory", env: t.TempDir(), skip: true},
		{name: "existing file", env: existing, skip: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(testAccKubeconfigEnv, tc.env)
			var skipped bool
			t.Run("precheck", func(t *testing.T) {
				defer func() { skipped = t.Skipped() }()
				testAccPreCheck(t)
			})
			if skipped != tc.skip {
				t.Errorf("skipped = %v, want %v", skipped, tc.skip)
			}
			if !tc.skip {
				if got := testAccKubeconfig(); got != existing {
					t.Errorf("testAccKubeconfig() = %q, want %q", got, existing)
				}
				if cfg := testAccClusterResourceConfig("x"); !strings.Contains(cfg, existing) {
					t.Errorf("acceptance config does not name %s:\n%s", existing, cfg)
				}
			}
		})
	}
}

func TestProviderSchema_NoConnection(t *testing.T) {
	resp := &provider.SchemaResponse{}
	New("test")().Schema(context.Background(), provider.SchemaRequest{}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if n := len(resp.Schema.Attributes); n != 0 {
		t.Errorf(
			"provider schema has %d attributes, want none: every resource names its cluster",
			n,
		)
	}
}
