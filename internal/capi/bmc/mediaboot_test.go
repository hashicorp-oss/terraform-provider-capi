// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package bmc

import (
	"context"
	"errors"
	"io"
	"log"
	"strings"
	"testing"
	"time"
)

// recordingClient is a Client that records calls; amt makes it an Intel AMT
// ISORedirector.
type recordingClient struct {
	amt   bool
	calls []string
}

func (c *recordingClient) PowerState(context.Context) (PowerState, error) { return PowerOff, nil }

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
	m := NewMediaBoot(c, "", log.New(io.Discard, "", 0))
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
	redfish := &recordingClient{}
	err := quietMediaBoot(redfish).BootImage(context.Background(), Image{Path: "/tmp/x.iso"})
	if !errors.Is(err, ErrNoISOURL) || errors.Is(err, ErrNoBootMethod) {
		t.Fatalf("err = %v, want ErrNoISOURL", err)
	}
	for _, c := range redfish.calls {
		if strings.HasPrefix(c, "insert") || strings.HasPrefix(c, "power-on") {
			t.Errorf("nothing is inserted or powered without a URL: %v", redfish.calls)
		}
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
