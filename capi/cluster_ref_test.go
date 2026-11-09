// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/client-go/tools/clientcmd"
)

// nullConnection is a connection with every field null.
func nullConnection() connectionModel {
	return connectionModel{
		Kubeconfig:     types.StringNull(),
		Kubernetes:     types.ObjectNull(kubernetesConfigAttrTypes()),
		Endpoint:       types.StringNull(),
		Secrets:        types.MapNull(types.StringType),
		SecretsCluster: types.StringNull(),
	}
}

func connectionValue(t *testing.T, c connectionModel) types.Object {
	t.Helper()
	obj, d := types.ObjectValueFrom(context.Background(), connectionAttrTypes(), c)
	if d.HasError() {
		t.Fatal(d)
	}
	return obj
}

func clusterRefValue(t *testing.T, name, namespace string, c connectionModel) types.Object {
	t.Helper()
	obj, d := types.ObjectValueFrom(context.Background(), clusterRefAttrTypes(), clusterRefModel{
		Name:       types.StringValue(name),
		Namespace:  types.StringValue(namespace),
		Connection: connectionValue(t, c),
	})
	if d.HasError() {
		t.Fatal(d)
	}
	return obj
}

func currentServer(t *testing.T, path string) string {
	t.Helper()
	cfg, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, ok := cfg.Contexts[cfg.CurrentContext]
	if !ok {
		t.Fatalf("no current context in %s", path)
	}
	return cfg.Clusters[ctx.Cluster].Server
}

func TestConnectionOpen_Kubeconfig(t *testing.T) {
	c := nullConnection()
	c.Kubeconfig = types.StringValue(twoContextKubeconfig)
	conn, cleanup, err := c.open(context.Background(), "prod", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if got := currentServer(t, conn.KubeconfigPath); got != "https://a:6443" {
		t.Errorf("server = %q, want the current context's https://a:6443", got)
	}
}

func TestConnectionOpen_KubernetesContext(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(file, []byte(twoContextKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	k := nullKubernetesBlock()
	k.ConfigPath = types.StringValue(file)
	k.ConfigContext = types.StringValue("b")
	c := nullConnection()
	c.Kubernetes = kubernetesBlock(t, ctx, k)
	conn, cleanup, err := c.open(ctx, "prod", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if got := currentServer(t, conn.KubeconfigPath); got != "https://b:6443" {
		t.Errorf("server = %q, want context b's https://b:6443", got)
	}
}

func TestConnectionOpen_DerivedFromSecrets(t *testing.T) {
	crt, key := testClusterCA(t)
	secrets, d := types.MapValueFrom(context.Background(), types.StringType, map[string]string{
		"prod-ca/tls.crt": crt,
		"prod-ca/tls.key": key,
	})
	if d.HasError() {
		t.Fatal(d)
	}
	c := nullConnection()
	c.Secrets = secrets
	c.Endpoint = types.StringValue("https://10.0.0.1:6443")

	conn, cleanup, err := c.open(context.Background(), "prod", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(conn.KubeconfigPath)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := capi.ParseKubeconfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Server != "https://10.0.0.1:6443" {
		t.Errorf("server = %q", parsed.Server)
	}
	block, _ := pem.Decode(parsed.ClientCertificateData)
	if block == nil {
		t.Fatal("no client certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(crt))
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Errorf("client certificate not signed by the cluster CA: %v", err)
	}

	cleanup()
	if _, err := os.Stat(conn.KubeconfigPath); !os.IsNotExist(err) {
		t.Errorf("cleanup left %s behind (err %v)", conn.KubeconfigPath, err)
	}
}

func TestConnectionOpen_Nothing(t *testing.T) {
	_, cleanup, err := nullConnection().open(context.Background(), "prod", time.Hour)
	if err == nil || !strings.Contains(err.Error(), "names no cluster") {
		t.Fatalf("err = %v, want one naming the missing connection", err)
	}
	if cleanup == nil {
		t.Fatal("cleanup must never be nil")
	}
	cleanup()
}

func TestReadClusterRef_Unknown(t *testing.T) {
	_, _, d := readClusterRef(context.Background(), types.ObjectUnknown(clusterRefAttrTypes()))
	if !d.HasError() || !strings.Contains(d.Errors()[0].Detail(), "not known yet") {
		t.Fatalf("diagnostics = %v, want 'cluster reference is not known yet'", d)
	}

	unknownConn, diags := types.ObjectValue(clusterRefAttrTypes(), map[string]attr.Value{
		"name":       types.StringValue("prod"),
		"namespace":  types.StringValue("default"),
		"connection": types.ObjectUnknown(connectionAttrTypes()),
	})
	if diags.HasError() {
		t.Fatal(diags)
	}
	_, _, d = readClusterRef(context.Background(), unknownConn)
	if !d.HasError() {
		t.Fatal("an unknown connection must be an error")
	}
}

func TestClusterRefRequiresReplace(t *testing.T) {
	ctx := context.Background()
	withKubeconfig := func(content string) connectionModel {
		c := nullConnection()
		c.Kubeconfig = types.StringValue(content)
		return c
	}
	state := clusterRefValue(t, "prod", "default", withKubeconfig("a"))
	cases := map[string]struct {
		plan types.Object
		want bool
	}{
		"same":            {clusterRefValue(t, "prod", "default", withKubeconfig("a")), false},
		"connection only": {clusterRefValue(t, "prod", "default", withKubeconfig("b")), false},
		"name":            {clusterRefValue(t, "staging", "default", withKubeconfig("a")), true},
		"namespace":       {clusterRefValue(t, "prod", "capi", withKubeconfig("a")), true},
		"unknown":         {types.ObjectUnknown(clusterRefAttrTypes()), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := planmodifier.ObjectRequest{
				Path:        path.Root("cluster"),
				StateValue:  state,
				PlanValue:   tc.plan,
				ConfigValue: tc.plan,
			}
			resp := &planmodifier.ObjectResponse{PlanValue: tc.plan}
			clusterRefRequiresReplace().PlanModifyObject(ctx, req, resp)
			if resp.RequiresReplace != tc.want {
				t.Errorf("RequiresReplace = %v, want %v", resp.RequiresReplace, tc.want)
			}
		})
	}
}

func TestSplitImportConnection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	explicit := filepath.Join(t.TempDir(), "kube.yaml")

	cases := []struct {
		name, id, env       string
		rest, path, context string
	}{
		{"no suffix", "tinkerbell/talos", explicit, "tinkerbell/talos", explicit, ""},
		{
			"context with @",
			"tinkerbell/talos@admin@talos",
			explicit,
			"tinkerbell/talos",
			explicit,
			"admin@talos",
		},
		{
			"object id",
			"TinkerbellHardware:tinkerbell/nuc@ctx",
			explicit,
			"TinkerbellHardware:tinkerbell/nuc",
			explicit,
			"ctx",
		},
		{"home fallback", "talos@ctx", "", "talos", filepath.Join(home, ".kube", "config"), "ctx"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KUBE_CONFIG_PATH", tc.env)
			rest, conn, err := splitImportConnection(tc.id)
			if err != nil {
				t.Fatal(err)
			}
			if rest != tc.rest {
				t.Errorf("rest = %q, want %q", rest, tc.rest)
			}
			if !conn.Kubeconfig.IsNull() || !conn.Endpoint.IsNull() || !conn.Secrets.IsNull() {
				t.Error("only kubernetes may be set")
			}
			var k kubernetesConfigModel
			if d := conn.Kubernetes.As(
				context.Background(),
				&k,
				basetypes.ObjectAsOptions{},
			); d.HasError() {
				t.Fatal(d)
			}
			if k.ConfigPath.ValueString() != tc.path {
				t.Errorf("config_path = %q, want %q", k.ConfigPath.ValueString(), tc.path)
			}
			if tc.context == "" {
				if !k.ConfigContext.IsNull() {
					t.Errorf("config_context = %q, want null", k.ConfigContext.ValueString())
				}
			} else if k.ConfigContext.ValueString() != tc.context {
				t.Errorf("config_context = %q, want %q", k.ConfigContext.ValueString(), tc.context)
			}
		})
	}
}
