package api

import (
	"encoding/base64"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/LeoHChen/homebackup/internal/places"
	"github.com/LeoHChen/homebackup/internal/search"
	"github.com/LeoHChen/homebackup/internal/thumbs"
)

// MapTiles names a tile server for the map page's background. Without one
// the page draws the outlines built into the server and asks nobody.
type MapTiles struct {
	// URL is a template such as "https://tile.example.org/{z}/{x}/{y}.png".
	URL string `json:"url"`
	// Attribution is the credit the tile server asks to be shown.
	Attribution string `json:"attribution,omitempty"`
}

// PlaceJSON is where a picture was taken.
type PlaceJSON struct {
	// Label is the place in a few words: "Kyoto, Japan".
	Label string `json:"label"`
	// Town is empty far from any town; Region may be empty too.
	Town    string `json:"town,omitempty"`
	Region  string `json:"region,omitempty"`
	Country string `json:"country"`
	// CC is the country's two-letter code.
	CC string `json:"cc"`
	// Key names the most local group the picture is in, for
	// GET /places/photos.
	Key string `json:"key"`
}

func placeJSON(p *places.Place) *PlaceJSON {
	if p == nil {
		return nil
	}
	j := &PlaceJSON{Label: search.PlaceLabel(p), Town: p.Name, Region: p.Region, Country: p.Country, CC: p.CC, Key: p.CC}
	if k := p.RegionKey(); k != "" {
		j.Key = k
	}
	if p.Name != "" {
		j.Key = p.RegionKeyOrCountry() + "/" + places.Fold(p.Name)
	}
	return j
}

// PlaceGroupJSON is the pictures taken in one town, region, or country.
type PlaceGroupJSON struct {
	Key string `json:"key"`
	// Kind is "country", "region", or "town".
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Label   string `json:"label"`
	Region  string `json:"region,omitempty"`
	Country string `json:"country"`
	CC      string `json:"cc"`
	Count   int    `json:"count"`
	// Cover is the newest picture taken there, with its placeholder.
	Cover       string `json:"cover,omitempty"`
	Placeholder string `json:"ph,omitempty"`
	// Lat and Lon are the middle of a town.
	Lat *float64 `json:"lat,omitempty"`
	Lon *float64 `json:"lon,omitempty"`
	// First and Last are when the oldest and newest were taken.
	First string `json:"first,omitempty"`
	Last  string `json:"last,omitempty"`
}

func placeholderOf(it *search.Item) string {
	if it == nil || it.Meta == nil {
		return ""
	}
	if ph := search.Placeholder(it.Meta.Look); ph != nil {
		return base64.StdEncoding.EncodeToString(ph)
	}
	return ""
}

func placeGroupJSON(g *search.PlaceGroup) PlaceGroupJSON {
	j := PlaceGroupJSON{Key: g.Key, Kind: g.Kind, Name: g.Name, Label: g.Label(), Region: g.Region, Country: g.Country, CC: g.CC, Count: g.Count}
	if g.Kind != "town" {
		j.Region = ""
	} else {
		j.Lat, j.Lon = &g.Lat, &g.Lon
	}
	if g.Cover != nil {
		j.Cover, j.Placeholder = strconv.FormatInt(g.Cover.File.ID, 10), placeholderOf(g.Cover)
	}
	if !g.First.IsZero() {
		j.First, j.Last = g.First.Format(wallTime), g.Last.Format(wallTime)
	}
	return j
}

func timelineItem(it *search.Item) TimelineItemJSON {
	j := TimelineItemJSON{
		ID: strconv.FormatInt(it.File.ID, 10), Taken: it.Taken.Format(wallTime),
		Video: thumbs.Kind(it.File.Name()) == "video", Live: it.Live != nil, Stack: stackJSON(it.Stack),
		Placeholder: placeholderOf(it),
	}
	if j.Stack != nil {
		j.Stack.Cover = false
	}
	if it.Meta != nil {
		j.Duration = float64(it.Meta.Duration.Milliseconds()) / 1000
	}
	return j
}

func (s *Server) placeRoutes(mux *http.ServeMux) {
	h := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, s.auth(s.withPhotoIndex(fn))) }
	h("GET /api/v1/places", s.places)
	h("GET /api/v1/places/photos", s.placePhotos)
	h("GET /api/v1/map", s.mapClusters)
	mux.Handle("GET /api/v1/map/labels", s.auth(http.HandlerFunc(s.mapLabels)))
	mux.Handle("GET /api/v1/map/world", s.auth(http.HandlerFunc(s.mapWorld)))
}

// places serves GET /places: the countries, regions, and towns the
// pictures were taken in, each list starting with the one that has the
// most. limit bounds the towns (default 200).
func (s *Server) places(w http.ResponseWriter, r *http.Request) {
	lib, ok := s.library(w, r)
	if !ok {
		return
	}
	limit, _, ok := pageOf(w, r, 200, 2000)
	if !ok {
		return
	}
	list := func(gs []*search.PlaceGroup, n int) []PlaceGroupJSON {
		out := make([]PlaceGroupJSON, 0, min(len(gs), n))
		for _, g := range gs[:min(len(gs), n)] {
			out = append(out, placeGroupJSON(g))
		}
		return out
	}
	nearby, model := lib.Guessed()
	out := map[string]any{
		"pictures": len(lib.Items), "located": lib.Located(), "fromNearby": nearby, "fromModel": model,
		"countries": list(lib.Countries, len(lib.Countries)), "regions": list(lib.Regions, len(lib.Regions)),
		"towns": list(lib.Towns, limit), "townCount": len(lib.Towns),
	}
	if b, ok := lib.MapBounds(); ok {
		out["bounds"] = [4]float64{b.West, b.South, b.East, b.North}
	}
	if s.MapTiles != nil && s.MapTiles.URL != "" {
		out["tiles"] = s.MapTiles
	}
	writeJSON(w, http.StatusOK, out)
}

// pageOf reads limit and offset.
func pageOf(w http.ResponseWriter, r *http.Request, def, most int) (limit, offset int, ok bool) {
	limit = def
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be a positive number")
			return 0, 0, false
		}
		limit = min(n, most)
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "offset must not be negative")
			return 0, 0, false
		}
		offset = n
	}
	return limit, offset, true
}

// boxOf reads bbox=west,south,east,north in degrees. Without it the box is
// the whole world.
func boxOf(w http.ResponseWriter, r *http.Request) (search.Box, bool) {
	v := r.URL.Query().Get("bbox")
	if v == "" {
		return search.Box{West: -180, South: -90, East: 180, North: 90}, true
	}
	parts := strings.Split(v, ",")
	var n [4]float64
	bad := len(parts) != 4
	for i := 0; i < 4 && !bad; i++ {
		f, err := strconv.ParseFloat(strings.TrimSpace(parts[i]), 64)
		bad = err != nil || math.IsNaN(f) || math.IsInf(f, 0)
		n[i] = f
	}
	if bad || n[1] > n[3] || n[0] < -180 || n[0] > 180 || n[2] < -180 || n[2] > 180 {
		writeError(w, http.StatusBadRequest, "bad_request", "bbox must be west,south,east,north in degrees, with longitudes from -180 to 180")
		return search.Box{}, false
	}
	return search.Box{West: n[0], South: n[1], East: n[2], North: n[3]}, true
}

// placePhotos serves GET /places/photos?place=&cluster=&bbox=&limit=&offset=:
// the pictures taken in a place (a key from GET /places), in a cluster of
// the map (a key from GET /map), or inside a box of coordinates, newest
// first, as timeline tiles.
func (s *Server) placePhotos(w http.ResponseWriter, r *http.Request) {
	lib, ok := s.library(w, r)
	if !ok {
		return
	}
	limit, offset, ok := pageOf(w, r, 300, 1000)
	if !ok {
		return
	}
	var tiles []*search.Item
	out := map[string]any{}
	if key := r.URL.Query().Get("place"); key != "" {
		g := lib.Group(key)
		if g == nil {
			writeError(w, http.StatusNotFound, "not_found", "no pictures were taken in such a place")
			return
		}
		tiles = lib.In(g)
		out["place"] = placeGroupJSON(g)
	} else if key := r.URL.Query().Get("cluster"); key != "" {
		zoom, cells, ok := parseClusterKey(key)
		if !ok {
			writeError(w, http.StatusBadRequest, "bad_request", "cluster must be a key from GET /map")
			return
		}
		tiles = lib.InCells(zoom, cells)
	} else {
		box, ok := boxOf(w, r)
		if !ok {
			return
		}
		tiles = lib.InBox(box)
	}
	total := len(tiles)
	tiles = tiles[min(offset, total):]
	tiles = tiles[:min(limit, len(tiles))]
	items := make([]TimelineItemJSON, 0, len(tiles))
	for _, it := range tiles {
		items = append(items, timelineItem(it))
	}
	out["total"], out["offset"], out["items"] = total, offset, items
	writeJSON(w, http.StatusOK, out)
}

// ClusterJSON is the pictures taken around one spot of the map.
type ClusterJSON struct {
	Lat   float64 `json:"lat"`
	Lon   float64 `json:"lon"`
	Count int     `json:"count"`
	// Box is west, south, east, north of the pictures in the cluster.
	Box [4]float64 `json:"box"`
	// Key names the cluster for GET /places/photos?cluster=.
	Key string `json:"key"`
	// Cover is the newest picture, with its placeholder and place.
	Cover       string `json:"cover"`
	Placeholder string `json:"ph,omitempty"`
	Place       string `json:"place,omitempty"`
}

// mapClusters serves GET /map?zoom=&bbox=: the pictures inside a box,
// grouped for a map at that zoom (0 shows the world 256 points wide, each
// level doubles it), the largest group first.
func (s *Server) mapClusters(w http.ResponseWriter, r *http.Request) {
	lib, ok := s.library(w, r)
	if !ok {
		return
	}
	zoom := 2
	if v := r.URL.Query().Get("zoom"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 22 {
			writeError(w, http.StatusBadRequest, "bad_request", "zoom must be a number from 0 to 22")
			return
		}
		zoom = n
	}
	box, ok := boxOf(w, r)
	if !ok {
		return
	}
	cs := lib.Clusters(zoom, box)
	out := make([]ClusterJSON, 0, len(cs))
	total := 0
	for _, c := range cs {
		total += c.Count
		out = append(out, ClusterJSON{
			Lat: round5(c.Lat), Lon: round5(c.Lon), Count: c.Count,
			Box: [4]float64{c.Box.West, c.Box.South, c.Box.East, c.Box.North}, Key: clusterKey(c),
			Cover: strconv.FormatInt(c.Cover.File.ID, 10), Placeholder: placeholderOf(c.Cover), Place: search.PlaceLabel(c.Cover.Place),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"zoom": zoom, "total": total, "located": lib.Located(), "clusters": out})
}

func round5(v float64) float64 { return math.Round(v*1e5) / 1e5 }

// clusterKey writes a cluster's zoom and squares: "5:12.9,13.9".
func clusterKey(c search.Cluster) string {
	var b strings.Builder
	b.WriteString(strconv.Itoa(c.Zoom))
	for i, cell := range c.Cells {
		if i == 0 {
			b.WriteByte(':')
		} else {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(cell.X) + "." + strconv.Itoa(cell.Y))
	}
	return b.String()
}

func parseClusterKey(key string) (zoom int, cells []search.Cell, ok bool) {
	z, list, found := strings.Cut(key, ":")
	zoom, err := strconv.Atoi(z)
	if !found || err != nil || zoom < 0 || zoom > 22 {
		return 0, nil, false
	}
	for _, part := range strings.Split(list, ",") {
		xs, ys, found := strings.Cut(part, ".")
		x, err1 := strconv.Atoi(xs)
		y, err2 := strconv.Atoi(ys)
		if !found || err1 != nil || err2 != nil || len(cells) == 64 {
			return 0, nil, false
		}
		cells = append(cells, search.Cell{X: x, Y: y})
	}
	return zoom, cells, true
}

// mapLabels serves GET /map/labels?bbox=&limit=: the largest towns inside
// a box, for the map to write their names.
func (s *Server) mapLabels(w http.ResponseWriter, r *http.Request) {
	box, ok := boxOf(w, r)
	if !ok {
		return
	}
	limit, _, ok := pageOf(w, r, 30, 200)
	if !ok {
		return
	}
	type label struct {
		Name       string  `json:"name"`
		Lat        float64 `json:"lat"`
		Lon        float64 `json:"lon"`
		Population int     `json:"population"`
	}
	towns := places.InBox(box.West, box.South, box.East, box.North, limit)
	out := make([]label, 0, len(towns))
	for _, t := range towns {
		out = append(out, label{t.Name, t.Lat, t.Lon, t.Population})
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	writeJSON(w, http.StatusOK, map[string]any{"places": out})
}

// mapWorld serves GET /map/world: the outlines of countries, state
// borders, and lakes that the map page draws when no tile server is set.
func (s *Server) mapWorld(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Set("Cache-Control", "private, max-age=604800")
	_, _ = w.Write(places.WorldGz())
}
