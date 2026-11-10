// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// ignitionVersion is the spec of the provider's base config.
const ignitionVersion = "3.4.0"

// k3sBinary is where Ignition puts the k3s binary.
const k3sBinary = "/usr/local/bin/k3s"

// baseK3sArgs are the provider's own `k3s server` arguments: the native
// snapshotter because the live root is overlayfs, on which containerd's
// overlayfs snapshotter cannot stack; no Traefik; a kubeconfig on the node
// any login can read (nothing reads it remotely).
var baseK3sArgs = []string{
	"--disable=traefik",
	"--write-kubeconfig-mode=644",
	"--snapshotter=native",
}

// The subset of the Ignition 3.4.0 config spec the provider writes.
type (
	ignitionConfig struct {
		Ignition ignitionMeta    `json:"ignition"`
		Storage  ignitionStorage `json:"storage"`
		Systemd  ignitionSystemd `json:"systemd"`
	}
	ignitionMeta struct {
		Version string              `json:"version"`
		Config  *ignitionConfigRefs `json:"config,omitempty"`
	}
	ignitionConfigRefs struct {
		Merge []ignitionResource `json:"merge,omitempty"`
	}
	ignitionResource struct {
		Source       string                `json:"source"`
		Verification *ignitionVerification `json:"verification,omitempty"`
	}
	ignitionVerification struct {
		Hash string `json:"hash,omitempty"`
	}
	ignitionStorage struct {
		Files []ignitionFile `json:"files"`
	}
	ignitionFile struct {
		Path      string           `json:"path"`
		Mode      int              `json:"mode"`
		Overwrite bool             `json:"overwrite"`
		Contents  ignitionResource `json:"contents"`
	}
	ignitionSystemd struct {
		Units []ignitionUnit `json:"units"`
	}
	ignitionUnit struct {
		Name     string `json:"name"`
		Enabled  bool   `json:"enabled"`
		Contents string `json:"contents"`
	}
)

// IgnitionOptions is what the live node's Ignition config is built from.
type IgnitionOptions struct {
	// Hostname becomes /etc/hostname (the k3s node name) when set.
	Hostname string
	// Address is added to the API server certificate's SANs.
	Address string
	K3s     K3s
	PKI     *PKI
	// Extra is a user Ignition config merged over the provider's.
	Extra string
}

// dataURL is an Ignition data URL holding b.
func dataURL(b []byte) string {
	return "data:;base64," + base64.StdEncoding.EncodeToString(b)
}

// BuildIgnition returns the live node's Ignition config: the k3s binary
// (fetched by Ignition at boot and verified against its SHA-256), the k3s
// PKI, the hostname and an enabled k3s.service; the extra config, when set,
// is merged over it through ignition.config.merge.
func BuildIgnition(opts IgnitionOptions) ([]byte, error) {
	if opts.PKI == nil {
		return nil, fmt.Errorf("building the Ignition config: no PKI")
	}
	cfg := ignitionConfig{Ignition: ignitionMeta{Version: ignitionVersion}}
	if opts.Extra != "" {
		if err := ValidateIgnition(opts.Extra); err != nil {
			return nil, fmt.Errorf("extra Ignition config: %w", err)
		}
		cfg.Ignition.Config = &ignitionConfigRefs{
			Merge: []ignitionResource{{Source: dataURL([]byte(opts.Extra))}},
		}
	}
	files := []ignitionFile{{
		Path:      k3sBinary,
		Mode:      0o755,
		Overwrite: true,
		Contents: ignitionResource{
			Source:       opts.K3s.URL,
			Verification: &ignitionVerification{Hash: "sha256-" + opts.K3s.SHA256},
		},
	}}
	if opts.Hostname != "" {
		files = append(files, ignitionFile{
			Path:      "/etc/hostname",
			Mode:      0o644,
			Overwrite: true,
			Contents:  ignitionResource{Source: dataURL([]byte(opts.Hostname + "\n"))},
		})
	}
	for _, f := range opts.PKI.Files() {
		files = append(files, ignitionFile{
			Path:      f.Path,
			Mode:      f.Mode,
			Overwrite: true,
			Contents:  ignitionResource{Source: dataURL(f.Data)},
		})
	}
	cfg.Storage.Files = files
	cfg.Systemd.Units = []ignitionUnit{{
		Name:     "k3s.service",
		Enabled:  true,
		Contents: k3sUnit(k3sArgs(opts.Address, opts.K3s.Args)),
	}}
	return json.Marshal(cfg)
}

// k3sArgs is the provider's server arguments, the address as a SAN, then
// the extra ones.
func k3sArgs(address string, extra []string) []string {
	args := append([]string(nil), baseK3sArgs...)
	if address != "" {
		args = append(args, "--tls-san="+address)
	}
	return append(args, extra...)
}

// k3sUnit is k3s.service, after the unit k3s's installer writes.
func k3sUnit(args []string) string {
	quoted := make([]string, 0, len(args))
	for _, a := range args {
		quoted = append(quoted, systemdQuote(a))
	}
	return strings.Join([]string{
		"[Unit]",
		"Description=Lightweight Kubernetes (capi bootstrap)",
		"Documentation=https://k3s.io",
		"Wants=network-online.target",
		"After=network-online.target",
		"",
		"[Service]",
		"Type=notify",
		"ExecStart=" + k3sBinary + " server " + strings.Join(quoted, " "),
		"KillMode=process",
		"Delegate=yes",
		"LimitNOFILE=1048576",
		"LimitNPROC=infinity",
		"LimitCORE=infinity",
		"TasksMax=infinity",
		"TimeoutStartSec=0",
		"Restart=always",
		"RestartSec=5s",
		"",
		"[Install]",
		"WantedBy=multi-user.target",
		"",
	}, "\n")
}

// systemdQuote makes one argument safe on an ExecStart line: specifiers
// and variables are escaped, and an argument with whitespace, quotes or
// backslashes is double-quoted.
func systemdQuote(a string) string {
	a = strings.ReplaceAll(a, "%", "%%")
	a = strings.ReplaceAll(a, "$", "$$")
	if a != "" && !strings.ContainsAny(a, " \t\n\"'\\;") {
		return a
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	return `"` + r.Replace(a) + `"`
}
