// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

// Package coreos implements capi.Bootstrapper for a disposable bootstrap
// node booted through its BMC from the stock Fedora CoreOS live ISO, which
// the provider customizes in pure Go: an Ignition config that runs k3s
// entirely from RAM with certificate authorities the provider generated,
// and the kernel arguments coreos.liveiso.fromram and enforcing=0. The node
// is reached over the Kubernetes API with those credentials only; there is
// no SSH. It hosts the management cluster until CAPI pivots to the workload
// cluster; then it is powered off. Nothing is ever written to its disk.
package coreos

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/bmc"
)

// Defaults applied by Config.withDefaults.
const (
	// DefaultK3sURL is the k3s server binary Ignition fetches at boot.
	DefaultK3sURL = "https://github.com/k3s-io/k3s/releases/download/v1.37.1%2Bk3s1/k3s"
	// DefaultK3sSHA256 is DefaultK3sURL's SHA-256.
	DefaultK3sSHA256 = "92b94582eb7b34a8cf532e6006842b9ed215a6783cf56a3dd6271fd35243b2c0"
	// DefaultAPIPort is where k3s serves the Kubernetes API.
	DefaultAPIPort     = 6443
	defaultClusterName = "capi-bootstrap"
)

// SecretPrefix scopes the provider secrets this bootstrapper keeps: the
// certificate authorities a node was started with, so a later run reaches
// the same node.
const SecretPrefix = "coreos/"

// Sentinel errors returned by the bootstrapper, always wrapped in
// capi.BootstrapError by the public methods.
var (
	ErrBootTimeout = errors.New(
		"the live node's Kubernetes API did not answer within the boot timeout",
	)
	ErrAttemptsExhausted = errors.New("boot attempts exhausted")
	ErrKubernetesTimeout = errors.New("the live node did not report Ready within the timeout")
	// ErrNoServe reports a BMC that fetches virtual media over HTTP when
	// the customized ISO is neither served nor uploaded.
	ErrNoServe = errors.New(
		"management.bootstrap.coreos.serve (or upload = true) is required: the BMC fetches virtual media over HTTP unless the ISO is uploaded to it, and only Intel AMT storage redirection streams the customized ISO from the machine running Terraform",
	)
)

// Machine identifies the disposable bootstrap machine.
type Machine struct {
	// Hostname names the machine in logs and errors and becomes the live
	// node's hostname (and so its Kubernetes node name).
	Hostname string
	// Address is where the live node's Kubernetes API answers. The node
	// takes it from DHCP (reserve it) or from kernel arguments or a
	// NetworkManager keyfile in the extra Ignition config.
	Address string
	// BMC boots and powers the machine.
	BMC bmc.Credentials
}

// ISO is the stock Fedora CoreOS live ISO.
type ISO struct {
	// URL is an http(s) URL, downloaded once into the cache, or a local
	// path.
	URL string
	// SHA256 is the image's hex SHA-256: required for a URL, checked on
	// download and on every cached copy; optional for a local path.
	SHA256 string
	// Output, when set, also receives the customized ISO (for a manual
	// boot, or to inspect it). It holds the cluster's CA keys: mode 0600.
	Output string
}

// K3s is the k3s server the live node runs.
type K3s struct {
	// URL is the k3s binary, fetched by Ignition at boot (it is too large
	// for the ISO's embed area); default DefaultK3sURL.
	URL string
	// SHA256 is URL's hex SHA-256, which Ignition verifies; default
	// DefaultK3sSHA256. Set both or neither.
	SHA256 string
	// Args are extra `k3s server` arguments, after the provider's own.
	Args []string
}

// Serve is how a BMC fetches the customized ISO: an HTTP server on the
// machine running Terraform, up only while the node boots.
type Serve struct {
	// Listen is the address the server binds, e.g. "0.0.0.0:8087".
	Listen string
	// URL is the base URL the BMC reaches the server at, e.g.
	// "http://10.1.40.5:8087"; the ISO is <URL>/<name>.iso.
	URL string
}

// Config is the complete bootstrapper configuration.
type Config struct {
	Machine Machine
	// Boot controls how the ISO is booted: virtual media through the BMC
	// (auto, virtual_media), or manual, where the machine is booted by hand
	// from ISO.Output and only waited for. Method http is rejected.
	Boot bmc.BootConfig
	ISO  ISO
	K3s  K3s
	// Ignition is an extra Ignition config (JSON, spec 3.x) merged into the
	// provider's through ignition.config.merge: users and SSH keys, k3s
	// auto-deploy manifests, NetworkManager keyfiles, units.
	Ignition string
	// KernelArgs are appended after coreos.liveiso.fromram and enforcing=0.
	KernelArgs []string
	// Serve, or Upload, is required for a BMC that fetches virtual media
	// over HTTP; Intel AMT streams the local copy without either.
	Serve Serve
	// Upload pushes the customized ISO to the BMC (Redfish InsertMedia with
	// TransferMethod=Upload) instead of serving it, so the BMC never reaches
	// the machine running Terraform. Exclusive with Serve.
	Upload bool
	// Addons are installed on the live cluster before it manages anything.
	// k3s brings its own CNI.
	Addons capi.AddonSet
	// Secrets are the provider secrets persisted by an earlier run; those
	// under SecretPrefix are the certificate authorities the node was
	// started with. Create prefers capi.BootstrapOptions.ProviderSecrets;
	// Exists, which gets only a name, reads these.
	Secrets map[string]string
	// APIPort is where the Kubernetes API answers at Machine.Address;
	// default 6443. A port forward (a VM under test) may map it elsewhere.
	APIPort int
	// CacheDir keeps verified copies of downloaded ISOs; default
	// <user cache dir>/terraform-provider-capi/iso.
	CacheDir string
}

func (c Config) withDefaults() Config {
	if c.Boot.Method == "" {
		c.Boot.Method = bmc.BootMethodAuto
	}
	if c.Boot.Timeout == 0 {
		c.Boot.Timeout = bmc.DefaultBootTimeout
	}
	if c.Boot.Attempts <= 0 {
		c.Boot.Attempts = bmc.DefaultBootAttempts
	}
	if c.K3s.URL == "" && c.K3s.SHA256 == "" {
		c.K3s.URL, c.K3s.SHA256 = DefaultK3sURL, DefaultK3sSHA256
	}
	if c.APIPort == 0 {
		c.APIPort = DefaultAPIPort
	}
	return c
}

// manual reports a machine booted by hand.
func (c Config) manual() bool { return c.Boot.Method == bmc.BootMethodManual }

// isHTTPURL reports whether ref is an http(s) URL rather than a local path.
func isHTTPURL(ref string) bool {
	return strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://")
}

// ValidSHA256 reports whether s is a hex SHA-256.
func ValidSHA256(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32
}

// ValidateIgnition checks an extra Ignition config: JSON with an
// ignition.version of spec 3.
func ValidateIgnition(raw string) error {
	var cfg struct {
		Ignition *struct {
			Version string `json:"version"`
		} `json:"ignition"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return fmt.Errorf("not a JSON object: %w", err)
	}
	if cfg.Ignition == nil || cfg.Ignition.Version == "" {
		return errors.New("ignition.version is required")
	}
	if !strings.HasPrefix(cfg.Ignition.Version, "3.") {
		return fmt.Errorf("ignition.version %q: only spec 3 configs merge", cfg.Ignition.Version)
	}
	return nil
}

// ValidateKernelArg checks one kernel argument for the karg embed area.
func ValidateKernelArg(arg string) error {
	if arg == "" || strings.ContainsAny(arg, " \t\r\n#") {
		return fmt.Errorf("kernel argument %q is empty or contains whitespace or #", arg)
	}
	return nil
}

// Validate reports every missing or invalid field at once.
func (c Config) Validate() error {
	var errs []error
	if c.Machine.Address == "" {
		errs = append(errs, errors.New("machine address is required"))
	}
	if c.Machine.BMC.Address == "" && !c.manual() {
		errs = append(errs, errors.New("bmc address is required unless the boot method is manual"))
	}
	switch {
	case c.ISO.URL == "":
		errs = append(errs, errors.New("iso url is required"))
	case isHTTPURL(c.ISO.URL) && c.ISO.SHA256 == "":
		errs = append(errs, errors.New("iso sha256 is required for an http(s) iso url"))
	}
	if c.ISO.SHA256 != "" && !ValidSHA256(c.ISO.SHA256) {
		errs = append(errs, fmt.Errorf("iso sha256 %q is not a hex SHA-256", c.ISO.SHA256))
	}
	if c.manual() && c.ISO.Output == "" {
		errs = append(
			errs,
			errors.New("iso output is required with a manual boot: it is the image to boot from"),
		)
	}
	if (c.K3s.URL == "") != (c.K3s.SHA256 == "") {
		errs = append(errs, errors.New("k3s url and sha256 are set together"))
	}
	if c.K3s.SHA256 != "" && !ValidSHA256(c.K3s.SHA256) {
		errs = append(errs, fmt.Errorf("k3s sha256 %q is not a hex SHA-256", c.K3s.SHA256))
	}
	if c.Ignition != "" {
		if err := ValidateIgnition(c.Ignition); err != nil {
			errs = append(errs, fmt.Errorf("ignition: %w", err))
		}
	}
	for _, a := range c.KernelArgs {
		if err := ValidateKernelArg(a); err != nil {
			errs = append(errs, err)
		}
	}
	if err := c.Serve.validate(); err != nil {
		errs = append(errs, err)
	}
	if c.Upload && c.Serve.enabled() && !c.manual() {
		errs = append(errs, errors.New(
			"serve and upload are exclusive: the BMC either fetches the ISO or receives it",
		))
	}
	if c.APIPort < 0 || c.APIPort > 65535 {
		errs = append(errs, fmt.Errorf("api port %d is out of range", c.APIPort))
	}
	switch c.Boot.Method {
	case bmc.BootMethodAuto, bmc.BootMethodVirtualMedia, bmc.BootMethodManual:
	case bmc.BootMethodHTTP:
		errs = append(
			errs,
			errors.New(
				`boot method "http" boots a UKI over UEFI HTTP boot, not a live ISO; use "virtual_media"`,
			),
		)
	default:
		errs = append(errs, fmt.Errorf("unknown boot method %q", c.Boot.Method))
	}
	return errors.Join(errs...)
}

// enabled reports whether the ISO is served.
func (s Serve) enabled() bool { return s.Listen != "" || s.URL != "" }

func (s Serve) validate() error {
	if !s.enabled() {
		return nil
	}
	var errs []error
	if _, _, err := net.SplitHostPort(s.Listen); err != nil {
		errs = append(errs, fmt.Errorf("serve listen %q is not host:port: %w", s.Listen, err))
	}
	if u, err := url.Parse(s.URL); err != nil || !isHTTPURL(s.URL) || u.Host == "" {
		errs = append(errs, fmt.Errorf("serve url %q is not an http(s) URL", s.URL))
	}
	return errors.Join(errs...)
}
