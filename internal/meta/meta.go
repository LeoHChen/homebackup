// Package meta reads what a photo or video says about itself: when and where
// it was taken, with which camera, and how large it is. It reads the EXIF
// block of JPEG, PNG, HEIC/HEIF/AVIF, and TIFF-based RAW (DNG) files and the
// headers of QuickTime and MP4 videos. It is pure Go and reads only the
// parts of a file it needs.
package meta

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ErrNoDate means the file has no capture time (a screenshot, a download,
// an unsupported type).
var ErrNoDate = errors.New("no capture time in file")

// Info is what a photo or video file says about itself. Every field is
// optional: zero means the file does not say.
type Info struct {
	// Taken is when the picture was taken, as the wall-clock time where it
	// was taken. It is in UTC by convention: compare it only with other
	// capture times. Videos that record only a UTC instant are shown in the
	// zone of this computer.
	Taken time.Time
	// HasZone says ZoneMin is known: the offset of Taken from UTC in minutes
	// (positive east), so Taken minus ZoneMin is the exact instant.
	HasZone bool
	ZoneMin int
	// HasGPS says Lat and Lon (in degrees, positive north and east) are known.
	HasGPS   bool
	Lat, Lon float64
	// Make and Model name the camera.
	Make, Model string
	// Width and Height are the size in pixels as displayed (after rotation).
	Width, Height int
	// Duration is the length of a video.
	Duration time.Duration
}

// Read returns what the file at path says about itself. A file of an
// unsupported type, or one that is damaged, gives an empty Info; the error
// is for files that cannot be read at all.
func Read(path string) (Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return Info{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return Info{}, err
	}
	in, err := read(f, fi.Size(), strings.ToLower(filepath.Ext(path)))
	if errors.Is(err, ErrNoDate) {
		err = nil // nothing (more) to be found; keep what was
	}
	return in, err
}

// CaptureTime returns when the picture at path was taken (see Info.Taken),
// or ErrNoDate.
func CaptureTime(path string) (time.Time, error) {
	in, err := Read(path)
	if err != nil {
		return time.Time{}, err
	}
	if in.Taken.IsZero() {
		return time.Time{}, ErrNoDate
	}
	return in.Taken, nil
}

func read(r io.ReaderAt, size int64, ext string) (Info, error) {
	var in info
	var tiff []byte
	var w, h int
	var err error
	switch ext {
	case ".jpg", ".jpeg":
		tiff, w, h, err = jpegScan(r, size)
	case ".heic", ".heif", ".avif":
		tiff, w, h, err = heifScan(r, size)
	case ".png":
		tiff, w, h, err = pngScan(r, size)
	case ".dng", ".tif", ".tiff":
		// The EXIF data of a TIFF is the file itself; its directories sit
		// near the start or the end. The first megabyte covers cameras.
		tiff, err = readAt(r, 0, min(size, 1<<20))
	case ".mov", ".mp4", ".m4v", ".qt", ".3gp":
		return videoInfo(r, size)
	default:
		return Info{}, ErrNoDate
	}
	if tiff != nil {
		in = tiffInfo(tiff)
	}
	if in.Width == 0 || in.Height == 0 {
		// The container's own size is before rotation, like EXIF's.
		in.Width, in.Height = w, h
		if in.rotated {
			in.Width, in.Height = h, w
		}
	}
	return in.public(), err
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

// jpegScan returns the TIFF data of the first APP1 "Exif" segment and the
// picture's size from its frame header.
func jpegScan(r io.ReaderAt, size int64) (tiff []byte, w, h int, err error) {
	head, err := readAt(r, 0, min(size, 4))
	if err != nil || len(head) < 4 || head[0] != 0xFF || head[1] != 0xD8 {
		return nil, 0, 0, ErrNoDate
	}
	off := int64(2)
	for off+4 <= size {
		hd, err := readAt(r, off, 4)
		if err != nil {
			return tiff, w, h, err
		}
		if hd[0] != 0xFF {
			return tiff, w, h, ErrNoDate
		}
		marker := hd[1]
		if marker == 0xFF { // fill byte
			off++
			continue
		}
		if marker == 0xD8 || (marker >= 0xD0 && marker <= 0xD7) || marker == 0x01 {
			off += 2
			continue
		}
		if marker == 0xDA || marker == 0xD9 { // image data: nothing of use after this
			return tiff, w, h, nil
		}
		n := int64(binary.BigEndian.Uint16(hd[2:]))
		if n < 2 {
			return tiff, w, h, ErrNoDate
		}
		switch {
		case marker == 0xE1 && n >= 8 && tiff == nil:
			seg, err := readAt(r, off+4, min(n-2, size-off-4))
			if err != nil {
				return tiff, w, h, err
			}
			if len(seg) > 6 && string(seg[:6]) == "Exif\x00\x00" {
				tiff = seg[6:]
			}
		case marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC && n >= 7:
			// A frame header: precision, height, width.
			sof, err := readAt(r, off+4, 5)
			if err != nil {
				return tiff, w, h, err
			}
			h, w = int(binary.BigEndian.Uint16(sof[1:])), int(binary.BigEndian.Uint16(sof[3:]))
			return tiff, w, h, nil // comes after the EXIF segment
		}
		off += 2 + n
	}
	return tiff, w, h, nil
}

// pngScan returns the TIFF data of a PNG's eXIf chunk (screenshots from
// phones have one) and the picture's size.
func pngScan(r io.ReaderAt, size int64) (tiff []byte, w, h int, err error) {
	sig, err := readAt(r, 0, min(size, 8))
	if err != nil || string(sig) != "\x89PNG\r\n\x1a\n" {
		return nil, 0, 0, ErrNoDate
	}
	off := int64(8)
	for chunks := 0; off+12 <= size && chunks < 256; chunks++ {
		hd, err := readAt(r, off, 8)
		if err != nil {
			return nil, w, h, err
		}
		n := int64(binary.BigEndian.Uint32(hd))
		switch string(hd[4:8]) {
		case "IHDR":
			if d, err := readAt(r, off+8, min(8, size-off-8)); err == nil && len(d) == 8 {
				w, h = int(binary.BigEndian.Uint32(d)), int(binary.BigEndian.Uint32(d[4:]))
			}
		case "eXIf":
			tiff, err = readAt(r, off+8, min(n, size-off-8))
			return tiff, w, h, err
		case "IEND":
			return nil, w, h, nil
		}
		off += 12 + n
	}
	return nil, w, h, nil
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

// heifScan returns the TIFF data of the "Exif" item of a HEIF file (the
// item is named in meta/iinf and located through meta/iloc) and the size of
// its largest image.
func heifScan(r io.ReaderAt, size int64) (tiff []byte, w, h int, err error) {
	top, err := boxes(r, 0, size)
	if err != nil {
		return nil, 0, 0, err
	}
	meta, ok := find(top, "meta")
	if !ok {
		return nil, 0, 0, ErrNoDate
	}
	inner, err := boxes(r, meta.start+4, meta.end) // meta is a full box: skip version and flags
	if err != nil {
		return nil, 0, 0, err
	}
	w, h = heifSize(r, inner)
	iinf, ok1 := find(inner, "iinf")
	iloc, ok2 := find(inner, "iloc")
	if !ok1 || !ok2 {
		return nil, w, h, ErrNoDate
	}
	id, err := heifExifItem(r, iinf)
	if err != nil {
		return nil, w, h, err
	}
	off, n, err := heifItemExtent(r, iloc, id)
	if err != nil {
		return nil, w, h, err
	}
	b, err := readAt(r, off, n)
	if err != nil {
		return nil, w, h, err
	}
	// The item starts with the offset of the TIFF header, usually past "Exif\0\0".
	if len(b) < 4 {
		return nil, w, h, ErrNoDate
	}
	skip := int64(binary.BigEndian.Uint32(b)) + 4
	if skip >= int64(len(b)) {
		return nil, w, h, ErrNoDate
	}
	return b[skip:], w, h, nil
}

// heifSize returns the largest image size among the properties in
// meta/iprp/ipco: a picture stored as tiles also lists its full size.
func heifSize(r io.ReaderAt, inner []box) (w, h int) {
	iprp, ok := find(inner, "iprp")
	if !ok {
		return 0, 0
	}
	props, _ := boxes(r, iprp.start, iprp.end)
	ipco, ok := find(props, "ipco")
	if !ok {
		return 0, 0
	}
	list, _ := boxes(r, ipco.start, ipco.end)
	for _, p := range list {
		if p.typ != "ispe" || p.end-p.start < 12 {
			continue
		}
		b, err := readAt(r, p.start, 12)
		if err != nil {
			continue
		}
		pw, ph := int(binary.BigEndian.Uint32(b[4:])), int(binary.BigEndian.Uint32(b[8:]))
		if pw*ph > w*h {
			w, h = pw, ph
		}
	}
	return w, h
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
	tagImageWidth       = 0x0100
	tagImageLength      = 0x0101
	tagMake             = 0x010F
	tagModel            = 0x0110
	tagOrientation      = 0x0112
	tagDateTime         = 0x0132 // when the file was last changed
	tagSubIFDs          = 0x014A
	tagExifIFD          = 0x8769
	tagGPSIFD           = 0x8825
	tagDateTimeOriginal = 0x9003 // when the picture was taken
	tagDateTimeDigital  = 0x9004
	tagOffsetTime       = 0x9010 // the zone of DateTime
	tagOffsetOriginal   = 0x9011
	tagOffsetDigital    = 0x9012
	tagPixelX           = 0xA002
	tagPixelY           = 0xA003

	gpsLatRef = 1
	gpsLat    = 2
	gpsLonRef = 3
	gpsLon    = 4
)

// info is an Info being put together.
type info struct {
	Info
	rotated bool // EXIF orientation 5 to 8: shown turned by a quarter
}

func (in info) public() Info { return in.Info }

// field is one entry of a TIFF directory with the bytes of its value.
type field struct {
	typ uint16
	n   int64
	val []byte
}

type tiffData struct {
	t  []byte
	bo binary.ByteOrder
}

var tiffSizes = map[uint16]int64{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 7: 1, 9: 4, 10: 8, 13: 4}

// dir returns the entries of the directory at off, by tag.
func (d tiffData) dir(off int64) map[uint16]field {
	out := map[uint16]field{}
	if off < 8 || off+2 > int64(len(d.t)) {
		return out
	}
	count := int64(d.bo.Uint16(d.t[off:]))
	for k := int64(0); k < count; k++ {
		e := off + 2 + 12*k
		if e+12 > int64(len(d.t)) {
			break
		}
		f := field{typ: d.bo.Uint16(d.t[e+2:]), n: int64(d.bo.Uint32(d.t[e+4:]))}
		size := tiffSizes[f.typ] * f.n
		at := e + 8
		if size > 4 {
			at = int64(d.bo.Uint32(d.t[e+8:]))
		}
		if size <= 0 || f.n > 1<<16 || at+size > int64(len(d.t)) {
			continue
		}
		f.val = d.t[at : at+size]
		out[d.bo.Uint16(d.t[e:])] = f
	}
	return out
}

func (d tiffData) text(f field) string {
	if f.typ != 2 {
		return ""
	}
	s := string(f.val)
	if i := strings.IndexByte(s, 0); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// num returns the first value of an integer field.
func (d tiffData) num(f field) int64 {
	switch {
	case f.typ == 1 && len(f.val) >= 1:
		return int64(f.val[0])
	case f.typ == 3 && len(f.val) >= 2:
		return int64(d.bo.Uint16(f.val))
	case (f.typ == 4 || f.typ == 9) && len(f.val) >= 4:
		return int64(d.bo.Uint32(f.val))
	}
	return 0
}

// degrees reads a GPS coordinate: three rationals for degrees, minutes, seconds.
func (d tiffData) degrees(f field) (float64, bool) {
	if f.typ != 5 || f.n != 3 || len(f.val) < 24 {
		return 0, false
	}
	var v [3]float64
	for i := range v {
		num, den := d.bo.Uint32(f.val[8*i:]), d.bo.Uint32(f.val[8*i+4:])
		if den == 0 {
			if num != 0 {
				return 0, false
			}
			den = 1
		}
		v[i] = float64(num) / float64(den)
	}
	return v[0] + v[1]/60 + v[2]/3600, true
}

// parseDate reads "2006:01:02 15:04:05" (some writers use dashes).
func parseDate(s string) (time.Time, bool) {
	if len(s) < 19 {
		return time.Time{}, false
	}
	b := []byte(s[:19])
	b[4], b[7] = ':', ':'
	ts, err := time.Parse("2006:01:02 15:04:05", string(b))
	return ts, err == nil && ts.Year() > 1970
}

// parseZone reads "+08:00" as minutes east of UTC.
func parseZone(s string) (int, bool) {
	if len(s) < 6 || (s[0] != '+' && s[0] != '-') || s[3] != ':' {
		return 0, false
	}
	hh, err1 := strconv.Atoi(s[1:3])
	mm, err2 := strconv.Atoi(s[4:6])
	if err1 != nil || err2 != nil || hh > 14 || mm > 59 {
		return 0, false
	}
	m := hh*60 + mm
	if s[0] == '-' {
		m = -m
	}
	return m, true
}

// tiffInfo reads EXIF data. The capture time is DateTimeOriginal, else
// DateTimeDigitized, else DateTime.
func tiffInfo(t []byte) info {
	var in info
	if len(t) < 8 {
		return in
	}
	d := tiffData{t: t}
	switch string(t[:2]) {
	case "II":
		d.bo = binary.LittleEndian
	case "MM":
		d.bo = binary.BigEndian
	default:
		return in
	}
	ifd0 := d.dir(int64(d.bo.Uint32(t[4:])))
	exif := map[uint16]field{}
	if f, ok := ifd0[tagExifIFD]; ok {
		exif = d.dir(d.num(f))
	}
	for _, c := range []struct {
		dir       map[uint16]field
		date, off uint16
	}{{exif, tagDateTimeOriginal, tagOffsetOriginal}, {exif, tagDateTimeDigital, tagOffsetDigital}, {ifd0, tagDateTime, tagOffsetTime}} {
		if ts, ok := parseDate(d.text(c.dir[c.date])); ok {
			in.Taken = ts
			in.ZoneMin, in.HasZone = parseZone(d.text(exif[c.off]))
			break
		}
	}
	in.Make, in.Model = d.text(ifd0[tagMake]), d.text(ifd0[tagModel])
	if o := d.num(ifd0[tagOrientation]); o >= 5 && o <= 8 {
		in.rotated = true
	}
	w, h := int(d.num(exif[tagPixelX])), int(d.num(exif[tagPixelY]))
	if w == 0 || h == 0 {
		// A TIFF or DNG: the first directory is often a preview and the
		// picture itself is in a sub-directory. Take the largest.
		w, h = int(d.num(ifd0[tagImageWidth])), int(d.num(ifd0[tagImageLength]))
		if f, ok := ifd0[tagSubIFDs]; ok && (f.typ == 4 || f.typ == 13) {
			for i := int64(0); i < f.n && i < 8 && 4*i+4 <= int64(len(f.val)); i++ {
				sub := d.dir(int64(d.bo.Uint32(f.val[4*i:])))
				if sw, sh := int(d.num(sub[tagImageWidth])), int(d.num(sub[tagImageLength])); sw*sh > w*h {
					w, h = sw, sh
				}
			}
		}
	}
	if w > 0 && h > 0 {
		in.Width, in.Height = w, h
		if in.rotated {
			in.Width, in.Height = h, w
		}
	}
	if f, ok := ifd0[tagGPSIFD]; ok {
		gps := d.dir(d.num(f))
		lat, ok1 := d.degrees(gps[gpsLat])
		lon, ok2 := d.degrees(gps[gpsLon])
		if ok1 && ok2 && lat <= 90 && lon <= 180 && (lat != 0 || lon != 0) {
			if strings.HasPrefix(d.text(gps[gpsLatRef]), "S") {
				lat = -lat
			}
			if strings.HasPrefix(d.text(gps[gpsLonRef]), "W") {
				lon = -lon
			}
			in.Lat, in.Lon, in.HasGPS = lat, lon, true
		}
	}
	return in
}
