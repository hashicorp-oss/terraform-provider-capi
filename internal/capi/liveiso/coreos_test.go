// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package liveiso

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The fixture is a tiny ISO laid out like a Fedora CoreOS live ISO, built by
// testdata/mkfixture.sh (xorriso -as mkisofs -R -J, as genisoimage builds
// the real one: an 8.3 primary tree under Rock Ridge and Joliet names). Its
// Ignition embed area is images/ignition.img, 64 KiB of zeros; its karg areas
// are 256 bytes at fixtureGrubOffset of EFI/fedora/grub.cfg and
// fixtureIsolinuxOffset of isolinux/isolinux.cfg, holding fixtureDefault.
const (
	fixtureIgnitionArea   = 65536
	fixtureKargsSize      = 256
	fixtureGrubOffset     = 82
	fixtureIsolinuxOffset = 145
	fixtureDefault        = "rw coreos.liveiso=fixture ignition.firstboot ignition.platform.id=metal"
)

// fixture returns the uncompressed fixture image.
func fixture(t *testing.T) []byte {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "coreos-fixture.iso.gz"))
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
	return raw
}

// fixtureFile writes the fixture image to a temporary file.
func fixtureFile(t *testing.T, raw []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fixture.iso")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestImage_Lookup(t *testing.T) {
	img, err := Open(bytes.NewReader(fixture(t)))
	if err != nil {
		t.Fatal(err)
	}
	// Components match case-insensitively and without ";1", as
	// coreos-installer looks them up.
	for _, p := range []string{"coreos/igninfo.jso", "/COREOS/IGNINFO.JSO", "images/ignition.img"} {
		if _, err := img.Lookup(p); err != nil {
			t.Errorf("Lookup(%q): %v", p, err)
		}
	}
	f, err := img.Lookup("images/ignition.img")
	if err != nil {
		t.Fatal(err)
	}
	if f.Length != fixtureIgnitionArea || f.Offset%sectorSize != 0 {
		t.Errorf("ignition.img = %+v", f)
	}
	raw, err := img.ReadFile(coreosIgnInfoPath)
	if err != nil || !strings.Contains(string(raw), `"images/ignition.img"`) {
		t.Errorf("igninfo.json = %q, %v", raw, err)
	}
	if _, err := img.Lookup("coreos/missing.json"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing file: %v", err)
	}
	if _, err := img.Lookup(
		"coreos",
	); err == nil ||
		!strings.Contains(err.Error(), "is a directory") {
		t.Errorf("a directory is not a file: %v", err)
	}
	if _, err := img.Lookup("coreos/igninfo.jso/x"); err == nil ||
		!strings.Contains(err.Error(), "not a directory") {
		t.Errorf("a file is not a directory: %v", err)
	}
}

func TestOpen_RejectsNonISO(t *testing.T) {
	if _, err := Open(bytes.NewReader(make([]byte, 64*sectorSize))); err == nil {
		t.Error("zeros are not an ISO 9660 image")
	}
	if _, err := Open(bytes.NewReader([]byte("short"))); err == nil {
		t.Error("a short file is not an ISO 9660 image")
	}
}

// cpioEntry is one entry of a newc archive.
type cpioEntry struct {
	name string
	mode uint64
	data []byte
}

// readNewc parses a newc (070701) cpio archive up to its trailer.
func readNewc(t *testing.T, raw []byte) []cpioEntry {
	t.Helper()
	var out []cpioEntry
	field := func(hdr []byte, i int) uint64 {
		v, err := strconv.ParseUint(string(hdr[6+8*i:6+8*i+8]), 16, 32)
		if err != nil {
			t.Fatalf("cpio header field %d: %v", i, err)
		}
		return v
	}
	align := func(n int) int { return (n + 3) &^ 3 }
	for off := 0; ; {
		if off+110 > len(raw) {
			t.Fatalf("cpio archive ends without a trailer at %d", off)
		}
		hdr := raw[off : off+110]
		if string(hdr[:6]) != "070701" {
			t.Fatalf("cpio magic at %d = %q", off, hdr[:6])
		}
		mode, size, nameSize := field(hdr, 1), int(field(hdr, 6)), int(field(hdr, 11))
		name := string(raw[off+110 : off+110+nameSize-1])
		dataStart := align(off + 110 + nameSize)
		if name == "TRAILER!!!" {
			return out
		}
		out = append(out, cpioEntry{name: name, mode: mode, data: raw[dataStart : dataStart+size]})
		off = align(dataStart + size)
	}
}

func TestCoreOSPatches_IgnitionArea(t *testing.T) {
	raw := fixture(t)
	img, err := Open(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	area, err := img.Lookup("images/ignition.img")
	if err != nil {
		t.Fatal(err)
	}
	ign := []byte(`{"ignition":{"version":"3.4.0"},"storage":{"files":[{"path":"/etc/motd"}]}}`)
	patches, err := CoreOSPatches(bytes.NewReader(raw), CoreOSOptions{Ignition: ign})
	if err != nil {
		t.Fatal(err)
	}
	if len(patches) != 1 {
		t.Fatalf("want one patch (the Ignition area), got %d", len(patches))
	}
	p := patches[0]
	if p.Offset != area.Offset || len(p.Data) != fixtureIgnitionArea {
		t.Fatalf(
			"patch at %d (%d bytes), want the whole area at %d",
			p.Offset,
			len(p.Data),
			area.Offset,
		)
	}
	zr, err := gzip.NewReader(bytes.NewReader(p.Data))
	if err != nil {
		t.Fatal(err)
	}
	// Only the first member: the rest of the area is zero padding.
	zr.Multistream(false)
	archive, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	entries := readNewc(t, archive)
	if len(entries) != 1 || entries[0].name != "config.ign" || entries[0].mode != 0o100600 ||
		!bytes.Equal(entries[0].data, ign) {
		t.Fatalf("initrd entries = %+v", entries)
	}
	compressed := len(p.Data) - len(bytes.TrimRight(p.Data, "\x00"))
	if compressed == 0 {
		t.Error("the rest of the area must be zero padding")
	}
}

func TestCoreOSPatches_KargAreas(t *testing.T) {
	raw := fixture(t)
	src := fixtureFile(t, raw)
	patches, err := CoreOSPatches(bytes.NewReader(raw), CoreOSOptions{
		AppendKernelArgs: []string{"coreos.liveiso.fromram", "enforcing=0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(patches) != 2 {
		t.Fatalf("want one patch per karg area, got %d", len(patches))
	}
	wantArgs := fixtureDefault + " coreos.liveiso.fromram enforcing=0"
	for _, p := range patches {
		if len(p.Data) != fixtureKargsSize {
			t.Errorf("patch at %d is %d bytes, want %d", p.Offset, len(p.Data), fixtureKargsSize)
		}
		want := wantArgs + "\n" + strings.Repeat("#", fixtureKargsSize-len(wantArgs)-1)
		if string(p.Data) != want {
			t.Errorf("patch at %d = %q", p.Offset, p.Data)
		}
	}

	dst := filepath.Join(t.TempDir(), "custom.iso")
	if err := WriteCustomized(dst, src, patches); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	stock, err := Open(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	img, err := Open(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	for path, off := range map[string]int{
		"EFI/fedora/grub.cfg":   fixtureGrubOffset,
		"isolinux/isolinux.cfg": fixtureIsolinuxOffset,
	} {
		before, err := stock.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := img.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		line := string(cfg[off:])
		line = line[:strings.IndexByte(line, '\n')]
		if line != wantArgs {
			t.Errorf("%s kernel arguments = %q, want %q", path, line, wantArgs)
		}
		end := off + fixtureKargsSize
		if !bytes.Equal(cfg[:off], before[:off]) || !bytes.Equal(cfg[end:], before[end:]) {
			t.Errorf("%s changed outside its karg area:\n%s", path, cfg)
		}
	}
}

func TestWriteCustomized_LeavesEverythingElse(t *testing.T) {
	raw := fixture(t)
	src := fixtureFile(t, raw)
	patches, err := CoreOSPatches(bytes.NewReader(raw), CoreOSOptions{
		Ignition:         []byte(`{"ignition":{"version":"3.4.0"}}`),
		AppendKernelArgs: []string{"coreos.liveiso.fromram"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(patches) != 3 {
		t.Fatalf("want the Ignition area and two karg areas, got %d patches", len(patches))
	}
	for i := 1; i < len(patches); i++ {
		if patches[i-1].Offset+int64(len(patches[i-1].Data)) > patches[i].Offset {
			t.Fatalf(
				"patches overlap or are unsorted: %d then %d",
				patches[i-1].Offset,
				patches[i].Offset,
			)
		}
	}
	dst := filepath.Join(t.TempDir(), "custom.iso")
	if err := WriteCustomized(dst, src, patches); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(raw) {
		t.Fatalf("size %d, want %d", len(out), len(raw))
	}
	patched := make([]bool, len(raw))
	for _, p := range patches {
		if !bytes.Equal(out[p.Offset:p.Offset+int64(len(p.Data))], p.Data) {
			t.Errorf("patch at %d not written", p.Offset)
		}
		for i := range p.Data {
			patched[p.Offset+int64(i)] = true
		}
	}
	for i := range raw {
		if !patched[i] && out[i] != raw[i] {
			t.Fatalf("byte %d outside the patches changed", i)
		}
	}
	// A second customization starts from the stock defaults again.
	again, err := CoreOSPatches(bytes.NewReader(out), CoreOSOptions{
		AppendKernelArgs: []string{"coreos.liveiso.fromram"},
	})
	if err != nil {
		t.Fatal(err)
	}
	byOffset := map[int64][]byte{}
	for _, p := range patches {
		byOffset[p.Offset] = p.Data
	}
	for _, p := range again {
		if !bytes.Equal(p.Data, byOffset[p.Offset]) {
			t.Errorf("customizing a customized image must not append twice: %q", p.Data)
		}
	}
}

func TestCoreOSPatches_TooLarge(t *testing.T) {
	raw := fixture(t)
	noise := make([]byte, 3*fixtureIgnitionArea)
	if _, err := rand.Read(noise); err != nil {
		t.Fatal(err)
	}
	ign := fmt.Appendf(
		nil,
		`{"ignition":{"version":"3.4.0"},"storage":{"files":[{"path":"/x","contents":{"source":"data:;base64,%s"}}]}}`,
		base64.StdEncoding.EncodeToString(noise),
	)
	_, err := CoreOSPatches(bytes.NewReader(raw), CoreOSOptions{Ignition: ign})
	if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "holds 65536") {
		t.Errorf("err = %v", err)
	}

	long := strings.Repeat("x", fixtureKargsSize)
	_, err = CoreOSPatches(bytes.NewReader(raw), CoreOSOptions{AppendKernelArgs: []string{long}})
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("kernel arguments longer than the area: %v", err)
	}
}

func TestCoreOSPatches_RejectsBadInput(t *testing.T) {
	raw := fixture(t)
	if _, err := CoreOSPatches(
		bytes.NewReader(raw),
		CoreOSOptions{Ignition: []byte("{")},
	); err == nil ||
		!strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("invalid JSON: %v", err)
	}
	for _, karg := range []string{"a#b", "a\nb"} {
		if _, err := CoreOSPatches(
			bytes.NewReader(raw),
			CoreOSOptions{AppendKernelArgs: []string{karg}},
		); err == nil {
			t.Errorf("kernel argument %q must be refused", karg)
		}
	}
	patches, err := CoreOSPatches(bytes.NewReader(raw), CoreOSOptions{})
	if err != nil || len(patches) != 0 {
		t.Errorf("nothing to customize: %v, %d patches", err, len(patches))
	}
}

// renamed returns the fixture with a primary-tree name replaced by another
// of the same length, so the file it names is missing.
func renamed(t *testing.T, raw []byte, from, to string) []byte {
	t.Helper()
	if len(from) != len(to) || bytes.Count(raw, []byte(from)) != 1 {
		t.Fatalf("cannot rename %q in the fixture", from)
	}
	return bytes.Replace(raw, []byte(from), []byte(to), 1)
}

func TestCoreOSPatches_MissingAreas(t *testing.T) {
	raw := fixture(t)
	noIgnInfo := renamed(t, raw, "IGNINFO.JSO;1", "IGNXXXX.JSO;1")
	_, err := CoreOSPatches(bytes.NewReader(noIgnInfo), CoreOSOptions{Ignition: []byte(`{}`)})
	if !errors.Is(err, ErrNotCoreOS) || !errors.Is(err, ErrNotFound) {
		t.Errorf("no igninfo.json: %v", err)
	}
	// Kernel arguments alone do not need the Ignition area.
	if _, err := CoreOSPatches(
		bytes.NewReader(noIgnInfo),
		CoreOSOptions{AppendKernelArgs: []string{"x"}},
	); err != nil {
		t.Errorf("kargs without an Ignition area: %v", err)
	}

	noKargs := renamed(t, raw, "KARGS.JSO;1", "KXXXX.JSO;1")
	_, err = CoreOSPatches(bytes.NewReader(noKargs), CoreOSOptions{AppendKernelArgs: []string{"x"}})
	if !errors.Is(err, ErrNotCoreOS) {
		t.Errorf("no kargs.json: %v", err)
	}

	noArea := renamed(t, raw, "IGNITION.IMG;1", "IGNITXXX.IMG;1")
	_, err = CoreOSPatches(bytes.NewReader(noArea), CoreOSOptions{Ignition: []byte(`{}`)})
	if !errors.Is(err, ErrNotCoreOS) || !strings.Contains(err.Error(), "images/ignition.img") {
		t.Errorf("igninfo.json names a missing file: %v", err)
	}

	noGrub := renamed(t, raw, "GRUB.CFG;1", "GRUX.CFG;1")
	_, err = CoreOSPatches(bytes.NewReader(noGrub), CoreOSOptions{AppendKernelArgs: []string{"x"}})
	if !errors.Is(err, ErrNotCoreOS) || !strings.Contains(err.Error(), "grub.cfg") {
		t.Errorf("kargs.json names a missing file: %v", err)
	}
}
