// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package bmc

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/logging"
)

// ErrNoISOURL reports a boot that has only a local copy of the ISO on a BMC
// that must fetch it over HTTP: only Intel AMT storage redirection streams a
// local file, and only an image marked Upload is pushed to the BMC.
var ErrNoISOURL = errors.New(
	"the BMC fetches virtual media over HTTP and no ISO URL was given (only Intel AMT storage redirection streams a local file, and only an uploaded image needs no URL)",
)

// Image is an ISO to boot. URL is what a BMC fetches as virtual media; Path
// is a local copy Intel AMT storage redirection streams instead (it takes a
// URL too). At least one is set. Upload pushes Path to a BMC that is not
// Intel AMT (MediaUploader: Redfish InsertMedia with TransferMethod=Upload)
// instead of having it fetch URL.
type Image struct {
	URL    string
	Path   string
	Upload bool
}

// upload reports an image to push to the BMC.
func (img Image) upload() bool { return img.Upload && img.Path != "" }

// attachISO attaches img as the node's bootable media and arms a one-shot
// boot from it. On Intel AMT the ISO is streamed to the host over storage
// redirection (IDE-R/USB-R), from img.Path when set, which arms the boot
// itself; the live session handle is returned and must be closed once the
// host has read what it needs. Everywhere else img.Path is uploaded to the
// BMC when img.Upload is set (MediaUploader), or bmclib virtual media is
// inserted from img.URL, and, unless the BMC armed the boot on insert, a
// one-shot EFI boot override selects device (CD-ROM when empty). do wraps
// every BMC call but the upload (one long transfer with its own timeout,
// not repeated) so the caller's retry policy applies. A BMC that supports
// none of these reports ErrUnsupported; one that needs a URL when there is
// only a path reports ErrNoISOURL.
func attachISO(
	ctx context.Context,
	b Client,
	img Image,
	device BootDevice,
	do func(context.Context, func(context.Context) error) error,
) (RedirectHandle, error) {
	if img.URL == "" && img.Path == "" {
		return nil, fmt.Errorf("virtual media: no ISO URL: %w", ErrUnsupported)
	}
	if rd, ok := b.(ISORedirector); ok && rd.RedirectSupported(ctx) {
		ref := img.Path
		if ref == "" {
			ref = img.URL
		}
		handle, err := rd.RedirectISO(ctx, ref)
		if err == nil {
			return handle, nil
		}
		if !errors.Is(err, ErrUnsupported) {
			return nil, err
		}
	}
	var armed bool
	switch {
	case img.upload():
		up, ok := b.(MediaUploader)
		if !ok {
			return nil, fmt.Errorf("virtual media upload: %w", ErrUnsupported)
		}
		var err error
		if armed, err = up.UploadMedia(ctx, img.Path); err != nil {
			return nil, err
		}
	case img.URL == "":
		return nil, fmt.Errorf("virtual media: %w", ErrNoISOURL)
	default:
		if err := do(ctx, func(ctx context.Context) error {
			var err error
			armed, err = b.InsertMedia(ctx, img.URL)
			return err
		}); err != nil {
			return nil, err
		}
	}
	return nil, armBoot(ctx, b, armed, device, do)
}

// armBoot selects attached virtual media for the next boot, unless the BMC
// armed it on insert: a one-shot EFI boot override of device (CD-ROM when
// empty).
func armBoot(
	ctx context.Context,
	b Client,
	armed bool,
	device BootDevice,
	do func(context.Context, func(context.Context) error) error,
) error {
	if armed {
		return nil
	}
	if device == "" {
		device = BootDeviceCDROM
	}
	return do(
		ctx,
		func(ctx context.Context) error { return b.SetBootDevice(ctx, device, false, true) },
	)
}

// uploadedImage identifies an image file as it was when it was uploaded.
type uploadedImage struct {
	path string
	size int64
	mod  time.Time
}

// statImage identifies the file at path as it is now; ok is false when it
// cannot be read.
func statImage(path string) (uploadedImage, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return uploadedImage{}, false
	}
	return uploadedImage{path: path, size: st.Size(), mod: st.ModTime()}, true
}

// MediaBoot boots a machine from an ISO through its BMC. Boot powers a running
// node off, attaches the image and powers the node on; Release drops a
// storage-redirection session once the booted system no longer reads the
// media, Unmount drops whichever media the boot attached; Detach ejects
// everything.
type MediaBoot struct {
	BMC Client
	// Device is the firmware boot target for attached virtual media, CD-ROM
	// when empty (see BootConfig.Device).
	Device BootDevice
	Logger logging.Logger
	// PowerDown bounds the wait for a node to report off before it is booted
	// again; Poll is that wait's interval.
	PowerDown time.Duration
	Poll      time.Duration
	// Retries, RetryBase and RetryMax configure the retry policy around BMC
	// calls.
	Retries   int
	RetryBase time.Duration
	RetryMax  time.Duration

	handle RedirectHandle
	// inserted is set while virtual media this MediaBoot inserted (or
	// uploaded) may still be attached; uploaded is the image file it
	// uploaded, while it may still be inserted.
	inserted bool
	uploaded uploadedImage
}

// RedactedURL is ref with the password of its userinfo replaced by "xxxxx"
// (url.URL.Redacted), as net/http reports its own errors, for a log line or
// an event that names an image URL; an unparsable ref is returned as it is.
func RedactedURL(ref string) string {
	u, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return u.Redacted()
}

// NewMediaBoot returns a MediaBoot with the default timeouts and retry
// policy.
func NewMediaBoot(b Client, device BootDevice, logger logging.Logger) *MediaBoot {
	if logger == nil {
		logger = logging.Nop()
	}
	return &MediaBoot{
		BMC: b, Device: device, Logger: logger,
		PowerDown: DefaultPowerDown, Poll: DefaultPoll,
		Retries: DefaultRetries, RetryBase: DefaultRetryBase, RetryMax: DefaultRetryMax,
	}
}

func (m *MediaBoot) do(ctx context.Context, fn func(context.Context) error) error {
	return Retry(ctx, m.Retries, m.RetryBase, m.RetryMax, fn)
}

// Boot attaches isoRef, an http(s) URL or (Intel AMT only) a local path,
// and starts the node from it; see BootImage.
func (m *MediaBoot) Boot(ctx context.Context, isoRef string) error {
	return m.BootImage(ctx, Image{URL: isoRef, Path: isoRef})
}

// BootImage attaches img and starts the node from it. A node that is on is
// powered off first so the firmware runs its one-shot boot selection, then
// powered on; it is power-cycled instead only if it still reports on (a BMC
// whose power sensing does not follow the machine). The BMC call sequence is the one
// the supported BMCs are verified against. Which of img's references is used
// is decided after the first BMC call, once the BMC's type is known. An
// image this MediaBoot uploaded on an earlier call, unchanged since and
// still inserted on the BMC, is booted again without ejecting and uploading
// it anew.
func (m *MediaBoot) BootImage(ctx context.Context, img Image) error {
	state := m.powerState(ctx)
	// A local copy reaches the host only through storage redirection or an
	// upload: refuse before powering anything off.
	if img.URL == "" && img.Path != "" {
		rd, redirects := m.BMC.(ISORedirector)
		redirects = redirects && rd.RedirectSupported(ctx)
		_, uploads := m.BMC.(MediaUploader)
		if !redirects && (!img.Upload || !uploads) {
			return fmt.Errorf("virtual media: %w", ErrNoISOURL)
		}
	}
	confirmedOff := state == PowerOff
	if state == PowerOn {
		if err := m.do(ctx, m.BMC.PowerOff); err != nil {
			return err
		}
		if err := WaitFor(ctx, m.PowerDown, m.Poll, func(ctx context.Context) (bool, error) {
			return m.powerState(ctx) == PowerOff, nil
		}); err != nil && ctx.Err() == nil {
			m.Logger.Warn(
				ctx,
				"node still reports on after power off; continuing with a power cycle",
			)
		} else if err == nil {
			confirmedOff = true
		}
	}

	if m.stillUploaded(ctx, img) {
		m.Logger.Info(
			ctx,
			fmt.Sprintf(
				"the BMC still has %s inserted from the last attempt; booting it without uploading it again",
				filepath.Base(img.Path),
			),
		)
		if err := armBoot(ctx, m.BMC, false, m.Device, m.do); err != nil {
			return err
		}
	} else {
		m.Detach(ctx)
		handle, err := attachISO(ctx, m.BMC, img, m.Device, m.do)
		if err != nil {
			if errors.Is(err, ErrUnsupported) {
				return fmt.Errorf("%w: %w", ErrNoBootMethod, err)
			}
			return err
		}
		m.handle = handle
		m.inserted = handle == nil
		if handle != nil {
			m.Logger.Info(ctx, "booting via AMT storage redirection")
		}
		if handle == nil && img.upload() {
			m.uploaded, _ = statImage(img.Path)
		}
	}

	// The state is read again: an upload takes minutes, and the power-off
	// above may have been confirmed. A BMC refuses to cycle a machine that
	// is off (the NanoKVM: "Command not supported in present state: Off"),
	// so a cycle is only for a node still reported on: one whose BMC
	// reports "on" for an off machine, or that ignored the power-off.
	powerFn := m.BMC.PowerOn
	switch m.powerState(ctx) {
	case PowerOn:
		powerFn = m.BMC.PowerCycle
	case PowerOff:
	default:
		if !confirmedOff && state == PowerOn {
			powerFn = m.BMC.PowerCycle
		}
	}
	return m.do(ctx, powerFn)
}

// powerState reads the power state, treating a failure as unknown. A BMC
// that has not pinned a provider yet may answer unknown once; it is asked
// again so the boot path is chosen from a real reading when there is one.
func (m *MediaBoot) powerState(ctx context.Context) PowerState {
	for i := 0; i < 2; i++ {
		var state PowerState
		if err := m.do(ctx, func(ctx context.Context) error {
			var err error
			state, err = m.BMC.PowerState(ctx)
			return err
		}); err != nil {
			m.Logger.Debug(ctx, fmt.Sprintf("power state: %v", err))
			return PowerUnknown
		}
		if state != PowerUnknown {
			return state
		}
	}
	return PowerUnknown
}

// Release closes a live storage-redirection session. Call it once the booted
// system has read everything it needs from the media (a live image loaded
// into RAM): holding an AMT USB-R device attached after that floods the host
// with USB resets. A no-op without a session.
func (m *MediaBoot) Release() {
	if m.handle == nil {
		return
	}
	if err := m.handle.Close(); err != nil {
		m.Logger.Warn(context.Background(), fmt.Sprintf("closing storage redirection: %v", err))
	}
	m.handle = nil
}

// Unmount drops the media a boot attached once the booted system no longer
// reads it (a live image copied to RAM): a storage-redirection session is
// closed, and virtual media is ejected, which on a BMC that staged an
// uploaded image deletes it. It returns the eject's error, nil when there
// was nothing to eject or the BMC has no virtual media; the media stays
// marked attached after an error, so Detach ejects it again.
func (m *MediaBoot) Unmount(ctx context.Context) error {
	if m.handle != nil {
		m.Release()
		return nil
	}
	if !m.inserted {
		return nil
	}
	if err := m.do(ctx, m.BMC.EjectMedia); err != nil && !errors.Is(err, ErrUnsupported) {
		return err
	}
	m.inserted, m.uploaded = false, uploadedImage{}
	return nil
}

// stillUploaded reports whether img is the image file this MediaBoot
// uploaded, unchanged since, and the BMC still reports it inserted: then a
// retry boots it again instead of spending minutes uploading it anew. Any
// doubt (another file, a failed check) means a fresh upload.
func (m *MediaBoot) stillUploaded(ctx context.Context, img Image) bool {
	if !img.upload() || !m.inserted || m.uploaded.path == "" {
		return false
	}
	if now, ok := statImage(img.Path); !ok || now != m.uploaded {
		return false
	}
	up, ok := m.BMC.(MediaUploader)
	if !ok {
		return false
	}
	var inserted bool
	if err := m.do(ctx, func(ctx context.Context) error {
		var err error
		inserted, err = up.MediaInserted(ctx, img.Path)
		return err
	}); err != nil {
		m.Logger.Warn(
			ctx,
			fmt.Sprintf("checking the uploaded image on the BMC: %v; uploading it again", err),
		)
		return false
	}
	return inserted
}

// Detach releases any redirection session and ejects virtual media, best
// effort: a BMC without virtual media is not an error.
func (m *MediaBoot) Detach(ctx context.Context) {
	m.Release()
	m.inserted, m.uploaded = false, uploadedImage{}
	if err := m.do(ctx, m.BMC.EjectMedia); err != nil && !errors.Is(err, ErrUnsupported) {
		m.Logger.Warn(ctx, fmt.Sprintf("eject media: %v", err))
	}
}
