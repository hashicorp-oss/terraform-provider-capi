// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/bmc"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/logging"
)

// TestE2E builds a customized ISO from a real stock Fedora CoreOS live ISO
// for a VM the caller boots, then waits for that VM's Kubernetes API to
// answer /readyz to the generated admin credentials and for its node to be
// Ready. Without COREOS_E2E_BMC it boots nothing itself (boot method
// manual); with it, the bootstrapper uploads the ISO to that Redfish BMC
// (InsertMedia, TransferMethod=Upload), arms a one-shot CD boot and powers
// the machine, as a pivot does. Skipped unless COREOS_E2E_ISO is set.
//
//	COREOS_E2E_ISO       the stock live ISO (a local path, or an https URL with COREOS_E2E_SHA256)
//	COREOS_E2E_OUT       where the customized ISO is written (required)
//	COREOS_E2E_SECRETS   JSON file keeping the PKI across runs (default <OUT>.pki.json), so a
//	                     run reaches a VM booted from an earlier run's ISO
//	COREOS_E2E_ADDRESS   address the API is reached at (default 127.0.0.1)
//	COREOS_E2E_PORT      port the API is reached at (default 16443, forwarded to the VM's 6443)
//	COREOS_E2E_WAIT      how long to wait for /readyz (default 5m, at most 5m, or 20m with a
//	                     BMC); 0 only builds
//	COREOS_E2E_IGNITION  optional file with an extra Ignition config to merge
//	COREOS_E2E_HOSTNAME  the node's hostname (default coreos-e2e)
//	COREOS_E2E_BMC       host:port of a Redfish BMC that takes uploads; with
//	                     COREOS_E2E_BMC_USER and COREOS_E2E_BMC_PASSWORD
//	COREOS_E2E_DELETE    tear the node down afterwards (eject, power off)
//
// Against a real machine (it is powered off or cycled, but nothing is
// written to its disk), e.g. a NUC behind a pi-bmc NanoKVM:
//
//	COREOS_E2E_ISO=$PWD/fcos-live.iso COREOS_E2E_OUT=/tmp/hw/bootstrap.iso \
//	  COREOS_E2E_ADDRESS=10.1.40.22 COREOS_E2E_PORT=6443 COREOS_E2E_WAIT=15m \
//	  COREOS_E2E_BMC=10.0.147.7:443 COREOS_E2E_BMC_USER=... COREOS_E2E_BMC_PASSWORD=... \
//	  go test ./internal/capi/coreos -run TestE2E -v -timeout 55m
//
// The admin kubeconfig is left next to the ISO as coreos-e2e-kubeconfig.
// Build, boot, wait (the build and the wait can also be one run, booting
// the VM while it waits; the host's memlock limit breaks QEMU's io_uring,
// so QEMU runs in a container):
//
//	COREOS_E2E_ISO=$PWD/fcos-live.iso COREOS_E2E_OUT=/tmp/e2e/custom.iso COREOS_E2E_WAIT=0 \
//	  go test ./internal/capi/coreos -run TestE2E -v
//
//	podman run --rm -d --name coreos-e2e --device /dev/kvm -p 16443:16443 \
//	  -v /tmp/e2e:/e2e:ro <an image with qemu-system-x86_64 and OVMF> \
//	  qemu-system-x86_64 -enable-kvm -cpu host -machine q35 -m 4096 -smp 2 \
//	    -bios <the image's OVMF.fd> -boot d -cdrom /e2e/custom.iso -nographic \
//	    -nic user,model=virtio-net-pci,hostfwd=tcp::16443-:6443
//
//	COREOS_E2E_ISO=$PWD/fcos-live.iso COREOS_E2E_OUT=/tmp/e2e/custom.iso \
//	  COREOS_E2E_ADDRESS=127.0.0.1 COREOS_E2E_PORT=16443 \
//	  go test ./internal/capi/coreos -run TestE2E -v -timeout 15m
//
// The VM needs no disk; 4 GiB of RAM holds the root image (fromram) and
// k3s. It needs internet access: Ignition fetches the k3s binary at boot.
func TestE2E(t *testing.T) {
	src := os.Getenv("COREOS_E2E_ISO")
	if src == "" {
		t.Skip("COREOS_E2E_ISO not set")
	}
	out := os.Getenv("COREOS_E2E_OUT")
	if out == "" {
		t.Fatal("COREOS_E2E_OUT is required: the customized ISO is written there")
	}
	secretsFile := envOr("COREOS_E2E_SECRETS", out+".pki.json")
	port, err := strconv.Atoi(envOr("COREOS_E2E_PORT", "16443"))
	if err != nil {
		t.Fatalf("COREOS_E2E_PORT: %v", err)
	}
	wait, err := time.ParseDuration(envOr("COREOS_E2E_WAIT", "5m"))
	if err != nil {
		t.Fatalf("COREOS_E2E_WAIT: %v", err)
	}
	// With a real BMC (COREOS_E2E_BMC) the bootstrapper uploads the ISO,
	// boots it and powers the machine itself; a first boot over a slow
	// virtual CD takes minutes, so the cap is higher than for a VM.
	bmcAddress := os.Getenv("COREOS_E2E_BMC")
	if bmcAddress != "" {
		wait = min(wait, 20*time.Minute)
	} else {
		wait = min(wait, 5*time.Minute)
	}
	var extra string
	if p := os.Getenv("COREOS_E2E_IGNITION"); p != "" {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		extra = string(raw)
	}
	secrets, err := readSecretsFile(secretsFile)
	if err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		Machine: Machine{
			Hostname: envOr("COREOS_E2E_HOSTNAME", "coreos-e2e"),
			Address:  envOr("COREOS_E2E_ADDRESS", "127.0.0.1"),
		},
		Boot:     bmc.BootConfig{Method: bmc.BootMethodManual, Timeout: wait, Attempts: 1},
		ISO:      ISO{URL: src, SHA256: os.Getenv("COREOS_E2E_SHA256"), Output: out},
		Ignition: extra,
		Secrets:  secrets,
		APIPort:  port,
	}
	if bmcAddress != "" {
		user, pass := os.Getenv("COREOS_E2E_BMC_USER"), os.Getenv("COREOS_E2E_BMC_PASSWORD")
		if user == "" || pass == "" {
			t.Fatal("COREOS_E2E_BMC needs COREOS_E2E_BMC_USER and COREOS_E2E_BMC_PASSWORD")
		}
		cfg.Machine.BMC = bmc.Credentials{Address: bmcAddress, Username: user, Password: pass}
		cfg.Boot = bmc.BootConfig{
			Method:   bmc.BootMethodVirtualMedia,
			Device:   bmc.BootDeviceCDROM,
			Timeout:  wait,
			Attempts: 1,
		}
		// Pushed to the BMC; nothing is written beside the ISO for a hand boot.
		cfg.Upload = true
		cfg.ISO.Output = ""
	}
	if cfg.Boot.Timeout == 0 {
		cfg.Boot.Timeout = time.Minute // unused: the build-only run returns first
	}
	b := New(cfg,
		WithLogger(logging.Std(log.New(testWriter{t}, "", log.Ltime))),
		WithTempDir(filepath.Dir(out)),
		WithTimeouts(Timeouts{Kubernetes: 2 * time.Minute, Probe: 10 * time.Second}),
	)
	if err := b.cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	const name = "coreos-e2e"
	p, err := b.loadPKI(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSecretsFile(secretsFile, p.Secrets()); err != nil {
		t.Fatal(err)
	}
	t.Logf("PKI kept in %s", secretsFile)

	if wait == 0 {
		if _, _, err := b.buildISO(context.Background(), name, p); err != nil {
			t.Fatal(err)
		}
		t.Logf("boot %s, then run again without COREOS_E2E_WAIT=0", out)
		return
	}
	// The upload has its own budget (see bmc's upload timeout), on top of the
	// boot wait.
	budget := wait + 3*time.Minute
	if bmcAddress != "" {
		budget += 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	cluster, err := b.Create(ctx, capi.BootstrapOptions{Name: name, ProviderSecrets: p.Secrets()})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf(
		"%s answers /readyz and its node is Ready; kubeconfig: %s",
		b.server(),
		cluster.KubeconfigPath,
	)
	// COREOS_E2E_DELETE tears the node down the way the provider does:
	// eject the media, power the machine off.
	if os.Getenv("COREOS_E2E_DELETE") != "" {
		dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer dcancel()
		if err := b.Delete(dctx, cluster); err != nil {
			t.Fatal(err)
		}
		t.Log("bootstrap node torn down: media ejected, machine powered off")
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func readSecretsFile(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var secrets map[string]string
	return secrets, json.Unmarshal(raw, &secrets)
}

func writeSecretsFile(path string, secrets map[string]string) error {
	raw, err := json.MarshalIndent(secrets, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// testWriter sends log lines to the test log.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
