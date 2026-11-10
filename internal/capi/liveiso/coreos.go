// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package liveiso

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

const (
	// Primary-tree (8.3) names, as coreos-installer looks them up: the
	// images carry Rock Ridge and Joliet names too, but these are what
	// every reader sees. The paths inside the JSON already fit 8.3.
	coreosIgnInfoPath = "COREOS/IGNINFO.JSO"
	coreosKargsPath   = "COREOS/KARGS.JSO"
	// The initrd entry Ignition reads its config from.
	initrdIgnitionPath = "config.ign"
)

// Sentinel errors CoreOSPatches wraps, so a caller can say what to change.
var (
	// ErrNotCoreOS reports an image without the embed areas a Fedora CoreOS
	// live ISO describes in coreos/igninfo.json and coreos/kargs.json.
	ErrNotCoreOS = errors.New("not a CoreOS live ISO")
	// ErrTooLarge reports an Ignition config or kernel command line that
	// does not fit its embed area.
	ErrTooLarge = errors.New("does not fit the embed area")
)

// CoreOSOptions customize a Fedora CoreOS live ISO.
type CoreOSOptions struct {
	// Ignition is the config the live system provisions itself from at
	// boot, as JSON. Empty leaves the embed area as it is.
	Ignition []byte
	// AppendKernelArgs are added after the image's default kernel
	// arguments, e.g. coreos.liveiso.fromram.
	AppendKernelArgs []string
}

// Patch is a byte range of the image to overwrite.
type Patch struct {
	Offset int64
	Data   []byte
}

// CoreOSPatches computes the writes that customize a Fedora CoreOS live
// ISO: the Ignition config in the initrd embed area (coreos/igninfo.json
// names it) and the kernel arguments in every karg embed area
// (coreos/kargs.json), as coreos-installer `iso customize --live-ignition
// --live-karg-append` writes them. The image itself is not touched.
func CoreOSPatches(r io.ReaderAt, opts CoreOSOptions) ([]Patch, error) {
	img, err := Open(r)
	if err != nil {
		return nil, err
	}
	var patches []Patch
	if len(opts.Ignition) > 0 {
		p, err := ignitionPatch(img, opts.Ignition)
		if err != nil {
			return nil, err
		}
		patches = append(patches, p)
	}
	if len(opts.AppendKernelArgs) > 0 {
		ps, err := kargsPatches(img, opts.AppendKernelArgs)
		if err != nil {
			return nil, err
		}
		patches = append(patches, ps...)
	}
	sort.Slice(patches, func(i, j int) bool { return patches[i].Offset < patches[j].Offset })
	return patches, nil
}

// ignInfo is coreos/igninfo.json.
type ignInfo struct {
	File   string `json:"file"`
	Offset *int64 `json:"offset,omitempty"`
	Length *int64 `json:"length,omitempty"`
}

func ignitionPatch(img *Image, ignition []byte) (Patch, error) {
	if !json.Valid(ignition) {
		return Patch{}, errors.New("ignition config is not valid JSON")
	}
	raw, err := img.ReadFile(coreosIgnInfoPath)
	if err != nil {
		return Patch{}, fmt.Errorf("%w: no Ignition embed area: %w", ErrNotCoreOS, err)
	}
	var info ignInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return Patch{}, fmt.Errorf("decoding %s: %w", coreosIgnInfoPath, err)
	}
	area, err := img.Lookup(info.File)
	if err != nil {
		return Patch{}, fmt.Errorf("%w: Ignition embed area: %w", ErrNotCoreOS, err)
	}
	start := area.Offset
	length := area.Length
	if info.Offset != nil {
		if *info.Offset < 0 || *info.Offset > area.Length {
			return Patch{}, fmt.Errorf(
				"%w: Ignition embed offset %d outside %s",
				ErrNotCoreOS,
				*info.Offset,
				info.File,
			)
		}
		start += *info.Offset
		length -= *info.Offset
	}
	if info.Length != nil {
		if *info.Length < 0 || *info.Length > length {
			return Patch{}, fmt.Errorf(
				"%w: Ignition embed length %d overruns %s",
				ErrNotCoreOS,
				*info.Length,
				info.File,
			)
		}
		length = *info.Length
	}
	initrd, err := ignitionInitrd(ignition)
	if err != nil {
		return Patch{}, err
	}
	if length <= 0 {
		return Patch{}, fmt.Errorf("%w: empty Ignition embed area", ErrNotCoreOS)
	}
	if int64(len(initrd)) > length {
		return Patch{}, fmt.Errorf(
			"ignition config is %d bytes compressed and %w, which holds %d: fetch large files at boot (storage.files[].contents.source) instead of inlining them",
			len(initrd),
			ErrTooLarge,
			length,
		)
	}
	// The rest of the area is zeros, which the kernel skips between and
	// after archives.
	data := make([]byte, length)
	copy(data, initrd)
	return Patch{Offset: start, Data: data}, nil
}

// ignitionInitrd is a gzip-compressed newc cpio archive holding config.ign.
// coreos-installer writes xz; the kernel unpacks either.
func ignitionInitrd(ignition []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if err := writeNewc(zw, initrdIgnitionPath, 0o100600, ignition); err != nil {
		return nil, err
	}
	if err := writeNewc(zw, "TRAILER!!!", 0, nil); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeNewc writes one "newc" (070701) cpio entry, name and data each
// padded to four bytes.
func writeNewc(w io.Writer, name string, mode uint32, data []byte) error {
	nlink := 1
	if name == "TRAILER!!!" {
		nlink = 0
	}
	hdr := fmt.Sprintf(
		"070701%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X",
		0,    // ino
		mode, // mode
		0, 0, // uid, gid
		nlink,     // nlink
		0,         // mtime
		len(data), // filesize
		0, 0,      // devmajor, devminor
		0, 0, // rdevmajor, rdevminor
		len(name)+1, // namesize, with the NUL
		0,           // check
	)
	var b bytes.Buffer
	b.WriteString(hdr)
	b.WriteString(name)
	b.WriteByte(0)
	pad4(&b)
	b.Write(data)
	pad4(&b)
	_, err := w.Write(b.Bytes())
	return err
}

func pad4(b *bytes.Buffer) {
	for b.Len()%4 != 0 {
		b.WriteByte(0)
	}
}

// kargsInfo is coreos/kargs.json.
type kargsInfo struct {
	Default string `json:"default"`
	Files   []struct {
		Path   string `json:"path"`
		Offset int64  `json:"offset"`
		Pad    string `json:"pad,omitempty"`
		End    string `json:"end,omitempty"`
	} `json:"files"`
	Size int `json:"size"`
}

// The largest karg area coreos-installer accepts.
const maxKargsSize = 2048

func kargsPatches(img *Image, appendArgs []string) ([]Patch, error) {
	raw, err := img.ReadFile(coreosKargsPath)
	if err != nil {
		return nil, fmt.Errorf("%w: no karg embed areas: %w", ErrNotCoreOS, err)
	}
	var info kargsInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", coreosKargsPath, err)
	}
	if info.Size <= 0 || info.Size > maxKargsSize || len(info.Files) == 0 {
		return nil, fmt.Errorf(
			"%w: %s describes implausible karg embed areas (size %d, %d files)",
			ErrNotCoreOS,
			coreosKargsPath,
			info.Size,
			len(info.Files),
		)
	}
	for _, a := range appendArgs {
		if strings.ContainsAny(a, "\n#") {
			return nil, fmt.Errorf("kernel argument %q contains a newline or #", a)
		}
	}
	kargs := strings.TrimSpace(strings.Join(append([]string{info.Default}, appendArgs...), " "))
	if len(kargs) >= info.Size {
		return nil, fmt.Errorf(
			"kernel arguments need %d bytes and %w, which holds %d",
			len(kargs)+1,
			ErrTooLarge,
			info.Size,
		)
	}
	patches := make([]Patch, 0, len(info.Files))
	for _, loc := range info.Files {
		f, err := img.Lookup(loc.Path)
		if err != nil {
			return nil, fmt.Errorf("%w: karg embed area: %w", ErrNotCoreOS, err)
		}
		if loc.Offset < 0 || loc.Offset+int64(info.Size) > f.Length {
			return nil, fmt.Errorf("%w: karg embed area overruns %s", ErrNotCoreOS, loc.Path)
		}
		pad, end := byte('#'), byte('\n')
		if loc.Pad != "" {
			pad = loc.Pad[0]
		}
		if loc.End != "" {
			end = loc.End[0]
		}
		data := bytes.Repeat([]byte{pad}, info.Size)
		copy(data, kargs)
		data[len(kargs)] = end
		patches = append(patches, Patch{Offset: f.Offset + loc.Offset, Data: data})
	}
	return patches, nil
}

// WriteCustomized copies the image at src to dst with the patches applied.
func WriteCustomized(dst, src string, patches []Patch) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return fmt.Errorf("copying %s: %w", src, err)
	}
	for _, p := range patches {
		if _, err := out.WriteAt(p.Data, p.Offset); err != nil {
			out.Close()
			return fmt.Errorf("writing %d bytes at %d: %w", len(p.Data), p.Offset, err)
		}
	}
	return out.Close()
}
