//go:build ignore

// Gen builds the two data files the places package embeds:
//
//	places.tsv.gz  towns and cities of the world, from GeoNames
//	world.json.gz  outlines of countries, state borders, and lakes, from
//	               Natural Earth, for the offline map
//
// Download the inputs into one folder and run it from internal/places:
//
//	https://download.geonames.org/export/dump/cities500.zip (unzipped)
//	https://download.geonames.org/export/dump/admin1CodesASCII.txt
//	https://download.geonames.org/export/dump/countryInfo.txt
//	https://naciscdn.org/naturalearth/50m/cultural/ne_50m_admin_0_countries.zip
//	https://naciscdn.org/naturalearth/50m/cultural/ne_50m_admin_1_states_provinces_lines.zip
//	https://naciscdn.org/naturalearth/50m/physical/ne_50m_lakes.zip
//
//	go run gen/main.go <folder>
package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: go run gen/main.go <folder with the downloads>")
	}
	dir := os.Args[1]
	writeGz("places.tsv.gz", places(dir))
	writeGz("world.json.gz", world(dir))
}

func writeGz(name string, b []byte) {
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	zw.Write(b)
	zw.Close()
	if err := os.WriteFile(name, buf.Bytes(), 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s: %d bytes (%d before compression)\n", name, buf.Len(), len(b))
}

func lines(path string, fn func(cols []string)) {
	f, err := os.Open(path)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		if l := sc.Text(); l != "" && l[0] != '#' {
			fn(strings.Split(l, "\t"))
		}
	}
	if err := sc.Err(); err != nil {
		log.Fatal(err)
	}
}

// places writes three sections, each ended by an empty line:
//
//	country code, name
//	country code "." region code, name
//	name, plain-letter name (empty when the same), lat, lon, country code, region code, population
func places(dir string) []byte {
	var out bytes.Buffer
	lines(filepath.Join(dir, "countryInfo.txt"), func(c []string) {
		fmt.Fprintf(&out, "%s\t%s\n", c[0], c[4])
	})
	out.WriteByte('\n')
	lines(filepath.Join(dir, "admin1CodesASCII.txt"), func(c []string) {
		fmt.Fprintf(&out, "%s\t%s\n", c[0], c[1])
	})
	out.WriteByte('\n')
	type row struct {
		key  string
		line string
	}
	var rows []row
	lines(filepath.Join(dir, "cities500.txt"), func(c []string) {
		switch c[7] {
		case "PPLX", "PPLH", "PPLQ", "PPLW", "PPLCH":
			return // parts of towns, and places that are no more
		}
		lat, _ := strconv.ParseFloat(c[4], 64)
		lon, _ := strconv.ParseFloat(c[5], 64)
		plain := c[2]
		if plain == c[1] {
			plain = ""
		}
		rows = append(rows, row{
			key:  c[8] + "\t" + c[10] + "\t" + c[1],
			line: fmt.Sprintf("%s\t%s\t%.3f\t%.3f\t%s\t%s\t%s\n", c[1], plain, lat, lon, c[8], c[10], c[14]),
		})
	})
	sort.Slice(rows, func(i, j int) bool { return rows[i].key < rows[j].key })
	for _, r := range rows {
		out.WriteString(r.line)
	}
	fmt.Printf("%d places\n", len(rows))
	return out.Bytes()
}

// ---------- the map ----------

type shape struct {
	parts [][][2]float64
	attr  map[string]string
}

// readShapes reads the polygons or lines of a zipped shapefile with the
// attributes of each.
func readShapes(zipPath string) []shape {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		log.Fatal(err)
	}
	defer zr.Close()
	read := func(ext string) []byte {
		for _, f := range zr.File {
			if strings.HasSuffix(strings.ToLower(f.Name), ext) {
				rc, _ := f.Open()
				defer rc.Close()
				b, err := io.ReadAll(rc)
				if err != nil {
					log.Fatal(err)
				}
				return b
			}
		}
		log.Fatalf("%s: no %s", zipPath, ext)
		return nil
	}
	shp, dbf := read(".shp"), read(".dbf")

	// Attributes: a header of field descriptions, then fixed-width records.
	n := int(binary.LittleEndian.Uint32(dbf[4:]))
	headLen := int(binary.LittleEndian.Uint16(dbf[8:]))
	recLen := int(binary.LittleEndian.Uint16(dbf[10:]))
	type field struct {
		name string
		size int
	}
	var fields []field
	for p := 32; p+32 <= headLen && dbf[p] != 0x0d; p += 32 {
		fields = append(fields, field{strings.TrimRight(string(dbf[p:p+11]), "\x00"), int(dbf[p+16])})
	}
	attrs := make([]map[string]string, n)
	for i := 0; i < n; i++ {
		rec := dbf[headLen+i*recLen : headLen+(i+1)*recLen]
		a, p := map[string]string{}, 1
		for _, f := range fields {
			a[f.name] = strings.Trim(string(rec[p:p+f.size]), " \x00")
			p += f.size
		}
		attrs[i] = a
	}

	var out []shape
	for p, i := 100, 0; p+8 <= len(shp); i++ {
		size := int(binary.BigEndian.Uint32(shp[p+4:])) * 2
		rec := shp[p+8 : p+8+size]
		p += 8 + size
		s := shape{attr: attrs[i]}
		if t := binary.LittleEndian.Uint32(rec); t == 3 || t == 5 {
			nParts := int(binary.LittleEndian.Uint32(rec[36:]))
			nPoints := int(binary.LittleEndian.Uint32(rec[40:]))
			starts := make([]int, nParts+1)
			for k := 0; k < nParts; k++ {
				starts[k] = int(binary.LittleEndian.Uint32(rec[44+4*k:]))
			}
			starts[nParts] = nPoints
			pts := rec[44+4*nParts:]
			for k := 0; k < nParts; k++ {
				var part [][2]float64
				for j := starts[k]; j < starts[k+1]; j++ {
					x := math.Float64frombits(binary.LittleEndian.Uint64(pts[16*j:]))
					y := math.Float64frombits(binary.LittleEndian.Uint64(pts[16*j+8:]))
					part = append(part, [2]float64{x, y})
				}
				s.parts = append(s.parts, part)
			}
		}
		out = append(out, s)
	}
	return out
}

// scale is how many steps a degree has in the map file.
const scale = 100

// pack turns a line into whole steps, each point given as the difference
// from the one before, and drops points that fall on the one before. A
// closed line that encloses next to nothing is dropped.
func pack(part [][2]float64, closed bool) []int {
	var out []int
	px, py := 0, 0
	n := 0
	for i, p := range part {
		x, y := int(math.Round(p[0]*scale)), int(math.Round(p[1]*scale))
		if i > 0 && x == px && y == py {
			continue
		}
		out = append(out, x-px, y-py)
		px, py = x, y
		n++
	}
	if (closed && n < 4) || n < 2 {
		return nil
	}
	return out
}

func world(dir string) []byte {
	type land struct {
		Name  string     `json:"n"`
		Code  string     `json:"c"`
		Label [2]float64 `json:"l"`
		// Zoom is the least zoom at which the name is worth writing.
		Zoom  float64    `json:"z"`
		Box   [4]float64 `json:"b"`
		Rings [][]int    `json:"r"`
	}
	var doc struct {
		Scale int     `json:"scale"`
		Land  []land  `json:"land"`
		Lines [][]int `json:"lines"`
		Lakes [][]int `json:"lakes"`
	}
	doc.Scale = scale
	round := func(v float64) float64 { return math.Round(v*100) / 100 }
	points := 0
	for _, s := range readShapes(filepath.Join(dir, "ne_50m_admin_0_countries.zip")) {
		code := s.attr["ISO_A2_EH"]
		if len(code) != 2 {
			code = ""
		}
		l := land{Name: s.attr["NAME"], Code: code, Box: [4]float64{180, 90, -180, -90}}
		lx, _ := strconv.ParseFloat(s.attr["LABEL_X"], 64)
		ly, _ := strconv.ParseFloat(s.attr["LABEL_Y"], 64)
		l.Label = [2]float64{round(lx), round(ly)}
		l.Zoom, _ = strconv.ParseFloat(s.attr["MIN_LABEL"], 64)
		for _, part := range s.parts {
			r := pack(part, true)
			if r == nil {
				continue
			}
			for _, p := range part {
				l.Box[0], l.Box[1] = math.Min(l.Box[0], p[0]), math.Min(l.Box[1], p[1])
				l.Box[2], l.Box[3] = math.Max(l.Box[2], p[0]), math.Max(l.Box[3], p[1])
			}
			l.Rings = append(l.Rings, r)
			points += len(r) / 2
		}
		for i := range l.Box {
			l.Box[i] = round(l.Box[i])
		}
		if len(l.Rings) > 0 {
			doc.Land = append(doc.Land, l)
		}
	}
	for _, s := range readShapes(filepath.Join(dir, "ne_50m_admin_1_states_provinces_lines.zip")) {
		for _, part := range s.parts {
			if r := pack(part, false); r != nil {
				doc.Lines = append(doc.Lines, r)
				points += len(r) / 2
			}
		}
	}
	for _, s := range readShapes(filepath.Join(dir, "ne_50m_lakes.zip")) {
		for _, part := range s.parts {
			if r := pack(part, true); r != nil {
				doc.Lakes = append(doc.Lakes, r)
				points += len(r) / 2
			}
		}
	}
	fmt.Printf("%d countries, %d border lines, %d lakes, %d points\n", len(doc.Land), len(doc.Lines), len(doc.Lakes), points)
	b, err := json.Marshal(doc)
	if err != nil {
		log.Fatal(err)
	}
	return b
}
