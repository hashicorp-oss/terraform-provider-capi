// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/liveiso"
)

// The kernel arguments every live node boots with: the root image is copied
// into RAM, so the media is not read after boot (and the ISO server can
// stop), and SELinux is permissive, because k3s runs without the
// k3s-selinux policy on a node that is thrown away after the pivot.
var baseKernelArgs = []string{"coreos.liveiso.fromram", "enforcing=0"}

// DefaultCacheDir is where downloaded ISOs are kept:
// <user cache dir>/terraform-provider-capi/iso.
func DefaultCacheDir() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "terraform-provider-capi", "iso"), nil
}

// fileSHA256 returns a file's hex SHA-256.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // operator-provided image path
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ISOFetcher keeps verified copies of stock ISOs.
type ISOFetcher struct {
	// Dir holds <sha256>.iso copies.
	Dir    string
	Client *http.Client
	// Logf reports progress; nil is silent.
	Logf func(format string, args ...any)
}

func (f *ISOFetcher) logf(format string, args ...any) {
	if f.Logf != nil {
		f.Logf(format, args...)
	}
}

// Fetch returns a local path holding the image ref names: a local path as
// it is (verified when sum is set), an http(s) URL from the cache, downloaded
// and verified first when no cached copy matches sum.
func (f *ISOFetcher) Fetch(ctx context.Context, ref, sum string) (string, error) {
	sum = strings.ToLower(sum)
	if !isHTTPURL(ref) {
		if sum != "" {
			got, err := fileSHA256(ref)
			if err != nil {
				return "", fmt.Errorf("reading %s: %w", ref, err)
			}
			if got != sum {
				return "", fmt.Errorf("%s has SHA-256 %s, want %s", ref, got, sum)
			}
		} else if _, err := os.Stat(ref); err != nil {
			return "", err
		}
		return ref, nil
	}
	if !ValidSHA256(sum) {
		return "", fmt.Errorf("downloading %s: a hex SHA-256 is required", ref)
	}
	if err := os.MkdirAll(f.Dir, 0o750); err != nil {
		return "", fmt.Errorf("creating the ISO cache: %w", err)
	}
	cached := filepath.Join(f.Dir, sum+".iso")
	if got, err := fileSHA256(cached); err == nil {
		if got == sum {
			f.logf("using cached %s", cached)
			return cached, nil
		}
		f.logf("cached %s has SHA-256 %s, want %s; downloading it again", cached, got, sum)
	}
	if err := f.download(ctx, ref, sum, cached); err != nil {
		return "", err
	}
	return cached, nil
}

// download fetches ref into dst through a temporary file in the same
// directory, renamed into place only once its SHA-256 matches.
func (f *ISOFetcher) download(ctx context.Context, ref, sum, dst string) error {
	client := f.Client
	if client == nil {
		client = http.DefaultClient
	}
	// The request keeps ref whole (userinfo is the Basic auth a mirror may
	// need); everything reported about it is redacted, since errors reach
	// status.error and last_operation.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ref, nil)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", redactedURL(ref), err)
	}
	f.logf("downloading %s", redactedURL(ref))
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", redactedURL(ref), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s: %s", redactedURL(ref), resp.Status)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".download-*.iso")
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), resp.Body)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", redactedURL(ref), err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return fmt.Errorf("downloaded %s has SHA-256 %s, want %s", redactedURL(ref), got, sum)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return err
	}
	keep = true
	f.logf(
		"downloaded %s (%d MiB in %s)",
		redactedURL(ref),
		n>>20,
		time.Since(start).Round(time.Second),
	)
	return nil
}

// redactedURL is ref with the password of its userinfo replaced by "xxxxx"
// (url.URL.Redacted), as net/http reports its own errors; an unparsable ref
// is returned as it is.
func redactedURL(ref string) string {
	u, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return u.Redacted()
}

// CustomizeOptions is what a customized ISO carries.
type CustomizeOptions struct {
	Ignition   []byte
	KernelArgs []string
}

// KernelArgs is what the live node boots with: the provider's arguments,
// then extra.
func KernelArgs(extra []string) []string {
	return append(append([]string(nil), baseKernelArgs...), extra...)
}

// Customize writes the stock ISO at src with the Ignition config and kernel
// arguments embedded to dst (mode 0600: the config holds CA keys), through
// a temporary file renamed into place.
func Customize(dst, src string, opts CustomizeOptions) error {
	in, err := os.Open(src) //nolint:gosec // operator-provided image path
	if err != nil {
		return err
	}
	patches, err := liveiso.CoreOSPatches(in, liveiso.CoreOSOptions{
		Ignition:         opts.Ignition,
		AppendKernelArgs: opts.KernelArgs,
	})
	_ = in.Close()
	if err != nil {
		if errors.Is(err, liveiso.ErrTooLarge) {
			return fmt.Errorf(
				"customizing %s: %w (the extra Ignition config is embedded whole: fetch large files with storage.files[].contents.source instead)",
				src,
				err,
			)
		}
		return fmt.Errorf("customizing %s: %w", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".customize-*.iso")
	if err != nil {
		return err
	}
	_ = tmp.Close()
	if err := liveiso.WriteCustomized(tmp.Name(), src, patches); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("writing %s: %w", dst, err)
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}
