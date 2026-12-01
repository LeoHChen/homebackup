package meta

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// ent is one TIFF directory entry for richTIFF: a string, a uint16, a
// uint32, or rationals ([]uint32 as numerator/denominator pairs).
type ent struct {
	tag uint16
	val any
}

// richTIFF builds big-endian EXIF data with IFD0, an EXIF directory, and a
// GPS directory.
func richTIFF(ifd0, exif, gps []ent) []byte {
	bo := binary.BigEndian
	ifd0 = append(ifd0, ent{tagExifIFD, uint32(0)}, ent{tagGPSIFD, uint32(0)})
	size := func(es []ent) int { return 2 + 12*len(es) + 4 }
	offExif := 8 + size(ifd0)
	offGPS := offExif + size(exif)
	data := offGPS + size(gps)
	ifd0[len(ifd0)-2].val, ifd0[len(ifd0)-1].val = uint32(offExif), uint32(offGPS)
	var dirs, extra bytes.Buffer
	for _, es := range [][]ent{ifd0, exif, gps} {
		binary.Write(&dirs, bo, uint16(len(es)))
		for _, e := range es {
			var typ uint16
			var n uint32
			var raw []byte
			switch v := e.val.(type) {
			case string:
				typ, raw = 2, append([]byte(v), 0)
				n = uint32(len(raw))
			case uint16:
				typ, n, raw = 3, 1, bo.AppendUint16(nil, v)
			case uint32:
				typ, n, raw = 4, 1, bo.AppendUint32(nil, v)
			case []uint32:
				typ, n = 5, uint32(len(v)/2)
				for _, x := range v {
					raw = bo.AppendUint32(raw, x)
				}
			}
			binary.Write(&dirs, bo, e.tag)
			binary.Write(&dirs, bo, typ)
			binary.Write(&dirs, bo, n)
			if len(raw) <= 4 {
				dirs.Write(append(raw, make([]byte, 4-len(raw))...))
			} else {
				binary.Write(&dirs, bo, uint32(data+extra.Len()))
				extra.Write(raw)
			}
		}
		dirs.Write([]byte{0, 0, 0, 0})
	}
	out := append([]byte("MM\x00\x2a"), bo.AppendUint32(nil, 8)...)
	return append(append(out, dirs.Bytes()...), extra.Bytes()...)
}

func write(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadPhoto(t *testing.T) {
	exif := richTIFF(
		[]ent{{tagMake, "Apple"}, {tagModel, "iPhone 16 Pro"}, {tagOrientation, uint16(6)}},
		[]ent{{tagDateTimeOriginal, "2025:06:05 18:03:30"}, {tagOffsetOriginal, "-07:00"}, {tagPixelX, uint32(4032)}, {tagPixelY, uint32(3024)}},
		[]ent{{gpsLatRef, "N"}, {gpsLat, []uint32{37, 1, 30, 1, 0, 1}}, {gpsLonRef, "W"}, {gpsLon, []uint32{122, 1, 15, 1, 36, 1}}})
	in, err := Read(write(t, "a.jpg", jpeg(exif)))
	if err != nil {
		t.Fatal(err)
	}
	want := Info{
		Taken: time.Date(2025, 6, 5, 18, 3, 30, 0, time.UTC), HasZone: true, ZoneMin: -420,
		HasGPS: true, Lat: 37.5, Lon: -122.26, Make: "Apple", Model: "iPhone 16 Pro",
		Width: 3024, Height: 4032, // turned a quarter: shown upright
	}
	if in != want {
		t.Errorf("got  %+v\nwant %+v", in, want)
	}

	// Without EXIF the size still comes from the picture itself.
	sof := append([]byte{0xFF, 0xD8, 0xFF, 0xC0, 0, 11, 8}, 0, 200, 1, 44, 1, 1, 0x11, 0)
	if in, _ := Read(write(t, "plain.jpg", sof)); in.Width != 300 || in.Height != 200 || !in.Taken.IsZero() {
		t.Errorf("plain JPEG: %+v", in)
	}
	p := png(nil)
	binary.BigEndian.PutUint32(p[16:], 640)
	binary.BigEndian.PutUint32(p[20:], 480)
	if in, _ := Read(write(t, "shot.png", p)); in.Width != 640 || in.Height != 480 {
		t.Errorf("PNG: %+v", in)
	}
	// Nonsense coordinates are not a place.
	bad := richTIFF(nil, nil, []ent{{gpsLat, []uint32{0, 1, 0, 1, 0, 1}}, {gpsLon, []uint32{0, 1, 0, 1, 0, 1}}})
	if in, _ := Read(write(t, "null.jpg", jpeg(bad))); in.HasGPS {
		t.Errorf("0,0 taken as a place: %+v", in)
	}
}

func be16(v uint16) []byte { return binary.BigEndian.AppendUint16(nil, v) }

// movie builds a QuickTime file. created is in seconds since 1904.
func movie(created uint32, keys map[string]string, udta map[string]string, turned bool) []byte {
	mvhd := bx("mvhd", be32(0), be32(created), be32(created), be32(600), be32(1500), make([]byte, 80))
	matrix := make([]byte, 36)
	if turned {
		binary.BigEndian.PutUint32(matrix[4:], 0x00010000)
	} else {
		binary.BigEndian.PutUint32(matrix[0:], 0x00010000)
	}
	tkhd := func(w, h uint32) []byte {
		return bx("tkhd", be32(0), make([]byte, 16), be32(1500), make([]byte, 16), matrix, be32(w<<16), be32(h<<16))
	}
	moov := [][]byte{mvhd, bx("trak", tkhd(0, 0)), bx("trak", tkhd(1920, 1080))}
	if keys != nil {
		var ks, items []byte
		i := uint32(0)
		for _, name := range []string{"com.apple.quicktime.creationdate", "com.apple.quicktime.location.ISO6709", "com.apple.quicktime.make", "com.apple.quicktime.model"} {
			v, ok := keys[name]
			if !ok {
				continue
			}
			i++
			ks = append(ks, append(append(be32(uint32(8+len(name))), "mdta"...), name...)...)
			item := bx("data", be32(1), be32(0), []byte(v))
			items = append(items, append(append(be32(uint32(8+len(item))), be32(i)...), item...)...)
		}
		moov = append(moov, bx("meta", bx("hdlr", make([]byte, 24)), bx("keys", be32(0), be32(i), ks), bx("ilst", items)))
	}
	if udta != nil {
		var u []byte
		for k, v := range udta {
			u = append(u, bx("\xa9"+k, be16(uint16(len(v))), be16(0x15c7), []byte(v))...)
		}
		moov = append(moov, bx("udta", u))
	}
	return bytes.Join([][]byte{bx("ftyp", []byte("qt  \x00\x00\x00\x00qt  ")), bx("mdat", make([]byte, 100)), bx("moov", moov...)}, nil)
}

func TestReadVideo(t *testing.T) {
	// 2023-07-04 22:23:11 UTC.
	created := uint32(time.Date(2023, 7, 4, 22, 23, 11, 0, time.UTC).Unix() + qtEpoch)
	in, err := Read(write(t, "a.MOV", movie(created, map[string]string{
		"com.apple.quicktime.creationdate":     "2023-07-04T15:23:11-0700",
		"com.apple.quicktime.location.ISO6709": "+37.7749-122.4194+010.000/",
		"com.apple.quicktime.make":             "Apple",
		"com.apple.quicktime.model":            "iPhone 14",
	}, nil, true)))
	if err != nil {
		t.Fatal(err)
	}
	want := Info{
		Taken: time.Date(2023, 7, 4, 15, 23, 11, 0, time.UTC), HasZone: true, ZoneMin: -420,
		HasGPS: true, Lat: 37.7749, Lon: -122.4194, Make: "Apple", Model: "iPhone 14",
		Width: 1080, Height: 1920, Duration: 2500 * time.Millisecond,
	}
	if in != want {
		t.Errorf("got  %+v\nwant %+v", in, want)
	}

	// Only the instant: shown on this computer's clock.
	in, _ = Read(write(t, "b.mp4", movie(created, nil, nil, false)))
	l := time.Date(2023, 7, 4, 22, 23, 11, 0, time.UTC).In(time.Local)
	if wantT := time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), l.Minute(), l.Second(), 0, time.UTC); !in.Taken.Equal(wantT) || in.HasZone || in.Width != 1920 || in.Height != 1080 {
		t.Errorf("instant only: %+v, want taken %v", in, wantT)
	}

	// The older form, and a clock that was never set.
	in, _ = Read(write(t, "c.mov", movie(0, nil, map[string]string{"day": "2019-03-02T08:00:00+0100", "xyz": "+48.1374+011.5755/", "mod": "Pixel 3"}, false)))
	if !in.Taken.Equal(time.Date(2019, 3, 2, 8, 0, 0, 0, time.UTC)) || in.ZoneMin != 60 || !in.HasGPS || in.Model != "Pixel 3" {
		t.Errorf("user data: %+v", in)
	}
	if in, err := Read(write(t, "d.mov", movie(0, nil, nil, false))); err != nil || !in.Taken.IsZero() || in.Duration == 0 {
		t.Errorf("unset clock: %+v, %v", in, err)
	}
	if in, err := Read(write(t, "junk.mov", []byte("not a movie at all"))); err != nil || in != (Info{}) {
		t.Errorf("junk: %+v, %v", in, err)
	}
}
