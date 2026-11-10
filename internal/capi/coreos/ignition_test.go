// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// decodeDataURL returns the bytes of an Ignition data URL.
func decodeDataURL(t *testing.T, src string) []byte {
	t.Helper()
	const prefix = "data:;base64,"
	if !strings.HasPrefix(src, prefix) {
		t.Fatalf("not a base64 data URL: %.40q", src)
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(src, prefix))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func buildTestIgnition(t *testing.T, p *PKI, extra string, args ...string) ignitionConfig {
	t.Helper()
	raw, err := BuildIgnition(IgnitionOptions{
		Hostname: "nuc",
		Address:  "10.0.0.50",
		K3s:      K3s{URL: DefaultK3sURL, SHA256: DefaultK3sSHA256, Args: args},
		PKI:      p,
		Extra:    extra,
	})
	if err != nil {
		t.Fatal(err)
	}
	var cfg ignitionConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestBuildIgnition_Files(t *testing.T) {
	p := testPKI(t)
	cfg := buildTestIgnition(t, p, "")
	if cfg.Ignition.Version != "3.4.0" || cfg.Ignition.Config != nil {
		t.Errorf("ignition = %+v", cfg.Ignition)
	}
	files := map[string]ignitionFile{}
	for _, f := range cfg.Storage.Files {
		files[f.Path] = f
	}
	k3s := files["/usr/local/bin/k3s"]
	if k3s.Mode != 0o755 || k3s.Contents.Source != DefaultK3sURL ||
		k3s.Contents.Verification == nil ||
		k3s.Contents.Verification.Hash != "sha256-"+DefaultK3sSHA256 {
		t.Errorf("k3s binary = %+v", k3s)
	}
	if got := decodeDataURL(t, files["/etc/hostname"].Contents.Source); string(got) != "nuc\n" {
		t.Errorf("hostname = %q", got)
	}
	for _, f := range p.Files() {
		got, ok := files[f.Path]
		if !ok {
			t.Errorf("missing %s", f.Path)
			continue
		}
		if got.Mode != f.Mode || !got.Overwrite ||
			!bytes.Equal(decodeDataURL(t, got.Contents.Source), f.Data) {
			t.Errorf("%s: mode %o overwrite %v", f.Path, got.Mode, got.Overwrite)
		}
	}
	if len(files) != len(p.Files())+2 {
		t.Errorf("got %d files: the k3s binary, the hostname and the PKI", len(files))
	}
}

func TestBuildIgnition_Unit(t *testing.T) {
	cfg := buildTestIgnition(t, testPKI(t), "", "--node-label=role=bootstrap", "--kubelet-arg=a b")
	if len(cfg.Systemd.Units) != 1 {
		t.Fatalf("units = %+v", cfg.Systemd.Units)
	}
	u := cfg.Systemd.Units[0]
	if u.Name != "k3s.service" || !u.Enabled {
		t.Errorf("unit = %s enabled=%v", u.Name, u.Enabled)
	}
	for _, want := range []string{
		"Type=notify",
		"Wants=network-online.target",
		"After=network-online.target",
		"ExecStart=/usr/local/bin/k3s server --disable=traefik --write-kubeconfig-mode=644 --snapshotter=native --tls-san=10.0.0.50 --node-label=role=bootstrap \"--kubelet-arg=a b\"\n",
		"KillMode=process",
		"Delegate=yes",
		"LimitNOFILE=1048576",
		"LimitNPROC=infinity",
		"LimitCORE=infinity",
		"TasksMax=infinity",
		"TimeoutStartSec=0",
		"Restart=always",
		"RestartSec=5s",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(u.Contents, want) {
			t.Errorf("unit lacks %q:\n%s", want, u.Contents)
		}
	}
}

func TestBuildIgnition_MergesTheExtraConfig(t *testing.T) {
	extra := `{"ignition":{"version":"3.4.0"},"passwd":{"users":[{"name":"core","sshAuthorizedKeys":["ssh-ed25519 AAAA"]}]}}`
	cfg := buildTestIgnition(t, testPKI(t), extra)
	if cfg.Ignition.Config == nil || len(cfg.Ignition.Config.Merge) != 1 {
		t.Fatalf("config = %+v", cfg.Ignition.Config)
	}
	if got := decodeDataURL(t, cfg.Ignition.Config.Merge[0].Source); string(got) != extra {
		t.Errorf("merged config = %s", got)
	}

	for _, bad := range []string{"{", `{"storage":{}}`, `{"ignition":{"version":"2.2.0"}}`} {
		if _, err := BuildIgnition(IgnitionOptions{PKI: testPKI(t), Extra: bad}); err == nil {
			t.Errorf("extra config %q must be refused", bad)
		}
	}
	if _, err := BuildIgnition(IgnitionOptions{}); err == nil {
		t.Error("a config without a PKI must be refused")
	}
}

func TestSystemdQuote(t *testing.T) {
	for in, want := range map[string]string{
		"--disable=traefik": "--disable=traefik",
		"a b":               `"a b"`,
		`say "hi"`:          `"say \"hi\""`,
		`c:\x`:              `"c:\\x"`,
		"100%":              "100%%",
		"$HOME":             "$$HOME",
		";":                 `";"`,
		"":                  `""`,
	} {
		if got := systemdQuote(in); got != want {
			t.Errorf("systemdQuote(%q) = %s, want %s", in, got, want)
		}
	}
}
