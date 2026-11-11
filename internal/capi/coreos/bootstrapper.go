// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/addons"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/bmc"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/logging"
)

// Timeouts bounds each phase of a create.
type Timeouts struct {
	// Boot bounds each wait for the Kubernetes API after a boot
	// (Config.Boot.Timeout): firmware, the ISO read into RAM over virtual
	// media, Ignition fetching k3s, and k3s starting.
	Boot time.Duration
	// Fetch bounds the stock ISO download.
	Fetch time.Duration
	// Kubernetes bounds the wait for a Ready node once the API answers.
	Kubernetes time.Duration
	// Addons bounds the addon install.
	Addons time.Duration
	// PowerDown bounds the wait for the node to report off before a boot.
	PowerDown time.Duration
	// Poll is the interval between probes inside a wait.
	Poll time.Duration
	// Probe bounds one API probe.
	Probe time.Duration
	// Progress is how often a long wait for the API logs that it is still
	// waiting.
	Progress time.Duration
	// BMCRetries, RetryBase and RetryMax configure the retry policy around
	// BMC calls.
	BMCRetries int
	RetryBase  time.Duration
	RetryMax   time.Duration
}

// DefaultTimeouts returns production timeouts for a boot timeout.
func DefaultTimeouts(boot time.Duration) Timeouts {
	return Timeouts{
		Boot:       boot,
		Fetch:      30 * time.Minute,
		Kubernetes: 10 * time.Minute,
		Addons:     15 * time.Minute,
		PowerDown:  2 * time.Minute,
		Poll:       5 * time.Second,
		Probe:      15 * time.Second,
		Progress:   30 * time.Second,
		BMCRetries: 3,
		RetryBase:  500 * time.Millisecond,
		RetryMax:   5 * time.Second,
	}
}

func (t Timeouts) withDefaults(boot time.Duration) Timeouts {
	d := DefaultTimeouts(boot)
	pick := func(v, def time.Duration) time.Duration {
		if v == 0 {
			return def
		}
		return v
	}
	t.Boot = pick(t.Boot, d.Boot)
	t.Fetch = pick(t.Fetch, d.Fetch)
	t.Kubernetes = pick(t.Kubernetes, d.Kubernetes)
	t.Addons = pick(t.Addons, d.Addons)
	t.PowerDown = pick(t.PowerDown, d.PowerDown)
	t.Poll = pick(t.Poll, d.Poll)
	t.Probe = pick(t.Probe, d.Probe)
	t.Progress = pick(t.Progress, d.Progress)
	t.RetryBase = pick(t.RetryBase, d.RetryBase)
	t.RetryMax = pick(t.RetryMax, d.RetryMax)
	if t.BMCRetries <= 0 {
		t.BMCRetries = d.BMCRetries
	}
	return t
}

// Option customizes a Bootstrapper; used by tests and by the provider.
type Option func(*Bootstrapper)

// WithBMC overrides the BMC implementation.
func WithBMC(b bmc.Client) Option { return func(bs *Bootstrapper) { bs.client = b } }

// WithKubeFactory overrides how the Kubernetes probe is built.
func WithKubeFactory(f KubeFactory) Option { return func(bs *Bootstrapper) { bs.kube = f } }

// WithAddonInstaller overrides addon installation.
func WithAddonInstaller(a capi.AddonInstaller) Option {
	return func(bs *Bootstrapper) { bs.addons = a }
}

// WithLogger sets the logger (logging.Nop by default).
func WithLogger(l logging.Logger) Option {
	return func(bs *Bootstrapper) {
		if l != nil {
			bs.logger = l
		}
	}
}

// WithTimeouts overrides phase timeouts; zero fields keep their defaults.
func WithTimeouts(t Timeouts) Option { return func(bs *Bootstrapper) { bs.timeouts = t } }

// WithTempDir sets where the kubeconfig is written.
func WithTempDir(dir string) Option { return func(bs *Bootstrapper) { bs.tempDir = dir } }

// WithWorkDir sets where the customized ISO is written while the node boots
// (default <user cache dir>/terraform-provider-capi/coreos: the image is the
// size of the stock ISO, too large for a RAM-backed temporary directory).
func WithWorkDir(dir string) Option { return func(bs *Bootstrapper) { bs.workDir = dir } }

// WithHTTPClient sets the client the stock ISO is downloaded with.
func WithHTTPClient(c *http.Client) Option { return func(bs *Bootstrapper) { bs.http = c } }

// Bootstrapper implements capi.Bootstrapper for a disposable Fedora CoreOS
// live node.
type Bootstrapper struct {
	cfg      Config
	client   bmc.Client
	kube     KubeFactory
	addons   capi.AddonInstaller
	logger   logging.Logger
	timeouts Timeouts
	tempDir  string
	workDir  string
	http     *http.Client
	now      func() time.Time

	mu    sync.Mutex
	media *bmc.MediaBoot
}

var _ capi.Bootstrapper = (*Bootstrapper)(nil)

// New builds a Bootstrapper with real bmclib, Helm and client-go
// implementations unless overridden by options.
func New(cfg Config, opts ...Option) *Bootstrapper {
	cfg = cfg.withDefaults()
	b := &Bootstrapper{cfg: cfg, tempDir: os.TempDir(), now: time.Now}
	for _, o := range opts {
		o(b)
	}
	b.timeouts = b.timeouts.withDefaults(cfg.Boot.Timeout)
	if b.logger == nil {
		b.logger = logging.Nop()
	}
	if b.client == nil && !b.cfg.manual() {
		b.client = bmc.New(cfg.Machine.BMC, b.logger)
	}
	if b.kube == nil {
		b.kube = NewClientGoKube
	}
	if b.addons == nil {
		b.addons = addons.NewInstaller(b.logger)
	}
	if b.cfg.CacheDir == "" {
		if dir, err := DefaultCacheDir(); err == nil {
			b.cfg.CacheDir = dir
		} else {
			b.cfg.CacheDir = filepath.Join(os.TempDir(), "terraform-provider-capi", "iso")
		}
	}
	if b.workDir == "" {
		b.workDir = filepath.Join(filepath.Dir(b.cfg.CacheDir), "coreos")
	}
	return b
}

// mediaBoot returns the boot layer, keeping one across Create and Delete so
// a storage-redirection session opened by a boot is the one released later.
func (b *Bootstrapper) mediaBoot() *bmc.MediaBoot {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.media == nil {
		m := bmc.NewMediaBoot(b.client, b.cfg.Boot.Device, b.logger)
		m.PowerDown, m.Poll = b.timeouts.PowerDown, b.timeouts.Poll
		m.Retries, m.RetryBase, m.RetryMax = b.timeouts.BMCRetries, b.timeouts.RetryBase, b.timeouts.RetryMax
		b.media = m
	}
	return b.media
}

// server is the Kubernetes API URL of the live node.
func (b *Bootstrapper) server() string {
	return "https://" + net.JoinHostPort(b.cfg.Machine.Address, strconv.Itoa(b.cfg.APIPort))
}

// workISO is where the customized ISO for name is written when ISO.Output
// is not set.
func (b *Bootstrapper) workISO(name string) string {
	return filepath.Join(b.workDir, name+".iso")
}

// hasPKI reports whether secrets hold this bootstrapper's PKI.
func hasPKI(secrets map[string]string) bool {
	for k := range secrets {
		if strings.HasPrefix(k, SecretPrefix) {
			return true
		}
	}
	return false
}

// loadPKI takes the PKI from the seeded secrets (the call's, else the
// configuration's), or generates one.
func (b *Bootstrapper) loadPKI(seeded map[string]string) (*PKI, error) {
	if !hasPKI(seeded) {
		seeded = b.cfg.Secrets
	}
	p, ok, err := PKIFromSecrets(seeded, b.now())
	if err != nil || ok {
		return p, err
	}
	return GeneratePKI(b.now())
}

// writeKubeconfig writes the admin kubeconfig for the live node.
func (b *Bootstrapper) writeKubeconfig(path, name string, p *PKI) error {
	raw, err := p.Kubeconfig(b.server(), name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// Create implements capi.Bootstrapper. The PKI comes from the seeded
// provider secrets (a resumed apply) or is generated. Unless the node
// already answers with it, the stock ISO is fetched, customized and booted
// through the BMC (served over HTTP or uploaded to the BMC for virtual
// media, streamed from the local copy over Intel AMT storage redirection),
// and the media is ejected as soon as the node answers; then Create waits
// for a Ready node and installs the addons. The returned cluster carries the PKI
// in ProviderSecrets. A failure after a boot started returns the cluster
// with the error, so the next run reaches the same node.
func (b *Bootstrapper) Create(
	ctx context.Context,
	opts capi.BootstrapOptions,
) (*capi.Cluster, error) {
	name := opts.Name
	if name == "" {
		name = defaultClusterName
	}
	fail := func(op string, cluster *capi.Cluster, err error) (*capi.Cluster, error) {
		return cluster, &capi.BootstrapError{ClusterName: name, Operation: op, Err: err}
	}
	if err := b.cfg.Validate(); err != nil {
		return fail("validate", nil, err)
	}
	p, err := b.loadPKI(opts.ProviderSecrets)
	if err != nil {
		return fail("pki", nil, err)
	}
	kubeconfigPath := filepath.Join(b.tempDir, name+"-kubeconfig")
	if err := b.writeKubeconfig(kubeconfigPath, name, p); err != nil {
		return fail("kubeconfig", nil, err)
	}
	cluster := &capi.Cluster{
		Name:            name,
		KubeconfigPath:  kubeconfigPath,
		ProviderSecrets: p.Secrets(),
	}
	kube, err := b.kube(kubeconfigPath)
	if err != nil {
		_ = os.Remove(kubeconfigPath)
		return fail("kubernetes", nil, err)
	}

	if b.answers(ctx, kube) {
		b.logger.Info(
			ctx,
			fmt.Sprintf(
				"%s: %s already answers with this cluster's credentials; reusing the live node",
				name,
				b.server(),
			),
		)
		capi.OperationFrom(ctx).Eventf(
			capi.EventNormal,
			"NodeReused",
			"%s already answers with this cluster's credentials; reusing the live node %s",
			b.server(),
			b.cfg.Machine.Hostname,
		)
	} else if started, err := b.boot(ctx, name, p, kube); err != nil {
		if !started {
			_ = os.Remove(kubeconfigPath)
			cluster = nil
		}
		return fail("boot", cluster, err)
	}

	if err := b.waitNodeReady(ctx, kube); err != nil {
		return fail("kubernetes", cluster, err)
	}
	if !b.cfg.Addons.Empty() {
		actx, cancel := context.WithTimeout(ctx, b.timeouts.Addons)
		defer cancel()
		if err := b.addons.Install(actx, cluster, b.cfg.Addons); err != nil {
			return fail("addons", cluster, err)
		}
	}
	b.logger.Info(ctx, fmt.Sprintf("%s: live node %s ready (kubeconfig: %s)",
		name,
		b.cfg.Machine.Address,
		kubeconfigPath),
	)
	return cluster, nil
}

// answers reports whether the node's API answers the admin credentials.
func (b *Bootstrapper) answers(ctx context.Context, kube Kube) bool {
	pctx, cancel := context.WithTimeout(ctx, b.timeouts.Probe)
	defer cancel()
	ok, err := kube.APIReachable(pctx)
	return err == nil && ok
}

// waitAPI waits up to timeout for the API to answer, logging every
// Timeouts.Progress that it still waits; the wait is recorded in the
// context's Operation.
func (b *Bootstrapper) waitAPI(
	ctx context.Context,
	name string,
	kube Kube,
	timeout time.Duration,
) (err error) {
	wait := capi.OperationFrom(ctx).StartWait("API "+b.server(), "answers")
	defer func() { wait.Done(err, ErrBootTimeout) }()
	start := time.Now()
	last := start
	err = bmc.WaitFor(ctx, timeout, b.timeouts.Poll, func(ctx context.Context) (bool, error) {
		if b.answers(ctx, kube) {
			return true, nil
		}
		if now := time.Now(); now.Sub(last) >= b.timeouts.Progress {
			last = now
			b.logger.Debug(ctx, fmt.Sprintf("%s: waiting for %s to answer (%s of %s)",
				name,
				b.server(),
				now.Sub(start).Round(time.Second),
				timeout),
			)
		}
		return false, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrBootTimeout
	}
	return nil
}

// buildISO writes the customized ISO for name and returns its path, and
// whether it is a work copy to remove after the boot (not ISO.Output).
func (b *Bootstrapper) buildISO(ctx context.Context, name string, p *PKI) (string, bool, error) {
	ign, err := BuildIgnition(IgnitionOptions{
		Hostname: b.cfg.Machine.Hostname,
		Address:  b.cfg.Machine.Address,
		K3s:      b.cfg.K3s,
		PKI:      p,
		Extra:    b.cfg.Ignition,
	})
	if err != nil {
		return "", false, err
	}
	fctx, cancel := context.WithTimeout(ctx, b.timeouts.Fetch)
	defer cancel()
	fetcher := &ISOFetcher{
		Dir:    b.cfg.CacheDir,
		Client: b.http,
		Logf: func(format string, args ...any) {
			b.logger.Debug(ctx, fmt.Sprintf(name+": "+format, args...))
		},
	}
	stock, err := fetcher.Fetch(fctx, b.cfg.ISO.URL, b.cfg.ISO.SHA256)
	if err != nil {
		return "", false, fmt.Errorf("fetching the stock ISO: %w", err)
	}
	dst, work := b.cfg.ISO.Output, false
	if dst == "" {
		dst, work = b.workISO(name), true
	}
	if err := Customize(dst, stock, CustomizeOptions{
		Ignition:   ign,
		KernelArgs: KernelArgs(b.cfg.KernelArgs),
	}); err != nil {
		return "", false, err
	}
	b.logger.Info(ctx, fmt.Sprintf("%s: customized ISO written to %s", name, dst))
	capi.OperationFrom(ctx).Eventf(
		capi.EventNormal,
		"ISOBuilt",
		"customized the Fedora CoreOS live ISO for %s",
		b.cfg.Machine.Hostname,
	)
	return dst, work, nil
}

// boot builds the customized ISO and boots it until the API answers, up to
// Boot.Attempts times. A BMC failure is final; a silent boot is retried.
// Each attempt's boot timeout starts once the media is attached, so an
// upload to the BMC does not eat into it. Once the API answers the media is
// ejected: the image holds the cluster's CA keys, and with
// coreos.liveiso.fromram nothing reads it any more. With a manual boot
// nothing is driven: the node is waited for once, for the boot timeout.
// started reports whether a node may be running with this PKI (a boot was
// issued, or a manual boot was waited for).
func (b *Bootstrapper) boot(
	ctx context.Context,
	name string,
	p *PKI,
	kube Kube,
) (started bool, err error) {
	if b.cfg.Upload && !b.cfg.manual() {
		// Before the image is built: a BMC with no CD or DVD virtual media
		// cannot take it, and the message names what it serves.
		if prober, ok := b.client.(bmc.MediaProber); ok {
			if err := prober.ProbeMedia(ctx); err != nil {
				return false, fmt.Errorf("the BMC of %s cannot take an uploaded image: %w",
					b.cfg.Machine.Hostname, err)
			}
		}
	}
	iso, work, err := b.buildISO(ctx, name, p)
	if err != nil {
		return false, err
	}
	if work {
		// The image holds the CA keys; it is rebuilt if ever needed again.
		defer func() { _ = os.Remove(iso) }()
	}

	if b.cfg.manual() {
		b.logger.Info(
			ctx,
			fmt.Sprintf(
				"%s: boot method is manual; waiting up to %s for %s to be booted by hand from %s",
				name,
				b.timeouts.Boot,
				b.cfg.Machine.Hostname,
				iso,
			),
		)
		return true, b.waitAPI(ctx, name, kube, b.timeouts.Boot)
	}

	img := bmc.Image{Path: iso}
	source := iso
	switch {
	case b.cfg.Upload:
		// Pushed to the BMC: no server, and the BMC need not reach this
		// machine.
		img.Upload = true
		source = iso + " (uploaded to the BMC)"
	case b.cfg.Serve.enabled():
		srv, err := startISOServer(
			b.cfg.Serve.Listen,
			b.cfg.Serve.URL,
			name+".iso",
			iso,
			func(format string, args ...any) { b.logger.Debug(ctx, fmt.Sprintf(name+": "+format, args...)) },
		)
		if err != nil {
			return false, err
		}
		// With coreos.liveiso.fromram nothing reads the media once the
		// node runs: the server lives for the boot only.
		defer srv.Close()
		img.URL = srv.URL()
		source = img.URL
	}
	media := b.mediaBoot()
	// An AMT redirection session is released once the system runs from
	// RAM (holding it floods the host with USB resets) and on failure.
	defer media.Release()
	op := capi.OperationFrom(ctx)
	for attempt := 1; attempt <= b.cfg.Boot.Attempts; attempt++ {
		b.logger.Info(ctx, fmt.Sprintf("%s: booting %s from %s (attempt %d/%d)",
			name,
			b.cfg.Machine.Hostname,
			source,
			attempt,
			b.cfg.Boot.Attempts),
		)
		if err := media.BootImage(ctx, img); err != nil {
			if errors.Is(err, bmc.ErrNoISOURL) {
				err = fmt.Errorf("%w: %w", ErrNoServe, err)
			}
			op.Eventf(
				capi.EventWarning,
				"MediaBootFailed",
				"booting %s from %s failed: %v",
				b.cfg.Machine.Hostname,
				source,
				err,
			)
			return started, err
		}
		started = true
		op.Eventf(
			capi.EventNormal,
			"MediaBoot",
			"booted %s from %s (attempt %d/%d)",
			b.cfg.Machine.Hostname,
			source,
			attempt,
			b.cfg.Boot.Attempts,
		)
		if err := b.waitAPI(ctx, name, kube, b.timeouts.Boot); err == nil {
			b.logger.Info(
				ctx,
				fmt.Sprintf(
					"%s: %s answers; the node runs from RAM and no longer reads the media: ejecting it",
					name,
					b.server(),
				),
			)
			// The image holds the CA keys: off the BMC now, not at the
			// pivot. Delete ejects again if this fails.
			if err := media.Unmount(ctx); err != nil {
				b.logger.Warn(
					ctx,
					fmt.Sprintf(
						"%s: ejecting the media failed (it holds the cluster's CA keys; destroying the bootstrap ejects it again): %v",
						name,
						err,
					),
				)
				op.Eventf(
					capi.EventWarning,
					"MediaEjectFailed",
					"ejecting the media from %s failed (destroying the bootstrap ejects it again): %v",
					b.cfg.Machine.Hostname,
					err,
				)
			} else {
				op.Eventf(
					capi.EventNormal,
					"MediaEjected",
					"%s runs from RAM; boot media ejected",
					b.cfg.Machine.Hostname,
				)
			}
			return true, nil
		} else if ctx.Err() != nil {
			return true, ctx.Err()
		}
		b.logger.Warn(ctx, fmt.Sprintf("%s: %v", name, ErrBootTimeout))
	}
	return true, fmt.Errorf(
		"%w after %d attempts: %w",
		ErrAttemptsExhausted,
		b.cfg.Boot.Attempts,
		ErrBootTimeout,
	)
}

// waitNodeReady waits for the API and a Ready node; the wait is recorded in
// the context's Operation.
func (b *Bootstrapper) waitNodeReady(ctx context.Context, kube Kube) (err error) {
	wait := capi.OperationFrom(ctx).StartWait("Node "+b.cfg.Machine.Hostname, "Ready")
	defer func() { wait.Done(err, ErrKubernetesTimeout) }()
	err = bmc.WaitFor(
		ctx,
		b.timeouts.Kubernetes,
		b.timeouts.Poll,
		func(ctx context.Context) (bool, error) {
			if ok, err := kube.APIReachable(ctx); err != nil || !ok {
				return false, err
			}
			return kube.NodeReady(ctx)
		},
	)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrKubernetesTimeout
	}
	return nil
}

// Delete implements capi.Bootstrapper: the media is ejected and the node
// powered off. Nothing was written to its disk, so there is nothing to
// reset.
func (b *Bootstrapper) Delete(ctx context.Context, cluster *capi.Cluster) error {
	name := defaultClusterName
	if cluster != nil && cluster.Name != "" {
		name = cluster.Name
	}
	if b.cfg.manual() {
		b.logger.Info(ctx, fmt.Sprintf("%s: boot method is manual; power off %s by hand",
			name,
			b.cfg.Machine.Hostname),
		)
	} else {
		b.mediaBoot().Detach(ctx)
		if err := bmc.Retry(
			ctx,
			b.timeouts.BMCRetries,
			b.timeouts.RetryBase,
			b.timeouts.RetryMax,
			b.client.PowerOff,
		); err != nil {
			return &capi.BootstrapError{ClusterName: name, Operation: "delete", Err: err}
		}
	}
	for _, p := range []string{
		b.workISO(name),
		func() string {
			if cluster != nil {
				return cluster.KubeconfigPath
			}
			return ""
		}(),
	} {
		if p == "" {
			continue
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			b.logger.Warn(ctx, fmt.Sprintf("%s: removing %s: %v", name, p, err))
		}
	}
	if !b.cfg.manual() {
		b.logger.Info(
			ctx,
			fmt.Sprintf("%s: live node %s powered off", name, b.cfg.Machine.Hostname),
		)
	}
	return nil
}

// Exists implements capi.Bootstrapper: true while the node's API answers
// the credentials Config.Secrets holds. Without them no node of this
// cluster can be recognized.
func (b *Bootstrapper) Exists(ctx context.Context, name string) (bool, error) {
	p, ok, err := PKIFromSecrets(b.cfg.Secrets, b.now())
	if err != nil {
		return false, &capi.BootstrapError{ClusterName: name, Operation: "check-exists", Err: err}
	}
	if !ok {
		return false, nil
	}
	dir, err := os.MkdirTemp(b.tempDir, "coreos-exists-")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "kubeconfig")
	if err := b.writeKubeconfig(path, name, p); err != nil {
		return false, err
	}
	kube, err := b.kube(path)
	if err != nil {
		return false, err
	}
	return b.answers(ctx, kube), nil
}
