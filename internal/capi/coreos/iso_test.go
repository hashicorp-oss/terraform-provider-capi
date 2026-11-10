// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/liveiso"
)

// fixtureISO writes the liveiso package's CoreOS-like fixture (a 64 KiB
// Ignition embed area, two 256-byte karg areas; see
// ../liveiso/testdata/mkfixture.sh) to a temporary file and returns its
// path, bytes and SHA-256.
func fixtureISO(t *testing.T) (string, []byte, string) {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "liveiso", "testdata", "coreos-fixture.iso.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "stock.iso")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return p, raw, hex.EncodeToString(sum[:])
}

// isoServerFor serves raw at /fcos.iso, counting requests.
func isoServerFor(t *testing.T, raw []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/fcos.iso" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestISOFetcher_DownloadsVerifiesAndCaches(t *testing.T) {
	_, raw, sum := fixtureISO(t)
	srv, hits := isoServerFor(t, raw)
	f := &ISOFetcher{Dir: filepath.Join(t.TempDir(), "cache")}

	got, err := f.Fetch(context.Background(), srv.URL+"/fcos.iso", strings.ToUpper(sum))
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(f.Dir, sum+".iso") {
		t.Errorf("cached at %s", got)
	}
	if b, _ := os.ReadFile(got); !bytes.Equal(b, raw) {
		t.Error("cached copy differs")
	}
	if _, err := f.Fetch(context.Background(), srv.URL+"/fcos.iso", sum); err != nil ||
		hits.Load() != 1 {
		t.Errorf("a verified cached copy is reused: %v, %d downloads", err, hits.Load())
	}

	// A corrupted copy is checked and downloaded again.
	if err := os.WriteFile(got, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Fetch(context.Background(), srv.URL+"/fcos.iso", sum); err != nil ||
		hits.Load() != 2 {
		t.Errorf("a corrupted copy is downloaded again: %v, %d downloads", err, hits.Load())
	}
	if b, _ := os.ReadFile(got); !bytes.Equal(b, raw) {
		t.Error("the corrupted copy was not replaced")
	}
	entries, _ := os.ReadDir(f.Dir)
	if len(entries) != 1 {
		t.Errorf("only the verified copy stays in the cache: %v", entries)
	}
}

func TestISOFetcher_RefusesAMismatch(t *testing.T) {
	_, raw, _ := fixtureISO(t)
	srv, _ := isoServerFor(t, raw)
	f := &ISOFetcher{Dir: filepath.Join(t.TempDir(), "cache")}
	wrong := strings.Repeat("ab", 32)
	if _, err := f.Fetch(context.Background(), srv.URL+"/fcos.iso", wrong); err == nil ||
		!strings.Contains(err.Error(), "want "+wrong) {
		t.Errorf("err = %v", err)
	}
	if entries, _ := os.ReadDir(f.Dir); len(entries) != 0 {
		t.Errorf("nothing unverified stays in the cache: %v", entries)
	}
	if _, err := f.Fetch(context.Background(), srv.URL+"/missing.iso", wrong); err == nil ||
		!strings.Contains(err.Error(), "404") {
		t.Errorf("a missing image: %v", err)
	}
	if _, err := f.Fetch(context.Background(), srv.URL+"/fcos.iso", ""); err == nil {
		t.Error("a download needs a SHA-256")
	}
}

// A URL with userinfo is a working configuration (a mirror behind Basic
// auth); the password reaches the request and nothing else, since the
// errors end up in status.error and last_operation.
func TestISOFetcher_RedactsCredentials(t *testing.T) {
	var auth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization"))
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	ref := strings.Replace(srv.URL, "http://", "http://svc:S3cret@", 1) + "/fcos.iso"
	var logged []string
	f := &ISOFetcher{
		Dir:  filepath.Join(t.TempDir(), "cache"),
		Logf: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) },
	}
	_, err := f.Fetch(context.Background(), ref, strings.Repeat("ab", 32))
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("err = %v, want the 403", err)
	}
	if got, _ := auth.Load().(string); !strings.HasPrefix(got, "Basic ") {
		t.Errorf("Authorization = %q, want the userinfo sent as Basic auth", got)
	}
	for _, s := range append(logged, err.Error()) {
		if strings.Contains(s, "S3cret") {
			t.Errorf("%q carries the password", s)
		}
		if !strings.Contains(s, "svc:xxxxx@") {
			t.Errorf("%q does not name the redacted URL", s)
		}
	}
	if redactedURL("::not a url") != "::not a url" {
		t.Error("an unparsable ref is reported as it is")
	}
}

func TestISOFetcher_LocalPath(t *testing.T) {
	p, _, sum := fixtureISO(t)
	f := &ISOFetcher{Dir: t.TempDir()}
	if got, err := f.Fetch(context.Background(), p, ""); err != nil || got != p {
		t.Errorf("a local path is used as it is: %q %v", got, err)
	}
	if got, err := f.Fetch(context.Background(), p, sum); err != nil || got != p {
		t.Errorf("a local path with a matching sum: %q %v", got, err)
	}
	if _, err := f.Fetch(context.Background(), p, strings.Repeat("0", 64)); err == nil {
		t.Error("a local path with another sum is refused")
	}
	if _, err := f.Fetch(context.Background(), p+".missing", ""); err == nil {
		t.Error("a missing local path is an error")
	}
}

func TestCustomize(t *testing.T) {
	src, raw, _ := fixtureISO(t)
	dst := filepath.Join(t.TempDir(), "out", "custom.iso")
	ign := []byte(`{"ignition":{"version":"3.4.0"}}`)
	if err := Customize(dst, src, CustomizeOptions{
		Ignition:   ign,
		KernelArgs: KernelArgs([]string{"ip=dhcp"}),
	}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 || st.Size() != int64(len(raw)) {
		t.Errorf("customized ISO: mode %v, size %d", st.Mode(), st.Size())
	}
	out, _ := os.ReadFile(dst)
	if !bytes.Contains(
		out,
		[]byte("ignition.platform.id=metal coreos.liveiso.fromram enforcing=0 ip=dhcp\n"),
	) {
		t.Error("kernel arguments missing from the customized ISO")
	}
	if got := ignitionFromISO(t, out); !bytes.Equal(got, ign) {
		t.Errorf("embedded Ignition = %s", got)
	}

	noise := make([]byte, 256<<10)
	_, _ = rand.Read(noise)
	big := fmt.Appendf(nil, `{"ignition":{"version":"3.4.0"},"x":%q}`,
		base64.StdEncoding.EncodeToString(noise))
	err = Customize(dst, src, CustomizeOptions{Ignition: big})
	if !errors.Is(err, liveiso.ErrTooLarge) ||
		!strings.Contains(err.Error(), "storage.files[].contents.source") {
		t.Errorf("a config too large for the embed area: %v", err)
	}
	if err := Customize(
		dst,
		filepath.Join(t.TempDir(), "none.iso"),
		CustomizeOptions{},
	); err == nil {
		t.Error("a missing stock ISO is an error")
	}
}

// ignitionFromISO extracts config.ign from a customized ISO's embed area.
func ignitionFromISO(t *testing.T, iso []byte) []byte {
	t.Helper()
	img, err := liveiso.Open(bytes.NewReader(iso))
	if err != nil {
		t.Fatal(err)
	}
	area, err := img.ReadFile("images/ignition.img")
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(area))
	if err != nil {
		t.Fatalf("embed area is not gzip: %v", err)
	}
	zr.Multistream(false)
	archive, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	// One newc entry: a 110-byte header, the name, then the data, each
	// padded to four bytes.
	field := func(i int) int {
		v, err := strconv.ParseUint(string(archive[6+8*i:14+8*i]), 16, 32)
		if err != nil {
			t.Fatal(err)
		}
		return int(v)
	}
	size, nameSize := field(6), field(11)
	if name := string(archive[110 : 110+nameSize-1]); name != "config.ign" {
		t.Fatalf("first initrd entry is %q", name)
	}
	start := (110 + nameSize + 3) &^ 3
	return archive[start : start+size]
}
