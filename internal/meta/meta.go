// Package meta reads when a photo was taken from the file itself: the EXIF
// block of JPEG, PNG, HEIC/HEIF/AVIF, and TIFF-based RAW (DNG) files. It is pure
// Go and reads only the parts of the file it needs.
package meta

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrNoDate means the file has no capture time (a screenshot, a download,
// an unsupported type).
var ErrNoDate = errors.New("no capture time in file")

// CaptureTime returns when the picture at path was taken, as the wall-clock
// time the camera recorded. Cameras store local time without a zone, so the
// result is in UTC by convention: compare it only with other capture times.
func CaptureTime(path string) (time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return time.Time{}, err
	}
	return captureTime(f, fi.Size(), strings.ToLower(filepath.Ext(path)))
}

func captureTime(r io.ReaderAt, size int64, ext string) (time.Time, error) {
	var tiff []byte
	var err error
	switch ext {
	case ".jpg", ".jpeg":
		tiff, err = jpegExif(r, size)
	case ".heic", ".heif", ".avif":
		tiff, err = heifExif(r, size)
	case ".png":
		tiff, err = pngExif(r, size)
	case ".dng", ".tif", ".tiff":
		// The EXIF data of a TIFF is the file itself; its directories sit
		// near the start or the end. The first megabyte covers cameras.
		tiff, err = readAt(r, 0, min(size, 1<<20))
	default:
		return time.Time{}, ErrNoDate
	}
	if err != nil {
		return time.Time{}, err
	}
	return tiffDate(tiff)
}

// maxExif bounds how much is read for one EXIF block (they are a few KB;
// some carry a large maker note or preview).
const maxExif = 4 << 20

func readAt(r io.ReaderAt, off, n int64) ([]byte, error) {
	if n < 0 || n > maxExif {
		return nil, ErrNoDate
	}
	b := make([]byte, n)
	if _, err := r.ReadAt(b, off); err != nil && !(errors.Is(err, io.EOF) && n == 0) {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, ErrNoDate // shorter than its own headers say
		}
		return nil, err
	}
	return b, nil
}

// jpegExif returns the TIFF data of the first APP1 "Exif" segment.
func jpegExif(r io.ReaderAt, size int64) ([]byte, error) {
	head, err := readAt(r, 0, min(size, 4))
	if err != nil || len(head) < 4 || head[0] != 0xFF || head[1] != 0xD8 {
		return nil, ErrNoDate
	}
	off := int64(2)
	for off+4 <= size {
		h, err := readAt(r, off, 4)
		if err != nil {
			return nil, err
		}
		if h[0] != 0xFF {
			return nil, ErrNoDate
		}
		marker := h[1]
		if marker == 0xFF { // fill byte
			off++
			continue
		}
		if marker == 0xD8 || (marker >= 0xD0 && marker <= 0xD7) || marker == 0x01 {
			off += 2
			continue
		}
		if marker == 0xDA || marker == 0xD9 { // image data: no EXIF after this
			return nil, ErrNoDate
		}
		n := int64(binary.BigEndian.Uint16(h[2:]))
		if n < 2 {
			return nil, ErrNoDate
		}
		if marker == 0xE1 && n >= 8 {
			seg, err := readAt(r, off+4, min(n-2, size-off-4))
			if err != nil {
				return nil, err
			}
			if len(seg) > 6 && string(seg[:6]) == "Exif\x00\x00" {
				return seg[6:], nil
			}
		}
		off += 2 + n
	}
	return nil, ErrNoDate
}

// pngExif returns the TIFF data of a PNG's eXIf chunk (screenshots from
// phones have one).
func pngExif(r io.ReaderAt, size int64) ([]byte, error) {
	sig, err := readAt(r, 0, min(size, 8))
	if err != nil || string(sig) != "\x89PNG\r\n\x1a\n" {
		return nil, ErrNoDate
	}
	off := int64(8)
	for chunks := 0; off+12 <= size && chunks < 256; chunks++ {
		h, err := readAt(r, off, 8)
		if err != nil {
			return nil, err
		}
		n := int64(binary.BigEndian.Uint32(h))
		switch string(h[4:8]) {
		case "eXIf":
			return readAt(r, off+8, min(n, size-off-8))
		case "IEND":
			return nil, ErrNoDate
		}
		off += 12 + n
	}
	return nil, ErrNoDate
}

// box is one ISO base media file format box.
type box struct {
	typ        string
	start, end int64 // of the payload
}

// boxes lists the boxes in [off, end).
func boxes(r io.ReaderAt, off, end int64) ([]box, error) {
	var out []box
	for off+8 <= end && len(out) < 4096 {
		h, err := readAt(r, off, 8)
		if err != nil {
			return nil, err
		}
		n := int64(binary.BigEndian.Uint32(h))
		hdr := int64(8)
		switch n {
		case 1:
			ext, err := readAt(r, off+8, 8)
			if err != nil {
				return nil, err
			}
			n, hdr = int64(binary.BigEndian.Uint64(ext)), 16
		case 0:
			n = end - off // to the end of the enclosing box
		}
		if n < hdr || off+n > end {
			return out, nil // damaged or truncated: keep what was read
		}
		out = append(out, box{typ: string(h[4:8]), start: off + hdr, end: off + n})
		off += n
	}
	return out, nil
}

func find(bs []box, typ string) (box, bool) {
	for _, b := range bs {
		if b.typ == typ {
			return b, true
		}
	}
	return box{}, false
}

// heifExif returns the TIFF data of the "Exif" item of a HEIF file: the
// item is named in meta/iinf and located through meta/iloc.
func heifExif(r io.ReaderAt, size int64) ([]byte, error) {
	top, err := boxes(r, 0, size)
	if err != nil {
		return nil, err
	}
	meta, ok := find(top, "meta")
	if !ok {
		return nil, ErrNoDate
	}
	inner, err := boxes(r, meta.start+4, meta.end) // meta is a full box: skip version and flags
	if err != nil {
		return nil, err
	}
	iinf, ok1 := find(inner, "iinf")
	iloc, ok2 := find(inner, "iloc")
	if !ok1 || !ok2 {
		return nil, ErrNoDate
	}
	id, err := heifExifItem(r, iinf)
	if err != nil {
		return nil, err
	}
	off, n, err := heifItemExtent(r, iloc, id)
	if err != nil {
		return nil, err
	}
	b, err := readAt(r, off, n)
	if err != nil {
		return nil, err
	}
	// The item starts with the offset of the TIFF header, usually past "Exif\0\0".
	if len(b) < 4 {
		return nil, ErrNoDate
	}
	skip := int64(binary.BigEndian.Uint32(b)) + 4
	if skip >= int64(len(b)) {
		return nil, ErrNoDate
	}
	return b[skip:], nil
}

// heifExifItem returns the ID of the item of type "Exif".
func heifExifItem(r io.ReaderAt, iinf box) (uint32, error) {
	h, err := readAt(r, iinf.start, min(iinf.end-iinf.start, 8))
	if err != nil || len(h) < 6 {
		return 0, ErrNoDate
	}
	entries := iinf.start + 6 // version, flags, 16-bit count
	if h[0] != 0 {
		entries = iinf.start + 8 // 32-bit count
	}
	infes, err := boxes(r, entries, iinf.end)
	if err != nil {
		return 0, err
	}
	for _, e := range infes {
		if e.typ != "infe" {
			continue
		}
		b, err := readAt(r, e.start, min(e.end-e.start, 16))
		if err != nil {
			return 0, err
		}
		// version 2: item_ID(16) protection(16) type(32); version 3: item_ID(32) ...
		switch {
		case len(b) >= 12 && b[0] == 2 && string(b[8:12]) == "Exif":
			return uint32(binary.BigEndian.Uint16(b[4:])), nil
		case len(b) >= 14 && b[0] == 3 && string(b[10:14]) == "Exif":
			return binary.BigEndian.Uint32(b[4:]), nil
		}
	}
	return 0, ErrNoDate
}

// heifItemExtent returns where the first extent of an item is in the file.
func heifItemExtent(r io.ReaderAt, iloc box, id uint32) (off, n int64, err error) {
	b, err := readAt(r, iloc.start, iloc.end-iloc.start)
	if err != nil {
		return 0, 0, err
	}
	p := 0
	need := func(k int) bool { return p+k <= len(b) }
	uintN := func(k int) (v int64) { // k is 0, 4, or 8 bytes
		for i := 0; i < k; i++ {
			v = v<<8 | int64(b[p+i])
		}
		p += k
		return v
	}
	if !need(6) {
		return 0, 0, ErrNoDate
	}
	version := b[0]
	offSize, lenSize := int(b[4]>>4), int(b[4]&15)
	baseSize, idxSize := int(b[5]>>4), int(b[5]&15)
	p = 6
	var count int
	if version < 2 {
		if !need(2) {
			return 0, 0, ErrNoDate
		}
		count = int(uintN(2))
	} else {
		if !need(4) {
			return 0, 0, ErrNoDate
		}
		count = int(uintN(4))
	}
	if version == 0 {
		idxSize = 0
	}
	for i := 0; i < count; i++ {
		idLen := 2
		if version >= 2 {
			idLen = 4
		}
		fixed := idLen + 2 + baseSize + 2
		if version >= 1 {
			fixed += 2 // construction method
		}
		if !need(fixed) {
			return 0, 0, ErrNoDate
		}
		item := uint32(uintN(idLen))
		method := int64(0)
		if version >= 1 {
			method = uintN(2) & 15
		}
		p += 2 // data reference index
		base := uintN(baseSize)
		extents := int(uintN(2))
		for e := 0; e < extents; e++ {
			if !need(idxSize + offSize + lenSize) {
				return 0, 0, ErrNoDate
			}
			p += idxSize
			eo, el := uintN(offSize), uintN(lenSize)
			if item == id && e == 0 {
				if method != 0 { // stored inside another box, not at a file offset
					return 0, 0, ErrNoDate
				}
				return base + eo, el, nil
			}
		}
	}
	return 0, 0, ErrNoDate
}

// EXIF tags.
const (
	tagDateTime         = 0x0132 // when the file was last changed
	tagExifIFD          = 0x8769
	tagDateTimeOriginal = 0x9003 // when the picture was taken
	tagDateTimeDigital  = 0x9004
)

// tiffDate returns the capture time in TIFF data, preferring
// DateTimeOriginal over DateTimeDigitized over DateTime.
func tiffDate(t []byte) (time.Time, error) {
	if len(t) < 8 {
		return time.Time{}, ErrNoDate
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return time.Time{}, ErrNoDate
	}
	found := map[uint16]string{}
	var exifIFD int64
	walk := func(ifd int64) {
		if ifd < 8 || ifd+2 > int64(len(t)) {
			return
		}
		count := int64(bo.Uint16(t[ifd:]))
		for k := int64(0); k < count; k++ {
			e := ifd + 2 + 12*k
			if e+12 > int64(len(t)) {
				return
			}
			tag, typ, n := bo.Uint16(t[e:]), bo.Uint16(t[e+2:]), int64(bo.Uint32(t[e+4:]))
			switch tag {
			case tagExifIFD:
				exifIFD = int64(bo.Uint32(t[e+8:]))
			case tagDateTime, tagDateTimeOriginal, tagDateTimeDigital:
				off := int64(bo.Uint32(t[e+8:]))
				if typ == 2 && n >= 19 && n <= 32 && off+n <= int64(len(t)) {
					found[tag] = string(t[off : off+19])
				}
			}
		}
	}
	walk(int64(bo.Uint32(t[4:])))
	if exifIFD != 0 {
		walk(exifIFD)
	}
	for _, tag := range []uint16{tagDateTimeOriginal, tagDateTimeDigital, tagDateTime} {
		if s, ok := found[tag]; ok {
			if ts, err := time.Parse("2006:01:02 15:04:05", s); err == nil && ts.Year() > 1970 {
				return ts, nil
			}
		}
	}
	return time.Time{}, ErrNoDate
}
