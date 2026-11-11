// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package bmc

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/logging"
)

// recordingClient is a Client that records calls; amt makes it an Intel AMT
// ISORedirector.
type recordingClient struct {
	amt   bool
	on    bool
	calls []string
}

func (c *recordingClient) PowerState(context.Context) (PowerState, error) {
	if c.on {
		return PowerOn, nil
	}
	return PowerOff, nil
}

func (c *recordingClient) PowerOn(context.Context) error {
	c.calls = append(c.calls, "power-on")
	return nil
}

func (c *recordingClient) PowerOff(context.Context) error {
	c.calls = append(c.calls, "power-off")
	return nil
}

func (c *recordingClient) PowerCycle(context.Context) error {
	c.calls = append(c.calls, "power-cycle")
	return nil
}

func (c *recordingClient) SetBootDevice(_ context.Context, dev BootDevice, _, _ bool) error {
	c.calls = append(c.calls, "boot-device:"+string(dev))
	return nil
}

func (c *recordingClient) InsertMedia(_ context.Context, iso string) (bool, error) {
	c.calls = append(c.calls, "insert:"+iso)
	return false, nil
}

func (c *recordingClient) EjectMedia(context.Context) error {
	c.calls = append(c.calls, "eject")
	return nil
}

func (c *recordingClient) SetHTTPBootURI(context.Context, string) (bool, error) {
	return false, ErrUnsupported
}

func (c *recordingClient) PostCode(context.Context) (string, error) { return "", nil }

func (c *recordingClient) RedirectSupported(context.Context) bool { return c.amt }

func (c *recordingClient) RedirectISO(_ context.Context, iso string) (RedirectHandle, error) {
	if !c.amt {
		return nil, ErrUnsupported
	}
	c.calls = append(c.calls, "redirect:"+iso)
	return io.NopCloser(strings.NewReader("")), nil
}

func quietMediaBoot(c Client) *MediaBoot {
	m := NewMediaBoot(c, "", logging.Nop())
	m.Retries, m.RetryBase, m.RetryMax = 1, time.Millisecond, time.Millisecond
	return m
}

func TestBootImage_PicksTheReferenceForTheBMC(t *testing.T) {
	img := Image{URL: "http://runner:8087/x.iso", Path: "/tmp/x.iso"}

	redfish := &recordingClient{}
	if err := quietMediaBoot(redfish).BootImage(context.Background(), img); err != nil {
		t.Fatal(err)
	}
	want := "eject,insert:http://runner:8087/x.iso,boot-device:cdrom,power-on"
	if got := strings.Join(redfish.calls, ","); got != want {
		t.Errorf("virtual media: calls = %s, want %s", got, want)
	}

	amt := &recordingClient{amt: true}
	if err := quietMediaBoot(amt).BootImage(context.Background(), img); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(amt.calls, ","); got != "eject,redirect:/tmp/x.iso,power-on" {
		t.Errorf("AMT streams the local copy: calls = %s", got)
	}

	amtURLOnly := &recordingClient{amt: true}
	if err := quietMediaBoot(amtURLOnly).BootImage(
		context.Background(),
		Image{URL: img.URL},
	); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(amtURLOnly.calls, ","); !strings.Contains(got, "redirect:"+img.URL) {
		t.Errorf("AMT without a local copy streams the URL: calls = %s", got)
	}
}

func TestBootImage_PathOnlyNeedsAMT(t *testing.T) {
	redfish := &recordingClient{on: true}
	err := quietMediaBoot(redfish).BootImage(context.Background(), Image{Path: "/tmp/x.iso"})
	if !errors.Is(err, ErrNoISOURL) || errors.Is(err, ErrNoBootMethod) {
		t.Fatalf("err = %v, want ErrNoISOURL", err)
	}
	if len(redfish.calls) != 0 {
		t.Errorf("a running node is left alone without a URL: %v", redfish.calls)
	}

	// Boot keeps its meaning: one reference, used for both.
	amt := &recordingClient{amt: true}
	if err := quietMediaBoot(amt).Boot(context.Background(), "/srv/k.iso"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(amt.calls, ","); !strings.Contains(got, "redirect:/srv/k.iso") {
		t.Errorf("Boot with a path on AMT: calls = %s", got)
	}
	err = quietMediaBoot(&recordingClient{}).BootImage(context.Background(), Image{})
	if !errors.Is(err, ErrNoBootMethod) {
		t.Errorf("no reference at all: %v", err)
	}
}

// uploadingClient is a recordingClient that takes uploads (MediaUploader).
type uploadingClient struct {
	recordingClient
}

func (c *uploadingClient) UploadMedia(_ context.Context, path string) (bool, error) {
	c.calls = append(c.calls, "upload:"+path)
	return false, nil
}

func (c *uploadingClient) MediaInserted(context.Context, string) (bool, error) {
	c.calls = append(c.calls, "inserted?")
	return true, nil
}

func TestBootImage_UploadsTheLocalCopy(t *testing.T) {
	img := Image{Path: "/tmp/x.iso", Upload: true}

	up := &uploadingClient{}
	m := quietMediaBoot(up)
	if err := m.BootImage(context.Background(), img); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(
		up.calls,
		",",
	); got != "eject,upload:/tmp/x.iso,boot-device:cdrom,power-on" {
		t.Errorf("upload: calls = %s", got)
	}
	up.calls = nil
	if err := m.Unmount(context.Background()); err != nil ||
		strings.Join(up.calls, ",") != "eject" {
		t.Errorf("unmount ejects the uploaded image: %v %v", up.calls, err)
	}

	// The URL is not used when the image is uploaded.
	withURL := &uploadingClient{}
	img.URL = "http://runner:8087/x.iso"
	if err := quietMediaBoot(withURL).BootImage(context.Background(), img); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(withURL.calls, ","); strings.Contains(got, "insert:") ||
		!strings.Contains(got, "upload:/tmp/x.iso") {
		t.Errorf("upload with a URL: calls = %s", got)
	}

	// Intel AMT streams the local copy whatever Upload says.
	amt := &uploadingClient{recordingClient: recordingClient{amt: true}}
	m = quietMediaBoot(amt)
	if err := m.BootImage(
		context.Background(),
		Image{Path: "/tmp/x.iso", Upload: true},
	); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(amt.calls, ","); got != "eject,redirect:/tmp/x.iso,power-on" {
		t.Errorf("AMT: calls = %s", got)
	}
	amt.calls = nil
	if err := m.Unmount(context.Background()); err != nil || len(amt.calls) != 0 {
		t.Errorf("unmount on AMT closes the session and ejects nothing: %v %v", amt.calls, err)
	}

	// A BMC that takes no uploads: refused before any power action.
	plain := &recordingClient{on: true}
	err := quietMediaBoot(plain).BootImage(
		context.Background(),
		Image{Path: "/tmp/x.iso", Upload: true},
	)
	if !errors.Is(err, ErrNoISOURL) || len(plain.calls) != 0 {
		t.Errorf("no uploader: err = %v, calls = %v", err, plain.calls)
	}
}

func TestUnmount_WithoutABootDoesNothing(t *testing.T) {
	c := &recordingClient{}
	if err := quietMediaBoot(c).Unmount(context.Background()); err != nil || len(c.calls) != 0 {
		t.Errorf("unmount before a boot: %v %v", c.calls, err)
	}
}

// sensingClient reports its power state truthfully: off once powered off.
type sensingClient struct{ *recordingClient }

func (c sensingClient) PowerOff(ctx context.Context) error {
	c.on = false
	return c.recordingClient.PowerOff(ctx)
}

func (c sensingClient) PowerOn(ctx context.Context) error {
	c.on = true
	return c.recordingClient.PowerOn(ctx)
}

// A running node whose BMC confirms the power-off is powered on, not
// cycled: the NanoKVM refuses to cycle an off machine ("Command not
// supported in present state: Off"). A BMC that keeps reporting on after
// the power-off still gets the cycle.
func TestBootImage_PowersOnANodeConfirmedOff(t *testing.T) {
	img := Image{URL: "http://runner:8087/x.iso"}

	sensing := sensingClient{&recordingClient{on: true}}
	m := quietMediaBoot(sensing)
	m.PowerDown, m.Poll = time.Second, time.Millisecond
	if err := m.BootImage(context.Background(), img); err != nil {
		t.Fatal(err)
	}
	want := "power-off,eject,insert:http://runner:8087/x.iso,boot-device:cdrom,power-on"
	if got := strings.Join(sensing.calls, ","); got != want {
		t.Errorf("confirmed off: calls = %s, want %s", got, want)
	}

	stuck := &recordingClient{on: true}
	m = quietMediaBoot(stuck)
	m.PowerDown, m.Poll = 20*time.Millisecond, time.Millisecond
	if err := m.BootImage(context.Background(), img); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(stuck.calls, ","); !strings.HasSuffix(got, ",power-cycle") {
		t.Errorf("still reported on: calls = %s, want a power cycle last", got)
	}
}
