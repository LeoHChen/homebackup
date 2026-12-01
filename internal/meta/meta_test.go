package meta

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// tiff builds EXIF data: IFD0 with DateTime (if set) and a pointer to an
// EXIF directory holding DateTimeOriginal (if set).
func tiff(bo binary.ByteOrder, dateTime, original string) []byte {
	b := make([]byte, 8)
	if bo == binary.LittleEndian {
		copy(b, "II")
	} else {
		copy(b, "MM")
	}
	bo.PutUint16(b[2:], 42)
	bo.PutUint32(b[4:], 8)
	entry := func(tag, typ uint16, n, val uint32) []byte {
		e := make([]byte, 12)
		bo.PutUint16(e, tag)
		bo.PutUint16(e[2:], typ)
		bo.PutUint32(e[4:], n)
		bo.PutUint32(e[8:], val)
		return e
	}
	// Layout: IFD0 (2 entries) at 8, EXIF IFD (1 entry) at 38, strings after.
	const exifIFD, str1, str2 = 38, 56, 76
	ifd0 := []byte{0, 0}
	bo.PutUint16(ifd0, 2)
	ifd0 = append(ifd0, entry(tagDateTime, 2, 20, str1)...)
	ifd0 = append(ifd0, entry(tagExifIFD, 4, 1, exifIFD)...)
	ifd0 = append(ifd0, 0, 0, 0, 0)
	exif := []byte{0, 0}
	bo.PutUint16(exif, 1)
	exif = append(exif, entry(tagDateTimeOriginal, 2, 20, str2)...)
	exif = append(exif, 0, 0, 0, 0)
	pad := func(s string) []byte { return append([]byte(s), make([]byte, 20-len(s))...) }
	b = append(b, ifd0...)
	b = append(b, exif...)
	b = append(b, pad(dateTime)...)
	b = append(b, pad(original)...)
	return b
}

func be32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }

func bx(typ string, payload ...[]byte) []byte {
	p := bytes.Join(payload, nil)
	return append(append(be32(uint32(8+len(p))), typ...), p...)
}

func jpeg(exif []byte) []byte {
	seg := func(marker byte, p []byte) []byte {
		return append([]byte{0xFF, marker, byte((len(p) + 2) >> 8), byte(len(p) + 2)}, p...)
	}
	b := []byte{0xFF, 0xD8}
	b = append(b, seg(0xE0, []byte("JFIF\x00\x01\x02"))...)
	if exif != nil {
		b = append(b, seg(0xE1, append([]byte("Exif\x00\x00"), exif...))...)
	}
	return append(b, 0xFF, 0xDA, 0, 2, 1, 2, 3, 0xFF, 0xD9)
}

func png(exif []byte) []byte {
	chunk := func(typ string, p []byte) []byte {
		return append(append(append(be32(uint32(len(p))), typ...), p...), 0, 0, 0, 0)
	}
	b := []byte("\x89PNG\r\n\x1a\n")
	b = append(b, chunk("IHDR", make([]byte, 13))...)
	if exif != nil {
		b = append(b, chunk("eXIf", exif)...)
	}
	b = append(b, chunk("IDAT", []byte{1, 2, 3})...)
	return append(b, chunk("IEND", nil)...)
}

// heic builds a HEIF file whose item 7 is the EXIF block, stored in mdat.
func heic(exif []byte, infeVersion byte) []byte {
	item := append(append(be32(6), "Exif\x00\x00"...), exif...)
	var infe []byte
	if infeVersion == 2 {
		infe = bx("infe", []byte{2, 0, 0, 0, 0, 7, 0, 0}, []byte("Exif"), []byte{0})
	} else {
		infe = bx("infe", []byte{3, 0, 0, 0, 0, 0, 0, 7, 0, 0}, []byte("Exif"), []byte{0})
	}
	other := bx("infe", []byte{2, 0, 0, 0, 0, 1, 0, 0}, []byte("hvc1"), []byte{0})
	iinf := bx("iinf", []byte{0, 0, 0, 0, 0, 2}, other, infe)
	ftyp := bx("ftyp", []byte("heic\x00\x00\x00\x00mif1heic"))
	build := func(off uint32) []byte {
		// version 1, 4-byte offsets and lengths, no base offset; two items.
		iloc := bx("iloc", []byte{1, 0, 0, 0, 0x44, 0x00, 0, 2},
			[]byte{0, 1, 0, 0, 0, 0, 0, 1}, be32(9999), be32(10),
			[]byte{0, 7, 0, 0, 0, 0, 0, 1}, be32(off), be32(uint32(len(item))))
		meta := bx("meta", []byte{0, 0, 0, 0}, bx("hdlr", make([]byte, 24)), iinf, iloc)
		return append(append(ftyp, meta...), bx("mdat", []byte("xxxx"), item)...)
	}
	n := len(build(0)) - len(item) // where the item starts
	return build(uint32(n))
}

func TestCaptureTime(t *testing.T) {
	want := time.Date(2025, 6, 5, 18, 3, 30, 0, time.UTC)
	const orig, edited = "2025:06:05 18:03:30", "2026:01:02 03:04:05"
	le, be := tiff(binary.LittleEndian, edited, orig), tiff(binary.BigEndian, edited, orig)
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		data []byte
		want time.Time
		none bool
	}{
		"a.jpg":       {jpeg(le), want, false},
		"b.JPEG":      {jpeg(be), want, false},
		"noexif.jpg":  {jpeg(nil), time.Time{}, true},
		"c.png":       {png(be), want, false},
		"shot.png":    {png(nil), time.Time{}, true},
		"d.HEIC":      {heic(be, 2), want, false},
		"e.heif":      {heic(le, 3), want, false},
		"raw.dng":     {le, want, false},
		"clip.mov":    {[]byte("not a movie"), time.Time{}, true},
		"notes.txt":   {[]byte("hello"), time.Time{}, true},
		"cut.heic":    {heic(be, 2)[:60], time.Time{}, true},
		"garbage.jpg": {[]byte{0xFF, 0xD8, 0xFF, 0xE1, 0xFF, 0xFF, 1, 2, 3}, time.Time{}, true},
		// Only the "last changed" time: better than nothing.
		"edited.jpg": {jpeg(tiff(binary.LittleEndian, edited, "")), time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), false},
		"zeros.jpg":  {jpeg(tiff(binary.LittleEndian, "0000:00:00 00:00:00", "")), time.Time{}, true},
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, tc.data, 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := CaptureTime(p)
		switch {
		case tc.none && !errors.Is(err, ErrNoDate):
			t.Errorf("%s: got %v, %v; want ErrNoDate", name, got, err)
		case !tc.none && (err != nil || !got.Equal(tc.want)):
			t.Errorf("%s: got %v, %v; want %v", name, got, err, tc.want)
		}
	}
	if _, err := CaptureTime(filepath.Join(dir, "missing.jpg")); err == nil || errors.Is(err, ErrNoDate) {
		t.Errorf("missing file: %v", err)
	}
}
