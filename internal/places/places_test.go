package places

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"testing"
)

func TestLookup(t *testing.T) {
	for _, c := range []struct {
		name               string
		lat, lon           float64
		town, region, land string
	}{
		{"the middle of a capital", 48.8584, 2.2945, "Paris", "Île-de-France", "France"},
		{"a ward of a huge city is a town of its own in the data", 35.6586, 139.7454, "Minato City", "Tokyo", "Japan"},
		{"the middle of a city in the United States", 39.7392, -104.9903, "Denver", "Colorado", "United States"},
		{"south of the equator, east of Greenwich", -33.8568, 151.2153, "Sydney", "New South Wales", "Australia"},
		{"a valley in a national park", 37.7456, -119.5936, "Yosemite Valley", "California", "United States"},
		{"across the date line", -16.80, 179.99, "", "", "Fiji"},
	} {
		p, ok := Lookup(c.lat, c.lon)
		if !ok || (c.town != "" && p.Name != c.town) || (c.region != "" && p.Region != c.region) || p.Country != c.land {
			t.Errorf("%s: Lookup(%v, %v) = %+v, %v; want %s, %s, %s", c.name, c.lat, c.lon, p, ok, c.town, c.region, c.land)
		}
	}
	// Far from any town the outline of the map still gives the country; in
	// mid-ocean there is nothing.
	if p, ok := Lookup(-24.5, 127); !ok || p.Name != "" || p.Region != "" || p.CC != "AU" || p.Country != "Australia" {
		t.Errorf("a desert: %+v, %v", p, ok)
	}
	if p, ok := Lookup(-48.87, -123.39); ok { // the point farthest from land
		t.Errorf("mid-ocean: %+v", p)
	}
	if pull(500) != 0 || pull(1_000_000) <= pull(10_000) || pull(1_000_000) > 10 {
		t.Errorf("pull: %v, %v, %v", pull(500), pull(10_000), pull(1_000_000))
	}
	if _, ok := Lookup(91, 0); ok {
		t.Error("coordinates off the globe have no place")
	}
	if p, _ := Lookup(37.7456, -119.5936); p.RegionKey() != "US.CA" || p.CC != "US" {
		t.Errorf("RegionKey = %q, CC = %q", p.RegionKey(), p.CC)
	}
}

func TestNames(t *testing.T) {
	if got := Towns("são paulo", 3); len(got) == 0 || got[0].CC != "BR" || got[0].Population < 1_000_000 {
		t.Errorf("Towns(são paulo) = %+v", got)
	}
	if got := Towns("Springfield", 3); len(got) != 3 || got[0].Population < got[2].Population {
		t.Errorf("Towns(Springfield) = %+v", got)
	}
	// With or without the marks, and by the plain spelling the data gives.
	for _, n := range []string{"Zürich", "zurich", "Zuerich"} {
		if got := Towns(n, 1); len(got) != 1 || got[0].CC != "CH" {
			t.Errorf("Towns(%s) = %+v", n, got)
		}
	}
	if got := Towns("no such town anywhere", 5); len(got) != 0 {
		t.Errorf("unknown town: %+v", got)
	}
	for name, want := range map[string]string{"Japan": "JP", "usa": "US", "United States": "US", "UK": "GB", "FR": "FR"} {
		if cc, _, ok := Country(name); !ok || cc != want {
			t.Errorf("Country(%s) = %s, %v", name, cc, ok)
		}
	}
	if _, _, ok := Country("Paris"); ok {
		t.Error("Paris is not a country")
	}
	if rs := Regions("california"); len(rs) != 1 || rs[0].Key != "US.CA" || rs[0].CC != "US" {
		t.Errorf("Regions(california) = %+v", rs)
	}
	if Fold("  São-Paulo, BR ") != "sao paulo br" {
		t.Errorf("Fold = %q", Fold("  São-Paulo, BR "))
	}
}

func TestInBox(t *testing.T) {
	got := InBox(-10, 35, 30, 60, 5) // western Europe
	if len(got) != 5 {
		t.Fatalf("InBox = %+v", got)
	}
	names := map[string]bool{}
	for i, p := range got {
		names[p.Name] = true
		if i > 0 && p.Population > got[i-1].Population {
			t.Errorf("not largest first: %+v", got)
		}
	}
	if !names["London"] || !names["Berlin"] {
		t.Errorf("InBox = %+v", got)
	}
	// A box across the date line.
	if got := InBox(170, -50, -170, -30, 3); len(got) == 0 || got[0].Country != "New Zealand" {
		t.Errorf("across the date line: %+v", got)
	}
	if got := InBox(0, 0, 1, 1, 0); got != nil {
		t.Errorf("limit 0: %+v", got)
	}
}

func TestWorld(t *testing.T) {
	zr, err := gzip.NewReader(bytes.NewReader(WorldGz()))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(zr)
	var w struct {
		Scale int
		Land  []struct {
			N string
			C string
			R [][]int
		}
		Lines, Lakes [][]int
	}
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	if w.Scale != 100 || len(w.Land) < 200 || len(w.Lines) == 0 || len(w.Lakes) == 0 {
		t.Fatalf("world: scale %d, %d countries, %d lines, %d lakes", w.Scale, len(w.Land), len(w.Lines), len(w.Lakes))
	}
	for _, l := range w.Land {
		if l.N == "Japan" && (l.C != "JP" || len(l.R) < 3) {
			t.Errorf("Japan: %s, %d rings", l.C, len(l.R))
		}
	}
}
