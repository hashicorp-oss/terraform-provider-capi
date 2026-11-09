// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"k8s.io/client-go/tools/clientcmd"
)

func kubernetesBlock(t *testing.T, ctx context.Context, m kubernetesConfigModel) types.Object {
	t.Helper()
	obj, d := types.ObjectValueFrom(ctx, kubernetesConfigAttrTypes(), m)
	if d.HasError() {
		t.Fatal(d)
	}
	return obj
}

func nullKubernetesBlock() kubernetesConfigModel {
	return kubernetesConfigModel{
		Host:                  types.StringNull(),
		Username:              types.StringNull(),
		Password:              types.StringNull(),
		Insecure:              types.BoolNull(),
		TLSServerName:         types.StringNull(),
		ClientCertificate:     types.StringNull(),
		ClientKey:             types.StringNull(),
		ClusterCACertificate:  types.StringNull(),
		ConfigPaths:           types.ListNull(types.StringType),
		ConfigPath:            types.StringNull(),
		ConfigContext:         types.StringNull(),
		ConfigContextAuthInfo: types.StringNull(),
		ConfigContextCluster:  types.StringNull(),
		Token:                 types.StringNull(),
		ProxyURL:              types.StringNull(),
	}
}

const twoContextKubeconfig = `apiVersion: v1
kind: Config
current-context: a
clusters:
- name: a
  cluster: {server: https://a:6443}
- name: b
  cluster: {server: https://b:6443}
contexts:
- name: a
  context: {cluster: a, user: a}
- name: b
  context: {cluster: b, user: b}
users:
- name: a
  user: {token: ta}
- name: b
  user: {token: tb}
`

func TestConnectKubernetes(t *testing.T) {
	ctx := context.Background()
	nullBlock := types.ObjectNull(kubernetesConfigAttrTypes())

	// Nothing configured: no connection, and the environment is never read.
	t.Setenv("KUBE_CONFIG_PATH", filepath.Join(t.TempDir(), "ignored"))
	if _, err := connectKubernetes(
		ctx,
		types.StringNull(),
		nullBlock,
	); !errors.Is(
		err,
		errNoKubernetesConnection,
	) {
		t.Fatalf("err = %v", err)
	}

	// Kubeconfig content is written to a private file.
	conn, err := connectKubernetes(ctx, types.StringValue(twoContextKubeconfig), nullBlock)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(conn.KubeconfigPath)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("kubeconfig file: %v %v", st, err)
	}
	cfg, err := clientcmd.LoadFromFile(conn.KubeconfigPath)
	if err != nil || cfg.CurrentContext != "a" ||
		conn.Cluster.KubeconfigPath != conn.KubeconfigPath {
		t.Errorf("written kubeconfig: %+v %v", cfg, err)
	}

	// A config path with a context override is minified to that context.
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(twoContextKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	k := nullKubernetesBlock()
	k.ConfigPath = types.StringValue(path)
	k.ConfigContext = types.StringValue("b")
	conn, err = connectKubernetes(ctx, types.StringNull(), kubernetesBlock(t, ctx, k))
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ = clientcmd.LoadFromFile(conn.KubeconfigPath)
	if cfg.CurrentContext != "b" || len(cfg.Clusters) != 1 ||
		cfg.Clusters["b"].Server != "https://b:6443" ||
		cfg.AuthInfos["b"].Token != "tb" {
		t.Errorf("context override: %+v", cfg)
	}

	// A host with a token builds a kubeconfig from scratch.
	k = nullKubernetesBlock()
	k.Host = types.StringValue("https://10.0.0.160:6443")
	k.Token = types.StringValue("secret")
	k.ClusterCACertificate = types.StringValue(
		"-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----\n",
	)
	conn, err = connectKubernetes(ctx, types.StringNull(), kubernetesBlock(t, ctx, k))
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ = clientcmd.LoadFromFile(conn.KubeconfigPath)
	if c := cfg.Clusters["management"]; c == nil || c.Server != "https://10.0.0.160:6443" ||
		len(c.CertificateAuthorityData) == 0 ||
		cfg.AuthInfos["management"].Token != "secret" {
		t.Errorf("host connection: %+v", cfg)
	}
}
