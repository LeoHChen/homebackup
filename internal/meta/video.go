package meta

import (
	"encoding/binary"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Videos: QuickTime (.mov) and MP4 keep their facts in the "moov" box.
//
//   - moov/mvhd has the creation time (a UTC instant) and the duration;
//   - moov/trak/tkhd has the picture size of each track;
//   - moov/meta (Apple) has named values: the creation date with its zone,
//     the place, and the camera;
//   - moov/udta has the same in an older form ("©day", "©xyz").
//
// The moov box of a long video is large (it indexes every frame), so only
// the small boxes inside it are read.

// qtEpoch is 1904-01-01, where QuickTime counts seconds from.
const qtEpoch = 2082844800

// smallBox bounds the boxes that are read whole.
const smallBox = 64 << 10

func videoInfo(r io.ReaderAt, size int64) (Info, error) {
	var in Info
	top, err := boxes(r, 0, size)
	if err != nil {
		return in, err
	}
	moov, ok := find(top, "moov")
	if !ok {
		return in, ErrNoDate
	}
	kids, err := boxes(r, moov.start, moov.end)
	if err != nil {
		return in, err
	}
	var instant time.Time // from mvhd: exact, but without a zone
	for _, k := range kids {
		switch k.typ {
		case "mvhd":
			instant, in.Duration = mvhd(r, k)
		case "trak":
			tk, _ := boxes(r, k.start, k.end)
			if h, ok := find(tk, "tkhd"); ok {
				if w, ht := tkhd(r, h); w*ht > in.Width*in.Height {
					in.Width, in.Height = w, ht
				}
			}
		case "meta":
			appleMeta(r, k, &in)
		case "udta":
			userData(r, k, &in)
		}
	}
	if in.Taken.IsZero() && !instant.IsZero() {
		// Only the instant is known. Show it as the time on this computer's
		// clock, which is right for videos taken at home.
		l := instant.In(time.Local)
		in.Taken = time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), l.Minute(), l.Second(), 0, time.UTC)
	}
	return in, nil
}

func mvhd(r io.ReaderAt, b box) (created time.Time, dur time.Duration) {
	p, err := readAt(r, b.start, min(b.end-b.start, 32))
	if err != nil || len(p) < 20 {
		return
	}
	var secs, scale, units uint64
	if p[0] == 1 {
		if len(p) < 32 {
			return
		}
		secs, scale, units = binary.BigEndian.Uint64(p[4:]), uint64(binary.BigEndian.Uint32(p[20:])), binary.BigEndian.Uint64(p[24:])
	} else {
		secs, scale, units = uint64(binary.BigEndian.Uint32(p[4:])), uint64(binary.BigEndian.Uint32(p[12:])), uint64(binary.BigEndian.Uint32(p[16:]))
	}
	// A clock that was never set gives 1904; nothing recorded video before 1990.
	if t := time.Unix(int64(secs)-qtEpoch, 0).UTC(); t.Year() >= 1990 {
		created = t
	}
	if scale > 0 && units > 0 && units/scale < 1<<24 {
		dur = time.Duration(float64(units) / float64(scale) * float64(time.Second))
	}
	return
}

// tkhd returns the displayed size of a track (0, 0 for sound).
func tkhd(r io.ReaderAt, b box) (w, h int) {
	p, err := readAt(r, b.start, min(b.end-b.start, 96))
	if err != nil || len(p) < 84 {
		return 0, 0
	}
	matrix := 40
	if p[0] == 1 {
		matrix = 52
	}
	if len(p) < matrix+44 {
		return 0, 0
	}
	w = int(binary.BigEndian.Uint32(p[matrix+36:]) >> 16)
	h = int(binary.BigEndian.Uint32(p[matrix+40:]) >> 16)
	// The matrix turns the picture: a == 0 and b != 0 is a quarter turn
	// (a phone held upright).
	if a, bb := binary.BigEndian.Uint32(p[matrix:]), binary.BigEndian.Uint32(p[matrix+4:]); a == 0 && bb != 0 {
		w, h = h, w
	}
	return w, h
}

// appleMeta reads moov/meta: "keys" names the values and "ilst" holds them
// by position.
func appleMeta(r io.ReaderAt, b box, in *Info) {
	start := b.start
	// In MP4 this box begins with a version; in QuickTime it does not.
	if p, err := readAt(r, b.start, min(b.end-b.start, 12)); err != nil || len(p) < 12 {
		return
	} else if string(p[4:8]) != "hdlr" && string(p[8:12]) == "hdlr" {
		start += 4
	}
	kids, _ := boxes(r, start, b.end)
	kb, ok1 := find(kids, "keys")
	lb, ok2 := find(kids, "ilst")
	if !ok1 || !ok2 || kb.end-kb.start > smallBox {
		return
	}
	kp, err := readAt(r, kb.start, kb.end-kb.start)
	if err != nil || len(kp) < 8 {
		return
	}
	var names []string
	for p := 8; p+8 <= len(kp); {
		n := int(binary.BigEndian.Uint32(kp[p:]))
		if n < 8 || p+n > len(kp) {
			break
		}
		names = append(names, string(kp[p+8:p+n]))
		p += n
	}
	items, _ := boxes(r, lb.start, lb.end)
	for _, it := range items {
		idx := int(binary.BigEndian.Uint32([]byte(it.typ)))
		if idx < 1 || idx > len(names) || it.end-it.start > smallBox {
			continue
		}
		vals, _ := boxes(r, it.start, it.end)
		d, ok := find(vals, "data")
		if !ok || d.end-d.start < 8 {
			continue
		}
		v, err := readAt(r, d.start+8, d.end-d.start-8) // past the type and locale
		if err != nil {
			continue
		}
		applyNamed(names[idx-1], string(v), in)
	}
}

func applyNamed(name, v string, in *Info) {
	v = strings.TrimSpace(strings.TrimRight(v, "\x00"))
	switch name {
	case "com.apple.quicktime.creationdate":
		zonedDate(v, in)
	case "com.apple.quicktime.location.ISO6709":
		iso6709(v, in)
	case "com.apple.quicktime.make":
		in.Make = v
	case "com.apple.quicktime.model":
		in.Model = v
	}
}

// userData reads moov/udta, where older cameras and Android phones keep the
// date and place. A value is a 2-byte length, a 2-byte language, and text.
func userData(r io.ReaderAt, b box, in *Info) {
	kids, _ := boxes(r, b.start, b.end)
	for _, k := range kids {
		if len(k.typ) != 4 || k.typ[0] != 0xA9 || k.end-k.start > smallBox || k.end-k.start < 4 {
			continue
		}
		p, err := readAt(r, k.start, k.end-k.start)
		if err != nil {
			continue
		}
		v := strings.TrimSpace(strings.TrimRight(string(p[4:]), "\x00"))
		switch k.typ[1:] {
		case "day":
			if in.Taken.IsZero() {
				zonedDate(v, in)
			}
		case "xyz":
			if !in.HasGPS {
				iso6709(v, in)
			}
		case "mak":
			if in.Make == "" {
				in.Make = v
			}
		case "mod":
			if in.Model == "" {
				in.Model = v
			}
		}
	}
}

// zonedDate reads a date with its zone, such as "2023-07-04T15:23:11-0700".
func zonedDate(v string, in *Info) {
	for _, layout := range []string{"2006-01-02T15:04:05-0700", "2006-01-02T15:04:05-07:00", "2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05.000-0700"} {
		t, err := time.Parse(layout, v)
		if err != nil || t.Year() < 1990 {
			continue
		}
		_, off := t.Zone()
		in.Taken = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
		in.ZoneMin, in.HasZone = off/60, true
		return
	}
}

var iso6709RE = regexp.MustCompile(`^([+-]\d+(?:\.\d+)?)([+-]\d+(?:\.\d+)?)`)

// iso6709 reads a place such as "+37.7749-122.4194+010.000/".
func iso6709(v string, in *Info) {
	m := iso6709RE.FindStringSubmatch(v)
	if m == nil {
		return
	}
	lat, err1 := strconv.ParseFloat(m[1], 64)
	lon, err2 := strconv.ParseFloat(m[2], 64)
	if err1 != nil || err2 != nil || lat < -90 || lat > 90 || lon < -180 || lon > 180 || (lat == 0 && lon == 0) {
		return
	}
	in.Lat, in.Lon, in.HasGPS = lat, lon, true
}
