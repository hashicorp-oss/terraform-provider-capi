// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package bmc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/logging"
)

const (
	testBMCUser = "admin"
	testBMCPass = "s3cret"
	cdInsert    = "/redfish/v1/Managers/1/VirtualMedia/CD/Actions/VirtualMedia.InsertMedia"
)

// receivedUpload is what the fake Redfish service read from an InsertMedia
// POST.
type receivedUpload struct {
	path          string
	parts         []string // form names in order
	filename      string
	request       insertMediaRequest
	image         []byte
	contentLength int64
	bodyLength    int64
	chunked       bool
}

// fakeRedfish is a Redfish service with one manager whose VirtualMedia
// collection lists a USB stick before the CD, as NanoKVM firmware does.
type fakeRedfish struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	events   *[]string // shared with an orderedSession, when set
	badAuth  []string
	uploads  []receivedUpload
	status   int    // InsertMedia response status; 200 when 0
	respBody string // InsertMedia response body on an error status
	noCD     bool
	noAction bool
	inserted string // image the CD reports inserted
}

func newFakeRedfish(t *testing.T) *fakeRedfish {
	t.Helper()
	f := &fakeRedfish{t: t}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRedfish) address() string { return f.srv.Listener.Addr().String() }

func (f *fakeRedfish) record(event string) {
	if f.events != nil {
		*f.events = append(*f.events, event)
	}
}

func (f *fakeRedfish) json(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func member(id string, mediaTypes []string, withAction bool) map[string]any {
	vm := map[string]any{
		"@odata.id":  "/redfish/v1/Managers/1/VirtualMedia/" + id,
		"Id":         id,
		"MediaTypes": mediaTypes,
	}
	if withAction {
		vm["Actions"] = map[string]any{
			"#VirtualMedia.InsertMedia": map[string]any{
				"target": "/redfish/v1/Managers/1/VirtualMedia/" + id + "/Actions/VirtualMedia.InsertMedia",
			},
			"#VirtualMedia.EjectMedia": map[string]any{
				"target": "/redfish/v1/Managers/1/VirtualMedia/" + id + "/Actions/VirtualMedia.EjectMedia",
			},
		}
	}
	return vm
}

func (f *fakeRedfish) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, p, ok := r.BasicAuth(); !ok || u != testBMCUser || p != testBMCPass {
		f.badAuth = append(f.badAuth, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/redfish/v1/":
		f.json(w, map[string]any{
			"RedfishVersion": "1.13.0",
			"Managers":       map[string]any{"@odata.id": "/redfish/v1/Managers"},
		})
	case r.Method == http.MethodGet && r.URL.Path == "/redfish/v1/Managers":
		f.json(w, map[string]any{"Members": []any{
			map[string]any{"@odata.id": "/redfish/v1/Managers/1"},
		}})
	case r.Method == http.MethodGet && r.URL.Path == "/redfish/v1/Managers/1":
		f.json(w, map[string]any{
			"VirtualMedia": map[string]any{"@odata.id": "/redfish/v1/Managers/1/VirtualMedia"},
		})
	case r.Method == http.MethodGet && r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia":
		members := []any{map[string]any{"@odata.id": "/redfish/v1/Managers/1/VirtualMedia/USB"}}
		if !f.noCD {
			members = append(members,
				map[string]any{"@odata.id": "/redfish/v1/Managers/1/VirtualMedia/CD"})
		}
		f.json(w, map[string]any{"Members": members})
	case r.Method == http.MethodGet && r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia/USB":
		f.json(w, member("USB", []string{"USBStick", "Floppy"}, true))
	case r.Method == http.MethodGet && r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia/CD":
		cd := member("CD", []string{"CD", "DVD"}, !f.noAction)
		cd["Inserted"], cd["Image"] = f.inserted != "", f.inserted
		f.json(w, cd)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/VirtualMedia.InsertMedia"):
		f.insertMedia(w, r)
	default:
		http.NotFound(w, r)
	}
}

// countingBody counts what the handler reads of a request body.
type countingBody struct {
	io.Reader
	n int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.n += int64(n)
	return n, err
}

func (f *fakeRedfish) insertMedia(w http.ResponseWriter, r *http.Request) {
	body := &countingBody{Reader: r.Body}
	r.Body = io.NopCloser(body)
	got := receivedUpload{
		path:          r.URL.Path,
		contentLength: r.ContentLength,
		chunked:       len(r.TransferEncoding) > 0,
	}
	mr, err := r.MultipartReader()
	if err != nil {
		f.t.Errorf("InsertMedia: not multipart: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			f.t.Errorf("InsertMedia: reading parts: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		got.parts = append(got.parts, part.FormName())
		raw, _ := io.ReadAll(part)
		switch part.FormName() {
		case "InsertMediaRequestBody":
			if ct := part.Header.Get("Content-Type"); ct != "application/json" {
				f.t.Errorf("InsertMediaRequestBody content type = %q", ct)
			}
			if err := json.Unmarshal(raw, &got.request); err != nil {
				f.t.Errorf("InsertMediaRequestBody: %v", err)
			}
		case "Image":
			got.filename, got.image = part.FileName(), raw
		}
	}
	_, _ = io.Copy(io.Discard, body)
	got.bodyLength = body.n
	f.uploads = append(f.uploads, got)
	f.record("upload:" + got.filename)
	if f.status != 0 && f.status != http.StatusOK {
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, f.respBody)
		return
	}
	f.inserted = got.filename
	f.json(w, map[string]any{
		"@odata.id":      "/redfish/v1/Managers/1/VirtualMedia/CD",
		"Image":          got.filename,
		"Inserted":       true,
		"TransferMethod": "Upload",
		"WriteProtected": true,
	})
}

func (f *fakeRedfish) received() ([]receivedUpload, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]receivedUpload(nil), f.uploads...), append([]string(nil), f.badAuth...)
}

// testImage writes a file larger than any single buffer on the way.
func testImage(t *testing.T, name string) (string, []byte) {
	t.Helper()
	data := bytes.Repeat([]byte("CD001\x00live-iso-bytes\n"), 40<<10)
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, data
}

func newUploadBMC(t *testing.T, f *fakeRedfish) *Lib {
	t.Helper()
	return New(
		Credentials{Address: f.address(), Username: testBMCUser, Password: testBMCPass},
		logging.Nop(),
	)
}

func TestUploadMedia_PostsTheImageToTheCDMember(t *testing.T) {
	f := newFakeRedfish(t)
	path, data := testImage(t, "bm-bootstrap.iso")
	b := newUploadBMC(t, f)
	b.uploadProgress = time.Millisecond

	armed, err := b.UploadMedia(context.Background(), path)
	if err != nil || armed {
		t.Fatalf("UploadMedia() = armed %v, err %v", armed, err)
	}
	uploads, badAuth := f.received()
	if len(badAuth) != 0 {
		t.Errorf("every request carries basic auth: %v", badAuth)
	}
	if len(uploads) != 1 {
		t.Fatalf("uploads = %d, want 1", len(uploads))
	}
	got := uploads[0]
	if got.path != cdInsert {
		t.Errorf("posted to %s, want the CD member's InsertMedia target %s", got.path, cdInsert)
	}
	if strings.Join(got.parts, ",") != "InsertMediaRequestBody,Image" {
		t.Errorf("parts = %v: the request body goes before the image", got.parts)
	}
	want := insertMediaRequest{
		Image:          "bm-bootstrap.iso",
		TransferMethod: "Upload",
		Inserted:       true,
		WriteProtected: true,
	}
	if got.request != want {
		t.Errorf("InsertMediaRequestBody = %+v, want %+v", got.request, want)
	}
	if got.filename != "bm-bootstrap.iso" || !bytes.Equal(got.image, data) {
		t.Errorf("image part %q carries %d bytes, want the file's %d", got.filename,
			len(got.image), len(data))
	}
	if got.chunked || got.contentLength <= int64(len(data)) ||
		got.contentLength != got.bodyLength {
		t.Errorf("content length %d (chunked %v) for a body of %d: it is exact",
			got.contentLength, got.chunked, got.bodyLength)
	}
}

func TestUploadMedia_SurfacesTheBMCError(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   []string
	}{
		{
			status: http.StatusConflict,
			body:   `{"error":{"code":"Base.1.8.GeneralError","message":"mount failed","@Message.ExtendedInfo":[{"Message":"losetup: device busy"}]}}`,
			want:   []string{"HTTP 409", "mount failed", "losetup: device busy"},
		},
		{
			status: http.StatusInternalServerError,
			body:   "saving the image:\n  no space left on device\n",
			want:   []string{"HTTP 500", "saving the image: no space left on device"},
		},
		{
			status: http.StatusBadRequest,
			body:   strings.Repeat("x", 4096),
			want:   []string{"HTTP 400", strings.Repeat("x", redfishErrorText) + "..."},
		},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			f := newFakeRedfish(t)
			f.status, f.respBody = tc.status, tc.body
			path, _ := testImage(t, "x.iso")
			_, err := newUploadBMC(t, f).UploadMedia(context.Background(), path)
			var bmcErr *Error
			if !errors.As(err, &bmcErr) || bmcErr.Op != "upload-media" {
				t.Fatalf("err = %v, want a *Error for upload-media", err)
			}
			for _, w := range append(tc.want, f.address(), cdInsert) {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
			if len(err.Error()) > redfishErrorText+300 {
				t.Errorf("the body is trimmed: %d bytes", len(err.Error()))
			}
		})
	}
}

func TestUploadMedia_Unsupported(t *testing.T) {
	path, _ := testImage(t, "x.iso")

	noCD := newFakeRedfish(t)
	noCD.noCD = true
	if _, err := newUploadBMC(t, noCD).UploadMedia(
		context.Background(),
		path,
	); !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "no CD or DVD") {
		t.Errorf("no CD member: err = %v", err)
	}
	noAction := newFakeRedfish(t)
	noAction.noAction = true
	if _, err := newUploadBMC(t, noAction).UploadMedia(
		context.Background(),
		path,
	); !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "InsertMedia") {
		t.Errorf("no InsertMedia action: err = %v", err)
	}
	for _, f := range []*fakeRedfish{noCD, noAction} {
		if uploads, _ := f.received(); len(uploads) != 0 {
			t.Errorf("nothing is posted: %+v", uploads)
		}
	}

	amt := newTestBMC(&fakeSession{provider: "IntelAMT"})
	if _, err := amt.PowerState(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := amt.UploadMedia(context.Background(), path); !errors.Is(err, ErrUnsupported) {
		t.Errorf("intel amt: err = %v", err)
	}
}

func TestUploadMedia_BoundedByTheUploadTimeout(t *testing.T) {
	stall := make(chan struct{})
	discovery := newFakeRedfish(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			<-stall
			return
		}
		discovery.serve(w, r)
	}))
	defer srv.Close()
	defer close(stall)
	path, _ := testImage(t, "x.iso")
	b := New(
		Credentials{
			Address:  srv.Listener.Addr().String(),
			Username: testBMCUser,
			Password: testBMCPass,
		},
		logging.Nop(),
	)
	b.uploadTimeout = 200 * time.Millisecond
	_, err := b.UploadMedia(context.Background(), path)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "200ms") {
		t.Errorf("err = %v, want the upload timeout named", err)
	}
}

// orderedSession is a fakeSession that logs the calls a boot makes into a
// log shared with a fakeRedfish, so the upload's place in the sequence
// shows; an eject empties the fakeRedfish's CD, as on NanoKVM.
type orderedSession struct {
	*fakeSession
	rf     *fakeRedfish
	events *[]string
}

func newOrderedSession(rf *fakeRedfish) *orderedSession {
	events := []string{}
	rf.events = &events
	return &orderedSession{fakeSession: &fakeSession{power: "Off"}, rf: rf, events: &events}
}

func (s *orderedSession) log(e string) {
	s.rf.mu.Lock()
	defer s.rf.mu.Unlock()
	*s.events = append(*s.events, e)
}

func (s *orderedSession) sequence() string {
	s.rf.mu.Lock()
	defer s.rf.mu.Unlock()
	return strings.Join(*s.events, ",")
}

func (s *orderedSession) SetVirtualMedia(ctx context.Context, kind, url string) (bool, error) {
	s.log("media:" + kind + ":" + url)
	if url == "" {
		s.rf.mu.Lock()
		s.rf.inserted = ""
		s.rf.mu.Unlock()
	}
	return s.fakeSession.SetVirtualMedia(ctx, kind, url)
}

func (s *orderedSession) SetBootDevice(
	ctx context.Context,
	dev string,
	persistent, efi bool,
) (bool, error) {
	s.log("boot-device:" + dev)
	return s.fakeSession.SetBootDevice(ctx, dev, persistent, efi)
}

func (s *orderedSession) SetPowerState(ctx context.Context, state string) (bool, error) {
	s.log("power:" + state)
	return s.fakeSession.SetPowerState(ctx, state)
}

func TestMediaBoot_UploadsThenArmsTheCDBoot(t *testing.T) {
	f := newFakeRedfish(t)
	path, data := testImage(t, "bm-bootstrap.iso")
	b := newUploadBMC(t, f)
	sess := newOrderedSession(f)
	b.newSession = func() bmcSession { return sess }

	m := quietMediaBoot(b)
	if err := m.BootImage(context.Background(), Image{Path: path, Upload: true}); err != nil {
		t.Fatal(err)
	}
	want := "media:CD:,upload:bm-bootstrap.iso,boot-device:cdrom,power:on"
	if got := sess.sequence(); got != want {
		t.Errorf("sequence = %s, want %s", got, want)
	}
	if uploads, _ := f.received(); len(uploads) != 1 || !bytes.Equal(uploads[0].image, data) {
		t.Error("the BMC receives the image")
	}

	// Unmount ejects the uploaded image (which deletes it on the BMC), once.
	for range 2 {
		if err := m.Unmount(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := sess.sequence(); got != want+",media:CD:" {
		t.Errorf("unmount: sequence = %s", got)
	}
}

func TestMediaBoot_RetryBootsTheUploadedImageAgain(t *testing.T) {
	f := newFakeRedfish(t)
	path, _ := testImage(t, "bm-bootstrap.iso")
	b := newUploadBMC(t, f)
	sess := newOrderedSession(f)
	b.newSession = func() bmcSession { return sess }
	m := quietMediaBoot(b)
	img := Image{Path: path, Upload: true}
	boot := func() string {
		t.Helper()
		before := len(sess.sequence())
		if err := m.BootImage(context.Background(), img); err != nil {
			t.Fatal(err)
		}
		return strings.TrimPrefix(sess.sequence()[before:], ",")
	}
	upload := "media:CD:,upload:bm-bootstrap.iso,boot-device:cdrom,power:on"

	if got := boot(); got != upload {
		t.Errorf("first attempt = %s, want %s", got, upload)
	}
	if got := boot(); got != "boot-device:cdrom,power:on" {
		t.Errorf("a retry with the image still inserted re-arms the boot only: %s", got)
	}

	// The BMC lost the image: eject, then upload again.
	f.mu.Lock()
	f.inserted = ""
	f.mu.Unlock()
	if got := boot(); got != upload {
		t.Errorf("image gone: %s, want %s", got, upload)
	}

	// The file changed since it was uploaded (a rebuild): upload again.
	if err := os.WriteFile(path, []byte("another build"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := boot(); got != upload {
		t.Errorf("image rebuilt: %s, want %s", got, upload)
	}
	if uploads, _ := f.received(); len(uploads) != 3 {
		t.Errorf("uploads = %d, want 3", len(uploads))
	}

	// A fresh MediaBoot (another run) never trusts what the BMC holds.
	if err := quietMediaBoot(b).BootImage(context.Background(), img); err != nil {
		t.Fatal(err)
	}
	if uploads, _ := f.received(); len(uploads) != 4 {
		t.Errorf("another run uploads its own image: %d uploads", len(uploads))
	}
}

func TestUploadBudget(t *testing.T) {
	b := New(Credentials{Address: "10.0.0.1"}, logging.Nop())
	if got := b.uploadBudget(934 << 20); got != DefaultUploadTimeout {
		t.Errorf("a live ISO gets the default: %s", got)
	}
	if got := b.uploadBudget(4 << 30); got != 4096*time.Second {
		t.Errorf("a 4 GiB image gets 1 MiB/s: %s", got)
	}
}

func TestRedfishMessage(t *testing.T) {
	for raw, want := range map[string]string{
		`{"error":{"message":"bad image"}}`:                                                   "bad image",
		`{"error":{"message":"m","@Message.ExtendedInfo":[{"Message":"m"},{"Message":"x"}]}}`: "m; x",
		"  plain\ttext \n": "plain text",
		"":                 "",
		`{"other":"json"}`: `{"other":"json"}`,
	} {
		if got := redfishMessage([]byte(raw)); got != want {
			t.Errorf("redfishMessage(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestUploadBody_IsWhatMultipartWouldWrite(t *testing.T) {
	data := []byte("iso bytes")
	body, ct, n, err := uploadBody(bytes.NewReader(data), int64(len(data)), `we"ird.iso`)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(body)
	if int64(len(raw)) != n {
		t.Errorf("length %d, body %d", n, len(raw))
	}
	_, params, _ := strings.Cut(ct, "boundary=")
	r := multipart.NewReader(bytes.NewReader(raw), params)
	form, err := r.ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	fh := form.File["Image"]
	if len(fh) != 1 || fh[0].Filename != `we"ird.iso` || fh[0].Size != int64(len(data)) {
		t.Errorf("image part = %+v", fh)
	}
	if v := form.Value["InsertMediaRequestBody"]; len(v) != 1 ||
		!strings.Contains(v[0], `"TransferMethod":"Upload"`) {
		t.Errorf("request body part = %v", v)
	}
}

// ProbeMedia says before an image is built whether the BMC takes an
// upload, and names what it serves when it does not.
func TestProbeMedia(t *testing.T) {
	if err := newUploadBMC(t, newFakeRedfish(t)).ProbeMedia(context.Background()); err != nil {
		t.Errorf("a BMC with a CD member takes an upload: %v", err)
	}
	noCD := newFakeRedfish(t)
	noCD.noCD = true
	err := newUploadBMC(t, noCD).ProbeMedia(context.Background())
	if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "found ") {
		t.Errorf("no CD member: err = %v, want unsupported naming the members found", err)
	}
	if uploads, _ := noCD.received(); len(uploads) != 0 {
		t.Errorf("a probe posts nothing: %+v", uploads)
	}
}
