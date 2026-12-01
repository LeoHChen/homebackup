// Package places says where on Earth a pair of coordinates is: the town,
// its region, and its country. It asks nobody: the list of the world's
// towns (from GeoNames) and the outlines for the map (from Natural Earth)
// are built into the program.
//
// The data is read on first use (about a fifth of a second, 30 MB).
package places

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

//go:embed places.tsv.gz
var placesGz []byte

//go:embed world.json.gz
var worldGz []byte

// WorldGz returns the outlines of the world's countries, state borders,
// and lakes as gzipped JSON, as the map page draws them (see gen/main.go).
func WorldGz() []byte { return worldGz }

// Place is a town or city.
type Place struct {
	// Name is the town, Region its state or province, Country the
	// country's name in English, and CC its two-letter code.
	Name, Region, Country, CC string
	Lat, Lon                  float64
	Population                int

	admin string // the region's code, unique within the country
}

// RegionKey names a place's region across countries ("US.CA"), or "".
func (p Place) RegionKey() string {
	if p.admin == "" || p.Region == "" {
		return ""
	}
	return p.CC + "." + p.admin
}

type town struct {
	name, plain  string
	lat, lon     float32
	pop          int32
	country, adm uint16
}

type gazetteer struct {
	towns     []town // ordered by cell
	cells     []int32
	countries []struct{ code, name string }
	regions   []struct{ key, name string } // key is "US.CA"

	nameOnce sync.Once
	byName   []int32 // towns ordered by folded name; a town with two spellings is there twice
	nameKeys []string
}

const (
	cellsPerDegree = 2
	cellCols       = 360 * cellsPerDegree
	cellRows       = 180 * cellsPerDegree
)

func cellOf(lat, lon float64) int {
	r := int((lat + 90) * cellsPerDegree)
	c := int((lon + 180) * cellsPerDegree)
	r, c = max(0, min(cellRows-1, r)), max(0, min(cellCols-1, c))
	return r*cellCols + c
}

var (
	loadOnce sync.Once
	gaz      *gazetteer
)

func load() *gazetteer {
	loadOnce.Do(func() {
		zr, err := gzip.NewReader(bytes.NewReader(placesGz))
		if err != nil {
			panic("places: built-in data: " + err.Error())
		}
		raw, err := io.ReadAll(zr)
		if err != nil {
			panic("places: built-in data: " + err.Error())
		}
		g := &gazetteer{}
		text := string(raw)
		section := 0
		countryIdx := map[string]uint16{}
		regionIdx := map[string]uint16{}
		g.regions = append(g.regions, struct{ key, name string }{}) // 0: none
		for len(text) > 0 {
			line := text
			if i := strings.IndexByte(text, '\n'); i >= 0 {
				line, text = text[:i], text[i+1:]
			} else {
				text = ""
			}
			if line == "" {
				section++
				continue
			}
			switch section {
			case 0:
				code, name, _ := strings.Cut(line, "\t")
				countryIdx[code] = uint16(len(g.countries))
				g.countries = append(g.countries, struct{ code, name string }{code, name})
			case 1:
				key, name, _ := strings.Cut(line, "\t")
				regionIdx[key] = uint16(len(g.regions))
				g.regions = append(g.regions, struct{ key, name string }{key, name})
			default:
				c := strings.Split(line, "\t")
				if len(c) != 7 {
					continue
				}
				lat, _ := strconv.ParseFloat(c[2], 32)
				lon, _ := strconv.ParseFloat(c[3], 32)
				pop, _ := strconv.Atoi(c[6])
				ci, ok := countryIdx[c[4]]
				if !ok {
					continue
				}
				g.towns = append(g.towns, town{
					name: c[0], plain: c[1], lat: float32(lat), lon: float32(lon), pop: int32(pop),
					country: ci, adm: regionIdx[c[4]+"."+c[5]],
				})
			}
		}
		sort.SliceStable(g.towns, func(i, j int) bool {
			return cellOf(float64(g.towns[i].lat), float64(g.towns[i].lon)) < cellOf(float64(g.towns[j].lat), float64(g.towns[j].lon))
		})
		g.cells = make([]int32, cellRows*cellCols+1)
		for i := range g.towns {
			g.cells[cellOf(float64(g.towns[i].lat), float64(g.towns[i].lon))+1]++
		}
		for i := 1; i < len(g.cells); i++ {
			g.cells[i] += g.cells[i-1]
		}
		gaz = g
	})
	return gaz
}

func (g *gazetteer) place(i int) Place {
	t := g.towns[i]
	p := Place{
		Name: t.name, Lat: round3(float64(t.lat)), Lon: round3(float64(t.lon)), Population: int(t.pop),
		Country: g.countries[t.country].name, CC: g.countries[t.country].code,
	}
	if t.adm != 0 {
		r := g.regions[t.adm]
		p.Region, p.admin = r.name, r.key[strings.IndexByte(r.key, '.')+1:]
	}
	return p
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// Km is the distance between two points on the ground.
func Km(lat1, lon1, lat2, lon2 float64) float64 {
	const rad = math.Pi / 180
	dLat, dLon := (lat2-lat1)*rad, (lon2-lon1)*rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * 6371 * math.Asin(math.Min(1, math.Sqrt(a)))
}

// near calls fn for every town within km of a point.
func (g *gazetteer) near(lat, lon, km float64, fn func(i int, d float64)) {
	dLat := km / 111
	dLon := 180.0
	if c := math.Cos(lat * math.Pi / 180); c > 0.01 {
		dLon = math.Min(180, km/(111*c))
	}
	r0 := max(0, int((lat-dLat+90)*cellsPerDegree))
	r1 := min(cellRows-1, int((lat+dLat+90)*cellsPerDegree))
	c0 := int(math.Floor((lon - dLon + 180) * cellsPerDegree))
	c1 := int(math.Floor((lon + dLon + 180) * cellsPerDegree))
	if c1-c0 >= cellCols {
		c0, c1 = 0, cellCols-1
	}
	for r := r0; r <= r1; r++ {
		for c := c0; c <= c1; c++ {
			cell := r*cellCols + ((c%cellCols)+cellCols)%cellCols // across the date line
			for i := g.cells[cell]; i < g.cells[cell+1]; i++ {
				t := &g.towns[i]
				if d := Km(lat, lon, float64(t.lat), float64(t.lon)); d <= km {
					fn(int(i), d)
				}
			}
		}
	}
}

// How a point gets its town. The nearest town is often a suburb nobody
// would name: a picture taken 5 km from the middle of a city of a million
// is "in" that city, although a village of 800 is 2 km away. So a town's
// distance is shortened by its pull, which grows with its size; the town
// with the least remaining distance wins.
const (
	// townKm is how far a point may be from a town and still be called by it.
	townKm = 40
	// landKm is how far it may be and still get the town's region and country.
	landKm = 150
	// pullKm is the pull per tenfold of population above a thousand.
	pullKm = 3.0
)

func pull(pop int32) float64 {
	if pop <= 1000 {
		return 0
	}
	return pullKm * math.Log10(float64(pop)/1000)
}

// RegionKeyOrCountry is RegionKey, or the country's code for a place whose
// region is not known.
func (p Place) RegionKeyOrCountry() string {
	if k := p.RegionKey(); k != "" {
		return k
	}
	return p.CC
}

// Lookup returns where a point is. Far from any town (a desert, a boat
// near the coast) the result has no Name, and farther still only a
// country; in the open ocean ok is false.
func Lookup(lat, lon float64) (p Place, ok bool) {
	if math.IsNaN(lat) || math.IsNaN(lon) || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return Place{}, false
	}
	g := load()
	best, bestScore := -1, math.Inf(1)
	g.near(lat, lon, townKm, func(i int, d float64) {
		if s := d - pull(g.towns[i].pop); s < bestScore {
			best, bestScore = i, s
		}
	})
	if best >= 0 {
		return g.place(best), true
	}
	g.near(lat, lon, landKm, func(i int, d float64) {
		if d < bestScore {
			best, bestScore = i, d
		}
	})
	if best < 0 {
		// Nobody lives near: the outlines of the map still say whose land it is.
		if code := countryAt(lat, lon); code != "" {
			for _, c := range g.countries {
				if c.code == code {
					return Place{Country: c.name, CC: c.code, Lat: lat, Lon: lon}, true
				}
			}
		}
		return Place{}, false
	}
	p = g.place(best)
	p.Name, p.Lat, p.Lon, p.Population = "", lat, lon, 0
	return p, true
}

type outline struct {
	code  string
	box   [4]float64 // west, south, east, north
	rings [][]float64
}

var (
	outlineOnce sync.Once
	outlines    []outline
)

// countryAt returns the code of the country whose outline holds a point.
func countryAt(lat, lon float64) string {
	outlineOnce.Do(func() {
		zr, err := gzip.NewReader(bytes.NewReader(worldGz))
		if err != nil {
			return
		}
		var w struct {
			Scale float64 `json:"scale"`
			Land  []struct {
				C string     `json:"c"`
				B [4]float64 `json:"b"`
				R [][]int    `json:"r"`
			} `json:"land"`
		}
		if json.NewDecoder(zr).Decode(&w) != nil || w.Scale == 0 {
			return
		}
		for _, l := range w.Land {
			if l.C == "" {
				continue
			}
			o := outline{code: l.C, box: l.B}
			for _, r := range l.R {
				ring := make([]float64, len(r))
				x, y := 0, 0
				for i := 0; i+1 < len(r); i += 2 {
					x, y = x+r[i], y+r[i+1]
					ring[i], ring[i+1] = float64(x)/w.Scale, float64(y)/w.Scale
				}
				o.rings = append(o.rings, ring)
			}
			outlines = append(outlines, o)
		}
	})
	for _, o := range outlines {
		if lon < o.box[0] || lon > o.box[2] || lat < o.box[1] || lat > o.box[3] {
			continue
		}
		inside := false
		for _, r := range o.rings {
			// A ray to the east crosses the outline an odd number of times
			// from inside. Holes and islands are rings of the same list.
			for i, j := 0, len(r)-2; i < len(r); j, i = i, i+2 {
				if (r[i+1] > lat) != (r[j+1] > lat) && lon < (r[j]-r[i])*(lat-r[i+1])/(r[j+1]-r[i+1])+r[i] {
					inside = !inside
				}
			}
		}
		if inside {
			return o.code
		}
	}
	return ""
}

// Fold writes a name in plain lower-case letters and digits, with single
// spaces, so that "São Paulo", "Sao Paulo" and "sao-paulo" compare equal.
func Fold(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		if f, ok := plainLetter[r]; ok {
			r = f
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		} else {
			space = true
		}
	}
	return b.String()
}

var plainLetter = func() map[rune]rune {
	m := map[rune]rune{}
	for plain, set := range map[rune]string{
		'a': "àáâãäåāăą", 'c': "çćčĉċ", 'd': "ďđ", 'e': "èéêëēĕėęě", 'g': "ĝğġģ", 'h': "ĥħ", 'i': "ìíîïĩīĭįı",
		'j': "ĵ", 'k': "ķ", 'l': "ĺļľŀł", 'n': "ñńņňŉ", 'o': "òóôõöøōŏő", 'r': "ŕŗř", 's': "śŝşšș", 't': "ţťŧț",
		'u': "ùúûüũūŭůűų", 'w': "ŵ", 'y': "ýÿŷ", 'z': "źżž",
	} {
		for _, r := range set {
			m[r] = plain
		}
	}
	return m
}()

func (g *gazetteer) names() {
	g.nameOnce.Do(func() {
		idx := make([]int32, 0, len(g.towns)+len(g.towns)/4)
		keys := make([]string, 0, cap(idx))
		for i := range g.towns {
			a := Fold(g.towns[i].name)
			idx, keys = append(idx, int32(i)), append(keys, a)
			if p := g.towns[i].plain; p != "" {
				if b := Fold(p); b != a {
					idx, keys = append(idx, int32(i)), append(keys, b)
				}
			}
		}
		order := make([]int, len(idx))
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(i, j int) bool { return keys[order[i]] < keys[order[j]] })
		g.byName, g.nameKeys = make([]int32, len(idx)), make([]string, len(idx))
		for i, o := range order {
			g.byName[i], g.nameKeys[i] = idx[o], keys[o]
		}
	})
}

// Towns returns the towns called name, the largest first, at most limit.
func Towns(name string, limit int) []Place {
	g := load()
	g.names()
	key := Fold(name)
	if key == "" {
		return nil
	}
	lo := sort.SearchStrings(g.nameKeys, key)
	var hits []int32
	seen := map[int32]bool{}
	for i := lo; i < len(g.nameKeys) && g.nameKeys[i] == key; i++ {
		if !seen[g.byName[i]] {
			seen[g.byName[i]] = true
			hits = append(hits, g.byName[i])
		}
	}
	sort.Slice(hits, func(i, j int) bool { return g.towns[hits[i]].pop > g.towns[hits[j]].pop })
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]Place, len(hits))
	for i, h := range hits {
		out[i] = g.place(int(h))
	}
	return out
}

// countryAliases are what people call some countries, folded.
var countryAliases = map[string]string{
	"usa": "US", "us": "US", "america": "US", "united states of america": "US", "the states": "US",
	"uk": "GB", "britain": "GB", "great britain": "GB",
	"korea": "KR", "russia": "RU", "czech republic": "CZ", "holland": "NL", "uae": "AE",
}

// Country returns the code and English name of the country called name
// (a name, a common short form, or a two-letter code in capitals).
func Country(name string) (cc, full string, ok bool) {
	g := load()
	key := Fold(name)
	code := countryAliases[key]
	if code == "" && len(name) == 2 && strings.ToUpper(name) == name {
		code = name
	}
	for _, c := range g.countries {
		if (code != "" && c.code == code) || (code == "" && Fold(c.name) == key) {
			return c.code, c.name, true
		}
	}
	return "", "", false
}

// Region is a state or province.
type Region struct {
	// Key is the country code and the region's code: "US.CA".
	Key, Name, CC string
}

// Regions returns the states and provinces called name.
func Regions(name string) []Region {
	g := load()
	key := Fold(name)
	if key == "" {
		return nil
	}
	var out []Region
	for _, r := range g.regions[1:] {
		if Fold(r.name) == key {
			out = append(out, Region{Key: r.key, Name: r.name, CC: r.key[:strings.IndexByte(r.key, '.')]})
		}
	}
	return out
}

// InBox returns the largest towns inside a box of coordinates, at most
// limit: the names a map shows. west may be greater than east when the box
// crosses the date line.
func InBox(west, south, east, north float64, limit int) []Place {
	g := load()
	if limit <= 0 {
		return nil
	}
	south, north = math.Max(-90, south), math.Min(90, north)
	if east-west >= 360 {
		west, east = -180, 180
	}
	// The limit-th largest so far is the bar a town must clear.
	type cand struct {
		i   int32
		pop int32
	}
	var top []cand
	bar := int32(-1)
	add := func(i int32) {
		t := &g.towns[i]
		if t.pop <= bar {
			return
		}
		lat, lon := float64(t.lat), float64(t.lon)
		if lat < south || lat > north {
			return
		}
		if west <= east && (lon < west || lon > east) || west > east && lon < west && lon > east {
			return
		}
		top = append(top, cand{i, t.pop})
		if len(top) >= 4*limit {
			sort.Slice(top, func(a, b int) bool { return top[a].pop > top[b].pop })
			top = top[:limit]
			bar = top[limit-1].pop
		}
	}
	r0 := max(0, int((south+90)*cellsPerDegree))
	r1 := min(cellRows-1, int((north+90)*cellsPerDegree))
	span := func(w, e float64) {
		c0 := max(0, int((w+180)*cellsPerDegree))
		c1 := min(cellCols-1, int((e+180)*cellsPerDegree))
		for r := r0; r <= r1; r++ {
			for i := g.cells[r*cellCols+c0]; i < g.cells[r*cellCols+c1+1]; i++ {
				add(i)
			}
		}
	}
	if west <= east {
		span(west, east)
	} else {
		span(west, 180)
		span(-180, east)
	}
	sort.Slice(top, func(a, b int) bool { return top[a].pop > top[b].pop })
	if len(top) > limit {
		top = top[:limit]
	}
	out := make([]Place, len(top))
	for i, c := range top {
		out[i] = g.place(int(c.i))
	}
	return out
}
