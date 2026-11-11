// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/bmc"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/logging"
	"k8s.io/client-go/tools/clientcmd"
)

// fakeNode is the live node as its Kubernetes API sees it: up once booted,
// answering only clients that trust the server CA it was started with.
type fakeNode struct {
	mu          sync.Mutex
	up          bool
	ca          []byte
	notReadyFor int
}

func (n *fakeNode) start(ca []byte) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.up, n.ca = true, ca
}

func (n *fakeNode) stop() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.up = false
}

func (n *fakeNode) answers(ca []byte) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.up && bytes.Equal(n.ca, ca)
}

// serverCAOf reads the server CA a customized ISO starts k3s with.
func serverCAOf(t *testing.T, iso []byte) []byte {
	t.Helper()
	var cfg ignitionConfig
	if err := json.Unmarshal(ignitionFromISO(t, iso), &cfg); err != nil {
		t.Fatal(err)
	}
	for _, f := range cfg.Storage.Files {
		if f.Path == k3sTLSDir+"server-ca.crt" {
			return decodeDataURL(t, f.Contents.Source)
		}
	}
	t.Fatal("the customized ISO carries no server CA")
	return nil
}

// fakeBMC records BMC calls. Powered on with media attached it reads the
// ISO (over HTTP for virtual media, the copy uploaded to it, or from the
// path for redirection) and starts the node with the CA in it; bootsAfter
// boots are ignored first.
type fakeBMC struct {
	t          *testing.T
	mu         sync.Mutex
	node       *fakeNode
	power      bmc.PowerState
	media      string
	staged     []byte
	redirected string
	bootsAfter int
	calls      []string
	insertErr  error
	read       []byte
}

func (f *fakeBMC) record(c string) { f.calls = append(f.calls, c) }

func (f *fakeBMC) boot() {
	f.power = bmc.PowerOn
	var iso []byte
	switch {
	case f.media != "":
		resp, err := http.Get(f.media)
		if err != nil {
			f.t.Errorf("BMC fetching %s: %v", f.media, err)
			return
		}
		iso, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			f.t.Errorf("BMC fetching %s: %s", f.media, resp.Status)
			return
		}
	case f.staged != nil:
		iso = f.staged
	case f.redirected != "":
		var err error
		if iso, err = os.ReadFile(f.redirected); err != nil {
			f.t.Errorf("redirecting %s: %v", f.redirected, err)
			return
		}
	default:
		return
	}
	f.read = iso
	if f.bootsAfter > 0 {
		f.bootsAfter--
		return
	}
	f.node.start(serverCAOf(f.t, iso))
}

func (f *fakeBMC) PowerState(context.Context) (bmc.PowerState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.power, nil
}

func (f *fakeBMC) PowerOn(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("power-on")
	f.boot()
	return nil
}

func (f *fakeBMC) PowerOff(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("power-off")
	f.power = bmc.PowerOff
	f.node.stop()
	return nil
}

func (f *fakeBMC) PowerCycle(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("power-cycle")
	f.node.stop()
	f.boot()
	return nil
}

func (f *fakeBMC) SetBootDevice(_ context.Context, dev bmc.BootDevice, _, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("boot-device:" + string(dev))
	return nil
}

func (f *fakeBMC) InsertMedia(_ context.Context, iso string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("insert:" + iso)
	if f.insertErr != nil {
		return false, f.insertErr
	}
	f.media = iso
	return false, nil
}

func (f *fakeBMC) EjectMedia(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("eject")
	f.media, f.staged = "", nil
	return nil
}

// UploadMedia stages a copy of the image on the BMC, as NanoKVM does.
func (f *fakeBMC) UploadMedia(_ context.Context, path string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("upload:" + path)
	if f.insertErr != nil {
		return false, f.insertErr
	}
	iso, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	f.staged = iso
	return false, nil
}

func (f *fakeBMC) MediaInserted(context.Context, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("inserted?")
	return f.staged != nil, nil
}

func (f *fakeBMC) stagedImage() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.staged
}

func (f *fakeBMC) SetHTTPBootURI(context.Context, string) (bool, error) {
	return false, bmc.ErrUnsupported
}

func (f *fakeBMC) PostCode(context.Context) (string, error) { return "fake", nil }

func (f *fakeBMC) sequence() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// fakeAMT is a fakeBMC that streams the ISO over storage redirection.
type fakeAMT struct {
	*fakeBMC
	handle *fakeHandle
}

type fakeHandle struct {
	mu     sync.Mutex
	closed bool
}

func (h *fakeHandle) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	return nil
}

func (f *fakeAMT) RedirectSupported(context.Context) bool { return true }

func (f *fakeAMT) RedirectISO(_ context.Context, iso string) (bmc.RedirectHandle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("redirect:" + iso)
	f.redirected = iso
	f.handle = &fakeHandle{}
	return f.handle, nil
}

// fakeKube reaches the fake node with a kubeconfig's server CA.
type fakeKube struct {
	node *fakeNode
	ca   []byte
}

func (k *fakeKube) APIReachable(context.Context) (bool, error) {
	return k.node.answers(k.ca), nil
}

func (k *fakeKube) NodeReady(context.Context) (bool, error) {
	k.node.mu.Lock()
	defer k.node.mu.Unlock()
	if k.node.notReadyFor > 0 {
		k.node.notReadyFor--
		return false, nil
	}
	return true, nil
}

type fakeInstaller struct {
	kubeconfig string
	calls      int
}

func (i *fakeInstaller) Install(_ context.Context, c *capi.Cluster, _ capi.AddonSet) error {
	i.calls++
	i.kubeconfig = c.KubeconfigPath
	return nil
}

func (i *fakeInstaller) Uninstall(context.Context, *capi.Cluster, capi.AddonSet) error {
	return nil
}

// freeAddr is a loopback address with a port nothing listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func testConfig(t *testing.T) Config {
	t.Helper()
	stock, _, sum := fixtureISO(t)
	addr := freeAddr(t)
	return Config{
		Machine: Machine{
			Hostname: "nuc",
			Address:  "10.0.0.50",
			BMC:      bmc.Credentials{Address: "10.0.1.50", Username: "admin", Password: "x"},
		},
		Boot: bmc.BootConfig{
			Method:   bmc.BootMethodVirtualMedia,
			Timeout:  300 * time.Millisecond,
			Attempts: 2,
		},
		ISO:   ISO{URL: stock, SHA256: sum},
		Serve: Serve{Listen: addr, URL: "http://" + addr},
		Addons: capi.AddonSet{
			Helm: []capi.HelmRelease{{Name: "tinkerbell", Namespace: "tink", Chart: "oci://x"}},
		},
	}
}

type harness struct {
	b         *Bootstrapper
	node      *fakeNode
	bmc       *fakeBMC
	installer *fakeInstaller
	dir       string
	workDir   string
}

func newHarness(t *testing.T, cfg Config, client bmc.Client, node *fakeNode) *harness {
	t.Helper()
	if node == nil {
		node = &fakeNode{}
	}
	var base *fakeBMC
	switch b := client.(type) {
	case *fakeBMC:
		base = b
	case *fakeAMT:
		base = b.fakeBMC
	case nil:
		base = &fakeBMC{}
		client = base
	}
	base.t, base.node = t, node
	if base.power == "" {
		base.power = bmc.PowerOff
	}
	h := &harness{
		node:      node,
		bmc:       base,
		installer: &fakeInstaller{},
		dir:       t.TempDir(),
		workDir:   filepath.Join(t.TempDir(), "work"),
	}
	h.b = New(cfg,
		WithBMC(client),
		WithKubeFactory(func(path string) (Kube, error) {
			kc, err := clientcmd.LoadFromFile(path)
			if err != nil {
				return nil, err
			}
			for _, c := range kc.Clusters {
				return &fakeKube{node: node, ca: c.CertificateAuthorityData}, nil
			}
			return nil, errors.New("no cluster in kubeconfig")
		}),
		WithAddonInstaller(h.installer),
		WithLogger(logging.Nop()),
		WithTempDir(h.dir),
		WithWorkDir(h.workDir),
		WithTimeouts(Timeouts{
			Kubernetes: time.Second,
			Addons:     time.Second,
			PowerDown:  50 * time.Millisecond,
			Poll:       5 * time.Millisecond,
			Probe:      100 * time.Millisecond,
			BMCRetries: 1,
			RetryBase:  time.Millisecond,
			RetryMax:   time.Millisecond,
		}),
	)
	return h
}

func TestCreate_BootsTheCustomizedISOOverHTTP(t *testing.T) {
	cfg := testConfig(t)
	h := newHarness(t, cfg, nil, nil)
	h.node.notReadyFor = 1

	cluster, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "bm-bootstrap"})
	if err != nil {
		t.Fatal(err)
	}
	url := cfg.Serve.URL + "/bm-bootstrap.iso"
	// The media goes as soon as the API answers: the image holds the CA keys.
	want := []string{"eject", "insert:" + url, "boot-device:cdrom", "power-on", "eject"}
	if got := h.bmc.sequence(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("bmc calls = %v, want %v", got, want)
	}
	if !bytes.Contains(h.bmc.read, []byte(" coreos.liveiso.fromram enforcing=0\n")) {
		t.Error("the served ISO lacks the live kernel arguments")
	}
	var ign ignitionConfig
	if err := json.Unmarshal(ignitionFromISO(t, h.bmc.read), &ign); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ign.Systemd.Units[0].Contents, "--tls-san=10.0.0.50") {
		t.Error("the API certificate must name the node's address")
	}

	if cluster.Name != "bm-bootstrap" ||
		cluster.KubeconfigPath != filepath.Join(h.dir, "bm-bootstrap-kubeconfig") {
		t.Errorf("cluster = %+v", cluster)
	}
	p, ok, err := PKIFromSecrets(cluster.ProviderSecrets, time.Now())
	if err != nil || !ok {
		t.Fatalf("the PKI must be returned for provider_secrets: %v %v", ok, err)
	}
	if !bytes.Equal(p.ServerCA.Cert, serverCAOf(t, h.bmc.read)) {
		t.Error("the node was started with another PKI than the one returned")
	}
	kc, err := clientcmd.LoadFromFile(cluster.KubeconfigPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range kc.Clusters {
		if c.Server != "https://10.0.0.50:6443" ||
			!bytes.Equal(c.CertificateAuthorityData, p.ServerCA.Cert) {
			t.Errorf("kubeconfig cluster = %s", c.Server)
		}
	}
	if h.installer.calls != 1 || h.installer.kubeconfig != cluster.KubeconfigPath {
		t.Errorf("addons installed %d times on %q", h.installer.calls, h.installer.kubeconfig)
	}
	if _, err := os.Stat(
		filepath.Join(h.workDir, "bm-bootstrap.iso"),
	); !errors.Is(
		err,
		os.ErrNotExist,
	) {
		t.Errorf("the work ISO holds CA keys and goes once the node runs: %v", err)
	}
	if resp, err := http.Get(url); err == nil {
		resp.Body.Close()
		t.Error("the ISO server stops once the node runs from RAM")
	}
}

func TestCreate_ReusesANodeStartedWithTheSeededPKI(t *testing.T) {
	p := testPKI(t)
	node := &fakeNode{}
	node.start(p.ServerCA.Cert)
	h := newHarness(t, testConfig(t), nil, node)
	cluster, err := h.b.Create(context.Background(), capi.BootstrapOptions{
		Name:            "x",
		ProviderSecrets: p.Secrets(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if seq := h.bmc.sequence(); len(seq) != 0 {
		t.Errorf("a node that answers is not rebooted; bmc calls = %v", seq)
	}
	if cluster.ProviderSecrets[SecretPrefix+"server-ca.crt"] != string(p.ServerCA.Cert) {
		t.Error("the seeded PKI is returned unchanged")
	}

	// Exists, which gets no secrets, reads them from the configuration.
	cfg := testConfig(t)
	cfg.Secrets = p.Secrets()
	h = newHarness(t, cfg, nil, node)
	if _, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	if seq := h.bmc.sequence(); len(seq) != 0 {
		t.Errorf("configured secrets seed a create too; bmc calls = %v", seq)
	}
	if up, err := h.b.Exists(context.Background(), "x"); err != nil || !up {
		t.Errorf("exists = %v, %v", up, err)
	}
}

func TestCreate_RebootsANodeOfAnotherPKI(t *testing.T) {
	node := &fakeNode{}
	node.start(testPKI(t).ServerCA.Cert)
	h := newHarness(t, testConfig(t), &fakeBMC{power: bmc.PowerOn}, node)
	if _, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	seq := strings.Join(h.bmc.sequence(), ",")
	if !strings.HasPrefix(seq, "power-off,eject,insert:") ||
		!strings.HasSuffix(seq, "power-on,eject") {
		t.Errorf("a node this PKI cannot reach is booted again: %s", seq)
	}
}

func TestCreate_UploadsTheCustomizedISOToTheBMC(t *testing.T) {
	cfg := testConfig(t)
	unused := cfg.Serve.Listen
	cfg.Serve, cfg.Upload = Serve{}, true
	h := newHarness(t, cfg, nil, nil)

	if _, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(h.workDir, "x.iso")
	want := []string{"eject", "upload:" + work, "boot-device:cdrom", "power-on", "eject"}
	if got := h.bmc.sequence(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("bmc calls = %v, want %v", got, want)
	}
	if !bytes.Contains(h.bmc.read, []byte(" coreos.liveiso.fromram enforcing=0\n")) ||
		len(serverCAOf(t, h.bmc.read)) == 0 {
		t.Error("the BMC boots the customized ISO")
	}
	if h.bmc.stagedImage() != nil {
		t.Error("the uploaded image (it holds the CA keys) leaves the BMC once the API answers")
	}
	if !h.node.answers(serverCAOf(t, h.bmc.read)) {
		t.Error("ejecting the media leaves the node running from RAM")
	}
	if _, err := os.Stat(work); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the work ISO is removed after the boot: %v", err)
	}
	if conn, err := net.Dial("tcp", unused); err == nil {
		conn.Close()
		t.Error("an upload serves nothing")
	}
}

// A retry boots the image the BMC still holds instead of uploading it
// again: an upload to a NanoKVM takes minutes.
func TestCreate_UploadRetryReusesTheStagedImage(t *testing.T) {
	cfg := testConfig(t)
	cfg.Serve, cfg.Upload = Serve{}, true
	h := newHarness(t, cfg, &fakeBMC{bootsAfter: 1}, nil)

	if _, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	seq := strings.Join(h.bmc.sequence(), ",")
	work := filepath.Join(h.workDir, "x.iso")
	want := "eject,upload:" + work + ",boot-device:cdrom,power-on," +
		"power-off,inserted?,boot-device:cdrom,power-on,eject"
	if seq != want {
		t.Errorf("bmc calls = %s\nwant        %s", seq, want)
	}
}

func TestCreate_UploadFailureIsFinal(t *testing.T) {
	cfg := testConfig(t)
	cfg.Serve, cfg.Upload = Serve{}, true
	h := newHarness(t, cfg, &fakeBMC{insertErr: errors.New("HTTP 409: mount failed")}, nil)
	cluster, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "x"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 409: mount failed") || cluster != nil {
		t.Fatalf("err = %v, cluster = %+v", err, cluster)
	}
	if n := strings.Count(strings.Join(h.bmc.sequence(), ","), "upload:"); n != 1 {
		t.Errorf("a failed upload is reported, not repeated: %v", h.bmc.sequence())
	}
}

func TestCreate_AMTStreamsTheLocalCopy(t *testing.T) {
	cfg := testConfig(t)
	cfg.Serve = Serve{}
	amt := &fakeAMT{fakeBMC: &fakeBMC{}}
	h := newHarness(t, cfg, amt, nil)
	if _, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(h.workDir, "x.iso")
	want := []string{"eject", "redirect:" + work, "power-on"}
	if got := h.bmc.sequence(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("bmc calls = %v, want %v", got, want)
	}
	if amt.handle == nil || !amt.handle.closed {
		t.Error("the redirection session is released once the node runs from RAM")
	}
	if _, err := os.Stat(work); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the work ISO is removed after the boot: %v", err)
	}
}

func TestCreate_WithoutServeNeedsAMT(t *testing.T) {
	cfg := testConfig(t)
	cfg.Serve = Serve{}
	h := newHarness(t, cfg, &fakeBMC{power: bmc.PowerOn}, nil)
	cluster, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "x"})
	if !errors.Is(err, ErrNoServe) || !strings.Contains(err.Error(), "coreos.serve") {
		t.Fatalf("err = %v", err)
	}
	if cluster != nil {
		t.Error("nothing was started, so nothing is returned to keep")
	}
	if seq := h.bmc.sequence(); len(seq) != 0 {
		t.Errorf("the running node is left alone: %v", seq)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "x-kubeconfig")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no kubeconfig is left for a node that was never started: %v", err)
	}
}

func TestCreate_GivesUpAfterTheAttemptsAndKeepsTheNode(t *testing.T) {
	h := newHarness(t, testConfig(t), &fakeBMC{bootsAfter: 5}, nil)
	cluster, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "x"})
	var be *capi.BootstrapError
	if !errors.As(err, &be) || be.Operation != "boot" || !errors.Is(err, ErrAttemptsExhausted) ||
		!errors.Is(err, ErrBootTimeout) {
		t.Fatalf("err = %v", err)
	}
	if n := strings.Count(strings.Join(h.bmc.sequence(), ","), "insert:"); n != 2 {
		t.Errorf("want exactly Boot.Attempts boots, got %d", n)
	}
	if cluster == nil || cluster.Name != "x" || !hasPKI(cluster.ProviderSecrets) {
		t.Errorf("a node was booted with this PKI: it is returned to keep, got %+v", cluster)
	}
}

func TestCreate_BMCFailureIsFinal(t *testing.T) {
	h := newHarness(t, testConfig(t), &fakeBMC{insertErr: errors.New("redfish: 500")}, nil)
	cluster, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "x"})
	if err == nil || !strings.Contains(err.Error(), "redfish: 500") || cluster != nil {
		t.Fatalf("err = %v, cluster = %+v", err, cluster)
	}
	if n := strings.Count(strings.Join(h.bmc.sequence(), ","), "insert:"); n != 1 {
		t.Errorf("a BMC error is not retried as a boot attempt: %v", h.bmc.sequence())
	}
}

func TestCreate_KubernetesTimeoutKeepsTheNode(t *testing.T) {
	h := newHarness(t, testConfig(t), nil, nil)
	h.node.notReadyFor = 1 << 30
	h.b.timeouts.Kubernetes = 50 * time.Millisecond
	cluster, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "x"})
	var be *capi.BootstrapError
	if !errors.As(err, &be) || be.Operation != "kubernetes" ||
		!errors.Is(err, ErrKubernetesTimeout) {
		t.Fatalf("err = %v", err)
	}
	if cluster == nil || !hasPKI(cluster.ProviderSecrets) {
		t.Error("the running node is returned with its PKI")
	}
}

func TestCreate_ManualBootWritesTheOutputAndDrivesNoBMC(t *testing.T) {
	cfg := testConfig(t)
	cfg.Boot.Method = bmc.BootMethodManual
	cfg.Boot.Timeout = 5 * time.Second
	cfg.Machine.BMC = bmc.Credentials{}
	cfg.Serve = Serve{}
	cfg.ISO.Output = filepath.Join(t.TempDir(), "out", "bootstrap.iso")
	h := newHarness(t, cfg, &fakeBMC{}, nil)
	go func() {
		// The operator boots the machine from the output once it exists.
		for range 500 {
			if iso, err := os.ReadFile(cfg.ISO.Output); err == nil {
				h.node.start(serverCAOf(t, iso))
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	cluster, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if seq := h.bmc.sequence(); len(seq) != 0 {
		t.Errorf("a manual boot touches no BMC: %v", seq)
	}
	st, err := os.Stat(cfg.ISO.Output)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the output is kept, private: %v %v", st, err)
	}
	if err := h.b.Delete(context.Background(), cluster); err != nil {
		t.Fatal(err)
	}
	if seq := h.bmc.sequence(); len(seq) != 0 {
		t.Errorf("a manual delete touches no BMC: %v", seq)
	}
	if _, err := os.Stat(cfg.ISO.Output); err != nil {
		t.Errorf("delete leaves the output to its owner: %v", err)
	}
}

func TestCreate_ValidatesFirst(t *testing.T) {
	cfg := testConfig(t)
	cfg.ISO = ISO{URL: "https://example.com/fcos.iso"}
	cfg.Boot.Method = bmc.BootMethodHTTP
	h := newHarness(t, cfg, nil, nil)
	cluster, err := h.b.Create(context.Background(), capi.BootstrapOptions{})
	var be *capi.BootstrapError
	if !errors.As(err, &be) || be.Operation != "validate" || cluster != nil {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"iso sha256 is required", `boot method "http"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
}

func TestConfig_DefaultsAndValidation(t *testing.T) {
	cfg := Config{}.withDefaults()
	if cfg.Boot.Method != bmc.BootMethodAuto || cfg.Boot.Attempts != 3 ||
		cfg.Boot.Timeout != bmc.DefaultBootTimeout || cfg.K3s.URL != DefaultK3sURL ||
		cfg.K3s.SHA256 != DefaultK3sSHA256 || cfg.APIPort != 6443 {
		t.Errorf("defaults = %+v", cfg)
	}
	err := cfg.Validate()
	for _, want := range []string{"machine address", "bmc address", "iso url is required"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("validation lacks %q: %v", want, err)
		}
	}

	bad := testConfig(t)
	bad.ISO.SHA256 = "abc"
	bad.K3s = K3s{URL: "https://x/k3s"}
	bad.Ignition = `{"ignition":{}}`
	bad.KernelArgs = []string{"ip=dhcp", "a b", "x#y"}
	bad.Serve = Serve{Listen: "8087", URL: "ftp://x"}
	bad.Boot.Method = bmc.BootMethodManual
	err = bad.withDefaults().Validate()
	for _, want := range []string{
		`iso sha256 "abc"`,
		"k3s url and sha256 are set together",
		"ignition: ignition.version is required",
		`kernel argument "a b"`,
		`kernel argument "x#y"`,
		`serve listen "8087"`,
		`serve url "ftp://x"`,
		"iso output is required with a manual boot",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("validation lacks %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), `"ip=dhcp"`) {
		t.Errorf("a valid kernel argument is accepted: %v", err)
	}
	both := testConfig(t)
	both.Upload = true
	if err := both.withDefaults().Validate(); err == nil ||
		!strings.Contains(err.Error(), "serve and upload are exclusive") {
		t.Errorf("serve with upload: %v", err)
	}
	upload := testConfig(t)
	upload.Serve, upload.Upload = Serve{}, true
	if err := upload.withDefaults().Validate(); err != nil {
		t.Errorf("upload alone: %v", err)
	}
	if err := testConfig(t).withDefaults().Validate(); err != nil {
		t.Errorf("valid config rejected: %v", err)
	}
	local := testConfig(t)
	local.ISO.SHA256 = ""
	if err := local.withDefaults().Validate(); err != nil {
		t.Errorf("a local ISO needs no SHA-256: %v", err)
	}
}

func TestDelete_EjectsAndPowersOff(t *testing.T) {
	h := newHarness(t, testConfig(t), nil, nil)
	cluster, err := h.b.Create(context.Background(), capi.BootstrapOptions{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.b.Delete(context.Background(), cluster); err != nil {
		t.Fatal(err)
	}
	seq := h.bmc.sequence()
	if tail := strings.Join(seq[len(seq)-2:], ","); tail != "eject,power-off" {
		t.Errorf("delete calls = %v", seq)
	}
	if _, err := os.Stat(cluster.KubeconfigPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("kubeconfig must be removed: %v", err)
	}
	if h.node.answers(serverCAOf(t, h.bmc.read)) {
		t.Error("the node is off")
	}
}

func TestDelete_WithoutACreateStillPowersOff(t *testing.T) {
	h := newHarness(t, testConfig(t), &fakeBMC{power: bmc.PowerOn}, nil)
	if err := h.b.Delete(context.Background(), &capi.Cluster{Name: "x-bootstrap"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(h.bmc.sequence(), ","); got != "eject,power-off" {
		t.Errorf("delete calls = %v", got)
	}
}

func TestExists(t *testing.T) {
	p := testPKI(t)
	node := &fakeNode{}
	node.start(p.ServerCA.Cert)

	h := newHarness(t, testConfig(t), nil, node)
	if up, err := h.b.Exists(context.Background(), "x"); err != nil || up {
		t.Errorf("without secrets no node can be recognized: %v %v", up, err)
	}
	cfg := testConfig(t)
	cfg.Secrets = testPKI(t).Secrets()
	h = newHarness(t, cfg, nil, node)
	if up, err := h.b.Exists(context.Background(), "x"); err != nil || up {
		t.Errorf("a node of another PKI is not this cluster's: %v %v", up, err)
	}
	cfg.Secrets = map[string]string{SecretPrefix + "server-ca.crt": "x"}
	h = newHarness(t, cfg, nil, node)
	if _, err := h.b.Exists(context.Background(), "x"); err == nil {
		t.Error("a partial PKI is an error")
	}
}

func TestBootstrapper_APIPort(t *testing.T) {
	cfg := testConfig(t)
	cfg.APIPort = 16443
	cfg.Machine.Address = "127.0.0.1"
	b := New(cfg, WithLogger(logging.Nop()), WithBMC(&fakeBMC{}))
	if got := b.server(); got != "https://127.0.0.1:"+strconv.Itoa(16443) {
		t.Errorf("server = %s", got)
	}
	cfg.Machine.Address = "fd00::50"
	cfg.APIPort = 0
	b = New(cfg, WithLogger(logging.Nop()), WithBMC(&fakeBMC{}))
	if got := b.server(); got != "https://[fd00::50]:6443" {
		t.Errorf("server = %s", got)
	}
}
