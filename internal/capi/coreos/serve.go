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
	"strings"
	"sync"
	"time"
)

// ISOHandler serves the file at path as /<name>, with Range support (BMCs
// read virtual media in pieces) and nothing else.
func ISOHandler(name, path string, logf func(string, ...any)) http.Handler {
	var once sync.Map
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+name {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		f, err := os.Open(path) //nolint:gosec // the bootstrapper's own file
		if err != nil {
			http.Error(w, "image unavailable", http.StatusServiceUnavailable)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			http.Error(w, "image unavailable", http.StatusServiceUnavailable)
			return
		}
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if _, seen := once.LoadOrStore(host, true); !seen && logf != nil {
			logf("%s is reading %s", host, name)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, name, st.ModTime(), f)
	})
}

// isoServer serves one customized ISO while a node boots from it.
type isoServer struct {
	srv *http.Server
	// addr is the address the server listens on.
	addr string
	url  string
	done chan struct{}
}

// startISOServer serves path at <baseURL>/<name> from listen.
func startISOServer(
	listen, baseURL, name, path string,
	logf func(string, ...any),
) (*isoServer, error) {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, fmt.Errorf("serving the ISO on %s: %w", listen, err)
	}
	s := &isoServer{
		srv: &http.Server{
			Handler:           ISOHandler(name, path, logf),
			ReadHeaderTimeout: 30 * time.Second,
		},
		addr: ln.Addr().String(),
		url:  strings.TrimSuffix(baseURL, "/") + "/" + name,
		done: make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) &&
			logf != nil {
			logf("ISO server on %s: %v", listen, err)
		}
	}()
	return s, nil
}

// URL is where the BMC fetches the ISO.
func (s *isoServer) URL() string { return s.url }

// Close stops the server, letting reads in flight finish for a moment.
func (s *isoServer) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.srv.Shutdown(ctx); err != nil {
		_ = s.srv.Close()
	}
	<-s.done
}
