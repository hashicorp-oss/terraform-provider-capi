// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

// Package liveiso customizes a stock live ISO without rebuilding it: the
// changes go into areas the image reserves for them, so the boot records,
// the El Torito catalog and the hybrid MBR/GPT stay byte for byte what the
// distribution published. Today that is Fedora CoreOS: an Ignition config
// in the initrd embed area and kernel arguments in the karg embed areas,
// the format coreos-installer's `iso customize` writes.
package liveiso

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	sectorSize = 2048
	// The volume descriptors start at sector 16.
	firstDescriptor = 16
	maxDescriptors  = 64
	// Directory nesting deeper than this is refused rather than followed.
	maxDepth = 16
)

// ErrNotFound reports a path the image does not contain.
var ErrNotFound = errors.New("not found in ISO")

// File is a file's data extent in the image.
type File struct {
	// Offset is the byte offset of the data in the image.
	Offset int64
	// Length is the data length in bytes.
	Length int64
}

// Image reads the primary ISO 9660 directory tree of an image.
type Image struct {
	r    io.ReaderAt
	root record
}

// record is the part of an ISO 9660 directory record this package uses.
type record struct {
	extent uint32 // first sector
	length uint32 // bytes
	dir    bool
	name   string
}

// Open reads the primary volume descriptor of an ISO 9660 image.
func Open(r io.ReaderAt) (*Image, error) {
	buf := make([]byte, sectorSize)
	for i := range maxDescriptors {
		if _, err := r.ReadAt(buf, int64(firstDescriptor+i)*sectorSize); err != nil {
			return nil, fmt.Errorf("reading volume descriptor %d: %w", i, err)
		}
		if string(buf[1:6]) != "CD001" {
			return nil, errors.New("not an ISO 9660 image: no CD001 volume descriptor")
		}
		switch buf[0] {
		case 1: // primary volume descriptor
			root, err := parseRecord(buf[156:190])
			if err != nil {
				return nil, fmt.Errorf("root directory record: %w", err)
			}
			return &Image{r: r, root: root}, nil
		case 255: // terminator
			return nil, errors.New("no primary volume descriptor")
		}
	}
	return nil, errors.New("no primary volume descriptor in the first descriptors")
}

// Lookup finds a file by path, matching each component against the ISO
// 9660 name case-insensitively and without its ";version" suffix, as
// coreos-installer does (it upper-cases the path it is given).
func (img *Image) Lookup(path string) (File, error) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) > maxDepth {
		return File{}, fmt.Errorf("%s: path deeper than %d", path, maxDepth)
	}
	cur := img.root
	for i, part := range parts {
		next, err := img.child(cur, part)
		if err != nil {
			return File{}, fmt.Errorf("%s: %w", path, err)
		}
		if last := i == len(parts)-1; last == next.dir {
			if last {
				return File{}, fmt.Errorf("%s: is a directory", path)
			}
			return File{}, fmt.Errorf("%s: %s is not a directory", path, part)
		}
		cur = next
	}
	return File{
		Offset: int64(cur.extent) * sectorSize,
		Length: int64(cur.length),
	}, nil
}

// child returns the entry of directory dir named name.
func (img *Image) child(dir record, name string) (record, error) {
	want := strings.ToUpper(name)
	data := make([]byte, dir.length)
	if _, err := img.r.ReadAt(data, int64(dir.extent)*sectorSize); err != nil {
		return record{}, fmt.Errorf("reading directory: %w", err)
	}
	for off := 0; off < len(data); {
		n := int(data[off])
		if n == 0 {
			// Records never cross a sector boundary: the rest of this
			// sector is padding.
			off = (off/sectorSize + 1) * sectorSize
			continue
		}
		if off+n > len(data) {
			return record{}, errors.New("directory record overruns its directory")
		}
		rec, err := parseRecord(data[off : off+n])
		if err != nil {
			return record{}, err
		}
		if rec.name == want {
			return rec, nil
		}
		off += n
	}
	return record{}, fmt.Errorf("%s: %w", name, ErrNotFound)
}

// parseRecord decodes one directory record. The current (0x00) and parent
// (0x01) entries get names that match nothing.
func parseRecord(b []byte) (record, error) {
	if len(b) < 34 || int(b[0]) > len(b) {
		return record{}, errors.New("short directory record")
	}
	nameLen := int(b[32])
	if 33+nameLen > int(b[0]) {
		return record{}, errors.New("directory record name overruns the record")
	}
	raw := b[33 : 33+nameLen]
	name := string(raw)
	switch {
	case nameLen == 1 && raw[0] == 0:
		name = "\x00."
	case nameLen == 1 && raw[0] == 1:
		name = "\x00.."
	default:
		if i := strings.IndexByte(name, ';'); i >= 0 {
			name = name[:i]
		}
		name = strings.TrimSuffix(name, ".")
	}
	return record{
		// Both-endian fields: the little-endian half comes first.
		extent: binary.LittleEndian.Uint32(b[2:6]),
		length: binary.LittleEndian.Uint32(b[10:14]),
		dir:    b[25]&0x02 != 0,
		name:   strings.ToUpper(name),
	}, nil
}

// ReadFile returns a file's contents.
func (img *Image) ReadFile(path string) ([]byte, error) {
	f, err := img.Lookup(path)
	if err != nil {
		return nil, err
	}
	data := make([]byte, f.Length)
	if _, err := img.r.ReadAt(data, f.Offset); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return data, nil
}
