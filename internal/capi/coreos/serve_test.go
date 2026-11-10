// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func testImage(t *testing.T) (string, []byte) {
	t.Helper()
	data := []byte(strings.Repeat("0123456789", 1000))
	p := filepath.Join(t.TempDir(), "x.iso")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p, data
}

func TestISOHandler(t *testing.T) {
	path, data := testImage(t)
	srv := httptest.NewServer(ISOHandler("bm-bootstrap.iso", path, nil))
	defer srv.Close()
	url := srv.URL + "/bm-bootstrap.iso"

	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != string(data) ||
		resp.Header.Get("Accept-Ranges") != "bytes" {
		t.Errorf(
			"GET = %s, %d bytes, Accept-Ranges %q",
			resp.Status,
			len(body),
			resp.Header.Get("Accept-Ranges"),
		)
	}

	// BMCs read virtual media in ranges.
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Range", "bytes=2048-2057")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || string(body) != string(data[2048:2058]) ||
		resp.Header.Get("Content-Range") != "bytes 2048-2057/10000" {
		t.Errorf("range = %s %q %q", resp.Status, body, resp.Header.Get("Content-Range"))
	}

	resp, err = http.Head(url)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength != int64(len(data)) {
		t.Errorf("HEAD = %s, length %d", resp.Status, resp.ContentLength)
	}

	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/other.iso", http.StatusNotFound},
		{http.MethodGet, "/", http.StatusNotFound},
		{http.MethodPost, "/bm-bootstrap.iso", http.StatusMethodNotAllowed},
	} {
		req, _ := http.NewRequest(c.method, srv.URL+c.path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, resp.StatusCode, c.want)
		}
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	resp, err = http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a removed image: %s", resp.Status)
	}
}

func TestISOServer_StartAndClose(t *testing.T) {
	path, data := testImage(t)
	var (
		mu     sync.Mutex
		logged []string
	)
	s, err := startISOServer("127.0.0.1:0", "http://placeholder:8087/", "x.iso", path,
		func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			logged = append(logged, format)
		})
	if err != nil {
		t.Fatal(err)
	}
	if s.URL() != "http://placeholder:8087/x.iso" {
		t.Errorf("URL = %q", s.URL())
	}
	// The server binds a real port; the BMC's URL is only advertised.
	resp, err := http.Get("http://" + s.addr + "/x.iso")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	mu.Lock()
	if len(body) != len(data) || len(logged) != 1 {
		t.Errorf("served %d bytes, logged %v", len(body), logged)
	}
	mu.Unlock()
	s.Close()
	if _, err := http.Get("http://" + s.addr + "/x.iso"); err == nil {
		t.Error("a closed server must not answer")
	}

	if _, err := startISOServer("256.0.0.1:x", "http://x", "x.iso", path, nil); err == nil {
		t.Error("an invalid listen address must fail")
	}
}
