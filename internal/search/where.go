package search

import (
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/LeoHChen/homebackup/internal/places"
)

// Where pictures were taken. A picture that records its coordinates gets a
// town, region, and country from the built-in list of the world's towns
// (package places); nothing is looked up anywhere. From that come the
// places of the Explore page, the map, the place line of the viewer, and
// searches such as "beach in Hawaii".

// placeCache remembers the place of coordinates already looked up: a
// library is rebuilt often, and most pictures are taken in few spots.
type placeCache struct{ m sync.Map }

type spot struct{ lat, lon int32 } // in thousandths of a degree, about 100 m

func (c *placeCache) of(m *Meta) *places.Place {
	if m == nil || !m.HasGPS {
		return nil
	}
	key := spot{int32(math.Round(m.Lat * 1000)), int32(math.Round(m.Lon * 1000))}
	if v, ok := c.m.Load(key); ok {
		return v.(*places.Place)
	}
	var p *places.Place
	if got, ok := places.Lookup(m.Lat, m.Lon); ok {
		p = &got
	}
	c.m.Store(key, p)
	return p
}

// PlaceGroup is the pictures taken in one town, region, or country.
type PlaceGroup struct {
	// Key names the group: "JP", "JP.40", or "JP.40/minato city".
	Key string
	// Kind is "country", "region", or "town".
	Kind string
	// Name is the group's own name; Region and Country say where a town or
	// region is.
	Name, Region, Country, CC string
	// Lat and Lon are the middle of a town.
	Lat, Lon float64
	// Count is how many pictures it has, and Cover the newest of them.
	Count int
	Cover *Item
	// First and Last are when the oldest and newest were taken.
	First, Last time.Time

	population int
}

// Label is the group's name with what it is part of: "Kyoto, Japan".
func (g *PlaceGroup) Label() string {
	switch {
	case g.Kind == "country" || g.Country == "":
		return g.Name
	case g.Kind == "town" && g.Region != "" && g.Region != g.Name && (g.CC == "US" || g.CC == "CA" || g.CC == "AU"):
		return g.Name + ", " + g.Region
	}
	return g.Name + ", " + g.Country
}

func townKey(p *places.Place) string { return p.RegionKeyOrCountry() + "/" + places.Fold(p.Name) }

// PlaceLabel names a picture's place for display: "Kyoto, Japan",
// "Yosemite Valley, California", or just the country far from any town.
func PlaceLabel(p *places.Place) string {
	if p == nil {
		return ""
	}
	g := PlaceGroup{Kind: "town", Name: p.Name, Region: p.Region, Country: p.Country, CC: p.CC}
	if p.Name == "" {
		g.Kind, g.Name = "region", p.Region
		if p.Region == "" {
			return p.Country
		}
	}
	return g.Label()
}

type geoPoint struct {
	x, y float64 // on a square map of the world (Web Mercator), 0 to 1
	it   *Item
}

func mercator(lat, lon float64) (x, y float64) {
	lat = math.Max(-85.0511, math.Min(85.0511, lat))
	s := math.Sin(lat * math.Pi / 180)
	return (lon + 180) / 360, 0.5 - math.Log((1+s)/(1-s))/(4*math.Pi)
}

// place sets every item's place and gathers the groups. Items are newest
// first.
func (l *Library) place(where func(*Meta) *places.Place) {
	l.groups = map[string]*PlaceGroup{}
	add := func(key, kind string, it *Item, fill func(g *PlaceGroup)) {
		g := l.groups[key]
		if g == nil {
			g = &PlaceGroup{Key: key, Kind: kind}
			fill(g)
			l.groups[key] = g
			switch kind {
			case "country":
				l.Countries = append(l.Countries, g)
			case "region":
				l.Regions = append(l.Regions, g)
			default:
				l.Towns = append(l.Towns, g)
			}
		}
		g.Count++
		if g.Cover == nil && it.Tile {
			g.Cover = it
		}
		if it.DateFrom != DateFromAdded {
			if g.Last.IsZero() {
				g.Last = it.Taken
			}
			g.First = it.Taken
		}
	}
	for _, it := range l.Items {
		if it.Meta == nil || !it.Meta.HasGPS {
			continue
		}
		switch it.PlaceFrom {
		case PlaceFromNearby:
			l.nearbyCount++
		case PlaceFromModel:
			l.modelCount++
		}
		if it.Tile {
			lat, lon := it.Meta.Lat, it.Meta.Lon
			if l.mapBounds == nil {
				l.mapBounds = &Box{lon, lat, lon, lat}
			} else {
				b := l.mapBounds
				b.West, b.East = math.Min(b.West, lon), math.Max(b.East, lon)
				b.South, b.North = math.Min(b.South, lat), math.Max(b.North, lat)
			}
		}
		x, y := mercator(it.Meta.Lat, it.Meta.Lon)
		l.located = append(l.located, geoPoint{x, y, it})
		p := where(it.Meta)
		if p == nil {
			continue
		}
		it.Place = p
		add(p.CC, "country", it, func(g *PlaceGroup) { g.Name, g.Country, g.CC = p.Country, p.Country, p.CC })
		if rk := p.RegionKey(); rk != "" {
			add(rk, "region", it, func(g *PlaceGroup) { g.Name, g.Region, g.Country, g.CC = p.Region, p.Region, p.Country, p.CC })
		}
		if p.Name != "" {
			add(townKey(p), "town", it, func(g *PlaceGroup) {
				g.Name, g.Region, g.Country, g.CC = p.Name, p.Region, p.Country, p.CC
				g.Lat, g.Lon, g.population = p.Lat, p.Lon, p.Population
			})
		}
	}
	for _, list := range [][]*PlaceGroup{l.Countries, l.Regions, l.Towns} {
		for _, g := range list {
			if g.Cover == nil { // every picture is behind a stack's cover
				for _, pt := range l.located {
					if pt.it.Tile && pt.it.Place != nil && (pt.it.Place.CC == g.Key || pt.it.Place.RegionKey() == g.Key || (g.Kind == "town" && townKey(pt.it.Place) == g.Key)) {
						g.Cover = pt.it
						break
					}
				}
			}
		}
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].Count != list[j].Count {
				return list[i].Count > list[j].Count
			}
			return list[i].Key < list[j].Key
		})
	}
}

// Located is how many pictures have a place, guessed ones included.
func (l *Library) Located() int { return len(l.located) }

// Guessed is how many of them have it from the pictures around them or
// from the model, rather than from the file.
func (l *Library) Guessed() (nearby, model int) {
	return l.nearbyCount, l.modelCount
}

// MapBounds covers exactly the located stack tiles the map can display.
func (l *Library) MapBounds() (Box, bool) {
	if l.mapBounds == nil {
		return Box{}, false
	}
	return *l.mapBounds, true
}

// Group returns the place group with the given key, or nil.
func (l *Library) Group(key string) *PlaceGroup { return l.groups[key] }

// Contains reports whether the coordinates resolved to a place in this group.
func (g *PlaceGroup) Contains(p *places.Place) bool {
	if g == nil || p == nil {
		return false
	}
	return (g.Kind == "country" && p.CC == g.Key) || (g.Kind == "region" && p.RegionKey() == g.Key) || (g.Kind == "town" && p.Name != "" && townKey(p) == g.Key)
}

// In returns the tiles of a place group, newest first.
func (l *Library) In(g *PlaceGroup) []*Item {
	var out []*Item
	for _, pt := range l.located {
		p := pt.it.Place
		if p == nil || !pt.it.Tile {
			continue
		}
		if g.Contains(p) {
			out = append(out, pt.it)
		}
	}
	return out
}

// Box is a part of the world between two meridians and two parallels.
// West may be greater than East when it spans the date line.
type Box struct{ West, South, East, North float64 }

func (b Box) holds(lat, lon float64) bool {
	if lat < b.South || lat > b.North {
		return false
	}
	if b.West <= b.East {
		return lon >= b.West && lon <= b.East
	}
	return lon >= b.West || lon <= b.East
}

// InBox returns the tiles taken inside a box, newest first.
func (l *Library) InBox(b Box) []*Item {
	var out []*Item
	for _, pt := range l.located {
		if pt.it.Tile && b.holds(pt.it.Meta.Lat, pt.it.Meta.Lon) {
			out = append(out, pt.it)
		}
	}
	return out
}

// Cluster is the pictures taken around one spot of the map.
type Cluster struct {
	// Lat and Lon are the middle of the pictures; Box holds them all.
	Lat, Lon float64
	Box      Box
	Count    int
	// Cover is the newest of them.
	Cover *Item
	// Zoom and Cells say which squares of the map's grid the cluster is
	// made of: with them Library.InCells lists exactly its pictures.
	Zoom  int
	Cells []Cell
}

// Cell is one square of the grid that pictures are clustered by.
type Cell struct{ X, Y int }

const (
	// clusterCells is how many squares of the grid fit across one map tile
	// (256 points wide) at any zoom: a square is 80 points wide.
	clusterCells = 3.2
	// clusterMerge is how near, in squares, the middles of two clusters
	// may be before the smaller joins the larger: two pictures either side
	// of a line of the grid would else be drawn on top of each other.
	clusterMerge = 0.75
)

func cellOf(pt geoPoint, zoom int) Cell {
	n := clusterCells * math.Pow(2, float64(zoom))
	return Cell{int(pt.x * n), int(pt.y * n)}
}

// Clusters groups the tiles taken inside a box for a map at the given zoom
// (0 shows the world 256 points wide; each level doubles it). Pictures
// that would be drawn on top of each other become one cluster. The largest
// comes first.
func (l *Library) Clusters(zoom int, b Box) []Cluster {
	zoom = max(0, min(22, zoom))
	n := clusterCells * math.Pow(2, float64(zoom))
	type sum struct {
		c                  Cluster
		latS, lonS, xS, yS float64
		gone               bool
	}
	cells := map[Cell]*sum{}
	var order []*sum
	for _, pt := range l.located {
		m := pt.it.Meta
		if !pt.it.Tile || !b.holds(m.Lat, m.Lon) {
			continue
		}
		k := cellOf(pt, zoom)
		s := cells[k]
		if s == nil {
			s = &sum{c: Cluster{Cover: pt.it, Box: Box{m.Lon, m.Lat, m.Lon, m.Lat}, Zoom: zoom, Cells: []Cell{k}}}
			cells[k] = s
			order = append(order, s)
		}
		s.c.Count++
		s.latS, s.lonS, s.xS, s.yS = s.latS+m.Lat, s.lonS+m.Lon, s.xS+pt.x, s.yS+pt.y
		s.c.Box.West, s.c.Box.East = math.Min(s.c.Box.West, m.Lon), math.Max(s.c.Box.East, m.Lon)
		s.c.Box.South, s.c.Box.North = math.Min(s.c.Box.South, m.Lat), math.Max(s.c.Box.North, m.Lat)
	}
	sort.SliceStable(order, func(i, j int) bool { return order[i].c.Count > order[j].c.Count })
	// The larger takes in the smaller ones whose middle is near its own.
	// Only the squares around it can hold such a one.
	var out []Cluster
	for _, s := range order {
		if s.gone {
			continue
		}
		x, y := s.xS/float64(s.c.Count), s.yS/float64(s.c.Count)
		home := s.c.Cells[0]
		for dx := -1; dx <= 1; dx++ {
			for dy := -1; dy <= 1; dy++ {
				o := cells[Cell{home.X + dx, home.Y + dy}]
				if o == nil || o == s || o.gone || len(o.c.Cells) != 1 {
					continue
				}
				ox, oy := o.xS/float64(o.c.Count), o.yS/float64(o.c.Count)
				if math.Hypot(ox-x, oy-y)*n > clusterMerge {
					continue
				}
				o.gone = true
				if o.c.Cover.Taken.After(s.c.Cover.Taken) {
					s.c.Cover = o.c.Cover
				}
				s.c.Count += o.c.Count
				s.c.Cells = append(s.c.Cells, o.c.Cells...)
				s.latS, s.lonS = s.latS+o.latS, s.lonS+o.lonS
				s.c.Box.West, s.c.Box.East = math.Min(s.c.Box.West, o.c.Box.West), math.Max(s.c.Box.East, o.c.Box.East)
				s.c.Box.South, s.c.Box.North = math.Min(s.c.Box.South, o.c.Box.South), math.Max(s.c.Box.North, o.c.Box.North)
			}
		}
		s.c.Lat, s.c.Lon = s.latS/float64(s.c.Count), s.lonS/float64(s.c.Count)
		out = append(out, s.c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out
}

// InCells returns the tiles in the given squares of the grid at a zoom,
// newest first: the pictures of a cluster.
func (l *Library) InCells(zoom int, cells []Cell) []*Item {
	want := map[Cell]bool{}
	for _, c := range cells {
		want[c] = true
	}
	var out []*Item
	for _, pt := range l.located {
		if pt.it.Tile && want[cellOf(pt, zoom)] {
			out = append(out, pt.it)
		}
	}
	return out
}

// ---------- searching by place ----------

// Area is the part of the world a search is limited to.
type Area struct {
	// Label is how to show it: "Kyoto, Japan".
	Label string
	// Kind is "country", "region", or "town".
	Kind string
	// Count is how many pictures of the library were taken there.
	Count int

	cc, region string  // a country's code, a region's key
	town       string  // a town's folded name
	lat, lon   float64 // and its middle
	km         float64 // how far from the middle still counts
	words      []string
}

// townReach is how far from a town's middle a picture may be taken and
// still be "in" it: 15 km for a small town, more for a city.
func townReach(population int) float64 {
	if population <= 1000 {
		return 15
	}
	return math.Min(40, 15+5*math.Log10(float64(population)/1000))
}

// holds reports whether a picture with the given facts was taken in the
// area. lower is its description in lower case: a picture that does not
// record where it was taken passes when its description names the place.
func (a *Area) holds(p *places.Place, m *Meta, lower string) bool {
	if m == nil || !m.HasGPS {
		for _, w := range a.words {
			if !containsWord(lower, w) {
				return false
			}
		}
		return len(a.words) > 0
	}
	switch a.Kind {
	case "country":
		return p != nil && p.CC == a.cc
	case "region":
		return p != nil && p.RegionKey() == a.region
	}
	if p != nil && p.Name != "" && places.Fold(p.Name) == a.town && p.RegionKeyOrCountry() == a.region {
		return true
	}
	return places.Km(m.Lat, m.Lon, a.lat, a.lon) <= a.km
}

// bigTown is the population from which a town's name is taken for a place
// without the request saying so ("tokyo", but not "hope" or "orange").
const bigTown = 100_000

// area finds the part of the world a name stands for: a country, a state
// or province, or a town. Of several with that name it is the one the
// library has the most pictures from. It returns nil when the name is no
// place, or the library has no pictures from there: then the name is
// better searched for as a word.
//
// plain is true when nothing but the name itself says a place is meant
// (the request is just "orange"): then only a place the library's pictures
// are labelled with, or a city, will do.
func (l *Library) area(name string, plain bool) *Area {
	key := places.Fold(name)
	if key == "" {
		return nil
	}
	var cands []*Area
	if cc, full, ok := places.Country(name); ok {
		a := &Area{Label: full, Kind: "country", cc: cc}
		if g := l.groups[cc]; g != nil {
			a.Count = g.Count
		}
		cands = append(cands, a)
	}
	for _, r := range places.Regions(name) {
		a := &Area{Label: r.Name, Kind: "region", cc: r.CC, region: r.Key}
		if g := l.groups[r.Key]; g != nil {
			a.Count, a.Label = g.Count, g.Label()
		}
		cands = append(cands, a)
	}
	for _, t := range places.Towns(name, 8) {
		tk := townKey(&t)
		g := l.groups[tk]
		if plain && g == nil && t.Population < bigTown {
			continue
		}
		a := &Area{Kind: "town", cc: t.CC, region: t.RegionKeyOrCountry(), town: key, lat: t.Lat, lon: t.Lon, km: townReach(t.Population)}
		a.Label = (&PlaceGroup{Kind: "town", Name: t.Name, Region: t.Region, Country: t.Country, CC: t.CC}).Label()
		for _, pt := range l.located {
			if a.holds(pt.it.Place, pt.it.Meta, "") {
				a.Count++
			}
		}
		cands = append(cands, a)
	}
	if len(cands) == 0 && !plain && len(key) >= 5 {
		// "in yosemite": the start of the name of the one town of the
		// library's that begins so.
		var only *PlaceGroup
		n := 0
		for _, g := range l.Towns {
			if strings.HasPrefix(places.Fold(g.Name), key+" ") {
				only, n = g, n+1
			}
		}
		if n == 1 {
			a := &Area{Kind: "town", Label: only.Label(), cc: only.CC, town: places.Fold(only.Name), lat: only.Lat, lon: only.Lon, km: townReach(only.population)}
			a.region = strings.SplitN(only.Key, "/", 2)[0]
			for _, pt := range l.located {
				if a.holds(pt.it.Place, pt.it.Meta, "") {
					a.Count++
				}
			}
			cands = append(cands, a)
		}
	}
	var best *Area
	for _, a := range cands { // countries, then regions, then towns by size: the first of equals wins
		if a.Kind == "region" {
			// "New York", "Kyoto": the city is meant when most of the
			// state's pictures are from it.
			city := false
			for _, t := range cands {
				city = city || (t.Kind == "town" && t.region == a.region && t.Count*10 >= a.Count*6)
			}
			if city {
				continue
			}
		}
		if a.Count > 0 && (best == nil || a.Count > best.Count) {
			best = a
		}
	}
	if best != nil {
		best.words = strings.Fields(key)
	}
	return best
}

// topPlaces lists the places the library has the most pictures from, for
// the model: countries first, then towns.
func (l *Library) topPlaces(n int) []string {
	var out []string
	for _, g := range l.Countries[:min(len(l.Countries), n/3)] {
		out = append(out, g.Name)
	}
	for _, g := range l.Towns[:min(len(l.Towns), n-len(out))] {
		out = append(out, g.Label())
	}
	return out
}
