// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package bmc

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bmc-toolbox/bmclib/v2/providers/intelamt"
)

// MediaUploader is implemented by BMCs that take an ISO pushed to them
// instead of fetching it from a URL: Redfish VirtualMedia.InsertMedia with
// TransferMethod=Upload. The BMC stages the image and mounts it as its
// virtual CD; EjectMedia unmounts it (and on BMCs that stage uploads, such
// as NanoKVM, deletes it).
type MediaUploader interface {
	// UploadMedia uploads the ISO at path and inserts it; armed has the same
	// meaning as for Client.InsertMedia.
	UploadMedia(ctx context.Context, path string) (armed bool, err error)
	// MediaInserted reports whether the BMC has an image named like path's
	// file inserted: what a retry checks before uploading the same image
	// again.
	MediaInserted(ctx context.Context, path string) (bool, error)
}

// MediaProber is a BMC that can say, before anything is built, whether it
// takes an uploaded image (a CD or DVD virtual media member).
type MediaProber interface {
	// ProbeMedia returns nil when the BMC takes an uploaded image, else an
	// error naming what it serves (ErrUnsupported when nothing fits).
	ProbeMedia(ctx context.Context) error
}

// ProbeMedia implements MediaProber: the BMC takes an uploaded image when
// a manager has a CD or DVD virtual media member.
func (b *Lib) ProbeMedia(ctx context.Context) error {
	s, err := b.redfishSession()
	if err != nil {
		return err
	}
	_, err = s.cdMedia(ctx)
	return err
}

const (
	// redfishRequestTimeout bounds one Redfish discovery request.
	redfishRequestTimeout = 30 * time.Second
	// uploadFloorRate is the slowest transfer the upload budget allows for:
	// an image too large to send at this rate within the configured timeout
	// gets size/uploadFloorRate (NanoKVM takes about 2.7 MB/s).
	uploadFloorRate = 1 << 20 // bytes per second
	// redfishErrorBody caps how much of an error response is read.
	redfishErrorBody = 64 << 10
	// redfishErrorText caps how much of an error body an error carries.
	redfishErrorText = 512
)

// redfishMediaTypes are the VirtualMedia MediaTypes an ISO is inserted into,
// in order of preference.
var redfishMediaTypes = []string{"CD", "DVD"}

// UploadMedia implements MediaUploader over Redfish: it finds the CD (or
// DVD) VirtualMedia member through the service root, Managers and their
// VirtualMedia collections, and POSTs the ISO at path to the member's
// InsertMedia action as multipart/form-data (an InsertMediaRequestBody part
// with TransferMethod=Upload, then the image as part "Image" named like the
// file), streamed from the file with an exact Content-Length. The BMC
// answers once the image is staged and mounted. The connection uses the
// address, credentials (HTTP basic auth) and TLS settings of the Redfish
// provider (https, the BMC's self-signed certificate accepted). Intel AMT
// has no Redfish virtual media and reports ErrUnsupported. The POST gets
// DefaultUploadTimeout, or longer for an image too large to send at
// 1 MiB/s within it, and logs its progress.
func (b *Lib) UploadMedia(ctx context.Context, path string) (bool, error) {
	fail := func(err error) (bool, error) {
		return false, &Error{Op: "upload-media", Err: fmt.Errorf("%s: %w", b.creds.Address, err)}
	}
	rf, err := b.redfishSession()
	if err != nil {
		return fail(err)
	}
	defer rf.client.CloseIdleConnections()
	f, err := os.Open(path) //nolint:gosec // the bootstrapper's own image
	if err != nil {
		return fail(fmt.Errorf("opening the image: %w", err))
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fail(fmt.Errorf("reading the image: %w", err))
	}

	vm, err := rf.cdMedia(ctx)
	if err != nil {
		return fail(err)
	}
	target, err := vm.insertTarget(rf)
	if err != nil {
		return fail(err)
	}
	b.logger.Debug(
		ctx,
		fmt.Sprintf("bmc %s: virtual media %s takes uploads at %s", b.creds.Address, vm.ID, target),
	)

	budget := b.uploadBudget(st.Size())
	uctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if err := b.upload(uctx, rf, target, f, st.Size(), filepath.Base(path)); err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			err = fmt.Errorf("upload not finished within %s: %w", budget, err)
		}
		return fail(err)
	}
	return false, nil
}

// MediaInserted implements MediaUploader: the CD (or DVD) VirtualMedia
// member reports Inserted with an Image named like path's file.
func (b *Lib) MediaInserted(ctx context.Context, path string) (bool, error) {
	rf, err := b.redfishSession()
	if err != nil {
		return false, err
	}
	defer rf.client.CloseIdleConnections()
	vm, err := rf.cdMedia(ctx)
	if err != nil {
		return false, &Error{Op: "media-inserted", Err: fmt.Errorf("%s: %w", b.creds.Address, err)}
	}
	return vm.Inserted && vm.Image != "" && pathpkg.Base(vm.Image) == filepath.Base(path), nil
}

// uploadBudget is the time an upload of size bytes gets.
func (b *Lib) uploadBudget(size int64) time.Duration {
	return max(b.uploadTimeout, time.Duration(size/uploadFloorRate)*time.Second)
}

// redfishSession opens a Redfish conversation with the BMC; Intel AMT has
// no Redfish virtual media.
func (b *Lib) redfishSession() (*redfishSession, error) {
	if p := b.preferredProvider(); p == intelamt.ProviderName {
		return nil, fmt.Errorf("intel amt has no redfish virtual media: %w", ErrUnsupported)
	}
	base, err := b.redfishBase()
	if err != nil {
		return nil, err
	}
	return &redfishSession{
		base:   base,
		client: redfishHTTPClient(),
		user:   b.creds.Username,
		pass:   b.creds.Password,
	}, nil
}

// redfishBase is the Redfish service URL the Redfish provider talks to:
// https on the address's port (443 when none).
func (b *Lib) redfishBase() (*url.URL, error) {
	host, port, _, err := parseAddress(b.creds.Address)
	if err != nil {
		return nil, err
	}
	hostport := host
	if strings.Contains(host, ":") {
		hostport = "[" + host + "]"
	}
	if port > 0 {
		hostport = net.JoinHostPort(host, strconv.Itoa(port))
	}
	return &url.URL{Scheme: "https", Host: hostport}, nil
}

// redfishHTTPClient matches the TLS settings of bmclib's Redfish provider,
// which accepts the self-signed certificate a BMC serves. It sets no overall
// timeout: discovery requests carry their own, the upload the upload's.
func redfishHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, //nolint:gosec // as bmclib's Redfish provider: BMCs serve self-signed certificates
			},
			DialContext: (&net.Dialer{
				Timeout:   redfishRequestTimeout,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout: redfishRequestTimeout,
			DisableKeepAlives:   true,
		},
	}
}

// redfishSession is one Redfish conversation with basic auth.
type redfishSession struct {
	base       *url.URL
	client     *http.Client
	user, pass string
}

// ref resolves an @odata.id against the service URL.
func (s *redfishSession) ref(id string) (string, error) {
	u, err := url.Parse(id)
	if err != nil {
		return "", fmt.Errorf("redfish reference %q: %w", id, err)
	}
	return s.base.ResolveReference(u).String(), nil
}

func (s *redfishSession) newRequest(
	ctx context.Context,
	method, target string,
	body io.Reader,
) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(s.user, s.pass)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("OData-Version", "4.0")
	return req, nil
}

// get decodes the resource at the @odata.id id into out.
func (s *redfishSession) get(ctx context.Context, id string, out any) error {
	target, err := s.ref(id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, redfishRequestTimeout)
	defer cancel()
	req, err := s.newRequest(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return statusError("GET", id, resp)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("GET %s: decoding the response: %w", id, err)
	}
	return nil
}

type odataRef struct {
	ID string `json:"@odata.id"`
}

type redfishCollection struct {
	Members []odataRef `json:"Members"`
}

type redfishVirtualMedia struct {
	ID         string   `json:"@odata.id"`
	MediaTypes []string `json:"MediaTypes"`
	Image      string   `json:"Image"`
	Inserted   bool     `json:"Inserted"`
	Actions    map[string]struct {
		Target string `json:"target"`
	} `json:"Actions"`
}

// insertTarget is the member's InsertMedia action URL.
func (vm *redfishVirtualMedia) insertTarget(s *redfishSession) (string, error) {
	action := vm.Actions["#VirtualMedia.InsertMedia"].Target
	if action == "" {
		return "", fmt.Errorf(
			"virtual media %s has no #VirtualMedia.InsertMedia action: %w",
			vm.ID,
			ErrUnsupported,
		)
	}
	return s.ref(action)
}

// cdMedia walks the service root, its Managers and their VirtualMedia
// collections to the first member that takes a CD, else the first that
// takes a DVD.
func (s *redfishSession) cdMedia(ctx context.Context) (*redfishVirtualMedia, error) {
	var root struct {
		Managers odataRef `json:"Managers"`
	}
	if err := s.get(ctx, "/redfish/v1/", &root); err != nil {
		return nil, err
	}
	if root.Managers.ID == "" {
		root.Managers.ID = "/redfish/v1/Managers"
	}
	var managers redfishCollection
	if err := s.get(ctx, root.Managers.ID, &managers); err != nil {
		return nil, err
	}
	var candidates []redfishVirtualMedia
	for _, m := range managers.Members {
		var manager struct {
			VirtualMedia odataRef `json:"VirtualMedia"`
		}
		if err := s.get(ctx, m.ID, &manager); err != nil {
			return nil, err
		}
		if manager.VirtualMedia.ID == "" {
			continue
		}
		var media redfishCollection
		if err := s.get(ctx, manager.VirtualMedia.ID, &media); err != nil {
			return nil, err
		}
		for _, ref := range media.Members {
			var vm redfishVirtualMedia
			if err := s.get(ctx, ref.ID, &vm); err != nil {
				return nil, err
			}
			if vm.ID == "" {
				vm.ID = ref.ID
			}
			candidates = append(candidates, vm)
		}
	}
	for _, kind := range redfishMediaTypes {
		for i := range candidates {
			if slices.ContainsFunc(candidates[i].MediaTypes, func(t string) bool {
				return strings.EqualFold(t, kind)
			}) {
				return &candidates[i], nil
			}
		}
	}
	found := make([]string, 0, len(candidates))
	for i := range candidates {
		found = append(found, candidates[i].ID+" "+strings.Join(candidates[i].MediaTypes, "/"))
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("no virtual media under any manager: %w", ErrUnsupported)
	}
	return nil, fmt.Errorf(
		"no CD or DVD virtual media under any manager (found %s): %w",
		strings.Join(found, ", "),
		ErrUnsupported,
	)
}

// insertMediaRequest is the InsertMediaRequestBody part of an upload.
type insertMediaRequest struct {
	Image          string `json:"Image"`
	TransferMethod string `json:"TransferMethod"`
	Inserted       bool   `json:"Inserted"`
	WriteProtected bool   `json:"WriteProtected"`
}

// uploadBody is the multipart/form-data body of an upload: the
// InsertMediaRequestBody part, then the image as part "Image", streamed
// from f. length is exact.
func uploadBody(
	f io.Reader,
	size int64,
	filename string,
) (body io.Reader, contentType string, length int64, err error) {
	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	meta, err := json.Marshal(insertMediaRequest{
		Image:          filename,
		TransferMethod: "Upload",
		Inserted:       true,
		WriteProtected: true,
	})
	if err != nil {
		return nil, "", 0, err
	}
	part, err := mw.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="InsertMediaRequestBody"`},
		"Content-Type":        {"application/json"},
	})
	if err != nil {
		return nil, "", 0, err
	}
	if _, err := part.Write(meta); err != nil {
		return nil, "", 0, err
	}
	if _, err := mw.CreateFormFile("Image", filename); err != nil {
		return nil, "", 0, err
	}
	prefix := bytes.Clone(head.Bytes())
	head.Reset()
	// The image's bytes go between the part header and the closing boundary
	// exactly as the writer would have written them.
	if err := mw.Close(); err != nil {
		return nil, "", 0, err
	}
	suffix := bytes.Clone(head.Bytes())
	length = int64(len(prefix)) + size + int64(len(suffix))
	return io.MultiReader(
		bytes.NewReader(prefix),
		f,
		bytes.NewReader(suffix),
	), mw.FormDataContentType(), length, nil
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// upload POSTs the image f (size bytes, named filename) to target, logging
// progress.
func (b *Lib) upload(
	ctx context.Context,
	rf *redfishSession,
	target string,
	f io.Reader,
	size int64,
	filename string,
) error {
	src := &countingReader{r: f}
	body, contentType, length, err := uploadBody(src, size, filename)
	if err != nil {
		return err
	}
	req, err := rf.newRequest(ctx, http.MethodPost, target, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	req.ContentLength = length

	start := time.Now()
	deadline, _ := ctx.Deadline()
	b.logger.Info(ctx, fmt.Sprintf("bmc %s: uploading %s (%s) to the BMC, allowing %s",
		b.creds.Address,
		filename,
		mebibytes(size),
		time.Until(deadline).Round(time.Second)),
	)
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(b.uploadProgress)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				b.logger.Debug(ctx, fmt.Sprintf("bmc %s: uploaded %s of %s",
					b.creds.Address,
					rate(src.n.Load(), time.Since(start)),
					mebibytes(size)),
				)
			}
		}
	}()
	resp, err := rf.client.Do(req)
	close(done)
	if err != nil {
		return fmt.Errorf("POST %s after %s sent: %w", req.URL.Path, mebibytes(src.n.Load()), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return statusError("POST", req.URL.Path, resp)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, redfishErrorBody))
	b.logger.Info(ctx, fmt.Sprintf("bmc %s: %s staged and inserted (%s)",
		b.creds.Address,
		filename,
		rate(size, time.Since(start))),
	)
	return nil
}

// rate renders n bytes sent over d as "<n> MiB in <d> (<r> MiB/s)".
func rate(n int64, d time.Duration) string {
	perSecond := 0.0
	if d > 0 {
		perSecond = float64(n) / (1 << 20) / d.Seconds()
	}
	return fmt.Sprintf("%s in %s (%.2f MiB/s)", mebibytes(n), d.Round(time.Second), perSecond)
}

func mebibytes(n int64) string {
	return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
}

// statusError describes a failed Redfish request: the method, path and
// status code, and the Redfish error message (else the body, trimmed).
func statusError(method, path string, resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, redfishErrorBody))
	msg := redfishMessage(raw)
	if msg == "" {
		return fmt.Errorf("%s %s: HTTP %d", method, path, resp.StatusCode)
	}
	return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, msg)
}

// redfishMessage extracts error.message and the extended info messages of
// a Redfish error, or returns the body trimmed.
func redfishMessage(raw []byte) string {
	var e struct {
		Error struct {
			Code     string `json:"code"`
			Message  string `json:"message"`
			Extended []struct {
				Message string `json:"Message"`
			} `json:"@Message.ExtendedInfo"`
		} `json:"error"`
	}
	var parts []string
	if json.Unmarshal(raw, &e) == nil {
		if e.Error.Message != "" {
			parts = append(parts, e.Error.Message)
		}
		for _, x := range e.Error.Extended {
			if x.Message != "" && x.Message != e.Error.Message {
				parts = append(parts, x.Message)
			}
		}
	}
	msg := strings.Join(parts, "; ")
	if msg == "" {
		msg = strings.Join(strings.Fields(string(raw)), " ")
	}
	if len(msg) > redfishErrorText {
		msg = msg[:redfishErrorText] + "..."
	}
	return msg
}
