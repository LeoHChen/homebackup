package search

import (
	"fmt"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/places"
)

// placedLibrary is a library with pictures in Kyoto (3, one of them behind
// a stack's cover), Denver in Colorado (2), the Australian desert (1),
// and one that does not say where it was taken.
func placedLibrary() (*Library, *snapshot) {
	t0 := time.Date(2024, 5, 14, 10, 0, 0, 0, time.UTC)
	var files []catalog.File
	snap := &snapshot{metas: map[string]*Meta{}, bySHA: map[string]*doc{}}
	add := func(sha string, day int, lat, lon float64) {
		files = append(files, catalog.File{ID: int64(len(files) + 1), Source: "files", Path: fmt.Sprintf("Photos/%s.jpg", sha), SHA256: sha})
		snap.metas[sha] = &Meta{Taken: t0.AddDate(0, 0, day), HasGPS: lat != 0 || lon != 0, Lat: lat, Lon: lon}
	}
	add("kyoto1", 1, 35.0116, 135.7681)
	add("kyoto2", 2, 35.0394, 135.7292) // the golden pavilion, 5 km from the middle
	add("kyoto3", 3, 35.0116, 135.7682)
	add("denver1", 10, 39.7392, -104.9903)
	add("denver2", 11, 39.7420, -104.9850)
	add("desert", 20, -24.5, 127)
	add("nowhere", 30, 0, 0)
	snap.bySHA["kyoto1"] = &doc{sha: "kyoto1", stack: &StackRef{ID: "st", Count: 2}}
	snap.bySHA["kyoto3"] = &doc{sha: "kyoto3", stack: &StackRef{ID: "st", Count: 2, Cover: true}}
	return buildLibrary(files, map[string]string{"files": "drive"}, snap, nil, (&placeCache{}).of), snap
}

func TestPlacesOfTheLibrary(t *testing.T) {
	lib, _ := placedLibrary()
	if lib.Located() != 6 {
		t.Fatalf("Located = %d", lib.Located())
	}
	if p := lib.BySHA("kyoto2").Place; p == nil || p.Name != "Kyoto" || p.Country != "Japan" || PlaceLabel(p) != "Kyoto, Japan" {
		t.Errorf("kyoto2: %+v", p)
	}
	if p := lib.BySHA("denver1").Place; PlaceLabel(p) != "Denver, Colorado" {
		t.Errorf("denver1: %q", PlaceLabel(p))
	}
	if p := lib.BySHA("desert").Place; p == nil || p.Name != "" || PlaceLabel(p) != "Australia" {
		t.Errorf("desert: %+v", p)
	}
	if lib.BySHA("nowhere").Place != nil || PlaceLabel(nil) != "" {
		t.Error("a picture without coordinates has no place")
	}
	// Groups: the place with the most pictures first; the cover is the newest tile.
	if len(lib.Countries) != 3 || lib.Countries[0].Name != "Japan" || lib.Countries[0].Count != 3 || lib.Countries[1].CC != "US" {
		t.Fatalf("countries: %+v", lib.Countries)
	}
	if len(lib.Towns) != 2 || lib.Towns[0].Label() != "Kyoto, Japan" || lib.Towns[0].Cover.File.SHA256 != "kyoto3" {
		t.Fatalf("towns: %+v", lib.Towns[0])
	}
	kyoto := lib.Towns[0]
	if !kyoto.Last.Equal(lib.BySHA("kyoto3").Taken) || !kyoto.First.Equal(lib.BySHA("kyoto1").Taken) {
		t.Errorf("first and last: %v, %v", kyoto.First, kyoto.Last)
	}
	if lib.Group(kyoto.Key) != kyoto || lib.Group("nope") != nil {
		t.Error("Group does not find the town by its key")
	}
	// In lists tiles only: kyoto1 is behind the cover of its stack.
	if in := lib.In(kyoto); len(in) != 2 || in[0].File.SHA256 != "kyoto3" || in[1].File.SHA256 != "kyoto2" {
		t.Errorf("In(kyoto) = %v", in)
	}
	var co *PlaceGroup
	for _, g := range lib.Regions {
		if g.Key == "US.CO" {
			co = g
		}
	}
	if co == nil || co.Label() != "Colorado, United States" || len(lib.In(co)) != 2 || len(lib.In(lib.Group("AU"))) != 1 {
		t.Errorf("Colorado: %+v", co)
	}

	// The map: at a low zoom Kyoto is one cluster, close up the pavilion is its own.
	japan := Box{West: 129, South: 30, East: 146, North: 46}
	cs := lib.Clusters(3, japan)
	if len(cs) != 1 || cs[0].Count != 2 || cs[0].Cover.File.SHA256 != "kyoto3" || cs[0].Box.West != 135.7292 || cs[0].Box.North != 35.0394 {
		t.Fatalf("zoom 3: %+v", cs)
	}
	if cs := lib.Clusters(14, japan); len(cs) != 2 {
		t.Errorf("zoom 14: %+v", cs)
	}
	if cs := lib.Clusters(1, Box{West: -180, South: -90, East: 180, North: 90}); len(cs) != 3 || cs[0].Count != 2 {
		t.Errorf("the world: %+v", cs)
	}
	// A box across the date line holds Japan and Colorado, not Australia's west.
	if in := lib.InBox(Box{West: 130, South: 20, East: -100, North: 50}); len(in) != 4 {
		t.Errorf("across the date line: %d", len(in))
	}
}

func TestArea(t *testing.T) {
	lib, _ := placedLibrary()
	for name, want := range map[string]string{
		"Japan": "Japan", "japan": "Japan", "kyoto": "Kyoto, Japan", "Colorado": "Colorado, United States",
		"denver": "Denver, Colorado", "USA": "United States", "Australia": "Australia",
	} {
		if a := lib.area(name, false); a == nil || a.Label != want {
			t.Errorf("area(%s) = %+v, want %s", name, a, want)
		}
	}
	// No pictures from there, or no place at all: the name is a word to look for.
	for _, name := range []string{"France", "Paris", "Texas", "birthday", ""} {
		if a := lib.area(name, false); a != nil {
			t.Errorf("area(%s) = %+v", name, a)
		}
	}
	a := lib.area("Kyoto", true)
	if a == nil || a.Count != 3 || a.Kind != "town" {
		t.Fatalf("Kyoto: %+v", a)
	}
	// With coordinates the distance decides; without, the description must name the place.
	osaka := &Meta{HasGPS: true, Lat: 34.6937, Lon: 135.5023}
	if p, _ := places.Lookup(osaka.Lat, osaka.Lon); a.holds(&p, osaka, "a street in kyoto") {
		t.Error("Osaka is not in Kyoto, whatever the caption says")
	}
	if !a.holds(nil, &Meta{}, "a temple in kyoto at dusk") || a.holds(nil, &Meta{}, "a temple at dusk") || a.holds(nil, nil, "") {
		t.Error("a picture without coordinates passes by its description only")
	}
	// A town a little outside counts for the city it belongs to.
	city := lib.area("Denver", false)
	suburb := &Meta{HasGPS: true, Lat: 39.7047, Lon: -105.0814}
	if p, _ := places.Lookup(suburb.Lat, suburb.Lon); p.Name != "Lakewood" || !city.holds(&p, suburb, "") {
		t.Errorf("Lakewood (%s) is within reach of Denver", p.Name)
	}
	if townReach(500) != 15 || townReach(1_000_000) != 30 || townReach(1e12) != 40 {
		t.Errorf("townReach: %v %v %v", townReach(500), townReach(1_000_000), townReach(1e12))
	}
}

func TestQuickPlanPlaces(t *testing.T) {
	lib, snap := placedLibrary()
	snap.docs = []doc{{sha: "x", labels: Labels{Tags: []string{"Orange", "temple"}}}}
	where := (&Service{}).atlas(lib, snap)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for q, want := range map[string]struct {
		place   string
		queries string
	}{
		"temples in kyoto":           {"Kyoto, Japan", "temples"},
		"kyoto":                      {"Kyoto, Japan", ""},
		"videos from japan in 2024":  {"Japan", ""},
		"food in denver last year":   {"Denver, Colorado", "food"},
		"cherry blossoms near Kyoto": {"Kyoto, Japan", "cherry blossoms"},
		"a letter from paris":        {"", "a letter from paris"}, // no pictures from there
		"sunset in the park":         {"", "sunset in the park"},
		"latest":                     {"", ""},
	} {
		p := quickPlan(q, now, nil, where)
		got := ""
		if p.Area != nil {
			got = p.Area.Label
		}
		text := ""
		if len(p.Queries) > 0 {
			text = p.Queries[0]
		}
		if got != want.place || text != want.queries {
			t.Errorf("%q: place %q, queries %q; want %q, %q", q, got, text, want.place, want.queries)
		}
	}
	// A word that is a tag of the library's is not a place by itself.
	lib2, _ := placedLibrary()
	lib2.groups["US.CA/orange"] = &PlaceGroup{Key: "US.CA/orange", Kind: "town", Name: "Orange", Count: 5}
	lib2.located = append(lib2.located, geoPoint{it: &Item{Meta: &Meta{HasGPS: true, Lat: 33.7879, Lon: -117.8531}}})
	where = (&Service{}).atlas(lib2, snap)
	if p := quickPlan("orange", now, nil, where); p.Area != nil {
		t.Errorf("orange alone: %+v", p.Area)
	}
	if p := quickPlan("lunch in orange", now, nil, where); p.Area == nil || p.Area.Label != "Orange, California" {
		t.Errorf("in orange: %+v", p.Area)
	}

	// The model names a place: one the library has pictures from limits the
	// search, any other is a word to look for.
	facts := LibraryFacts{Now: now, where: where}
	p, err := parsePlan(`{"queries":["a meal on a table","Kyoto"],"from":"","to":"","media":"any","camera":"","place":"Kyoto","sort":"relevance","ask":"","options":[]}`, facts)
	if err != nil || p.Area == nil || p.Area.Label != "Kyoto, Japan" || len(p.Queries) != 1 || p.Queries[0] != "a meal on a table" {
		t.Errorf("a known place: %+v, %v", p, err)
	}
	p, _ = parsePlan(`{"queries":["a meal on a table"],"from":"","to":"","media":"any","camera":"","place":"Lisbon","sort":"relevance","ask":"","options":[]}`, facts)
	if p.Area != nil || len(p.Queries) != 1 || p.Queries[0] != "a meal on a table in Lisbon" {
		t.Errorf("a place without pictures: %+v", p)
	}
	p, _ = parsePlan(`{"queries":[],"from":"","to":"","media":"any","camera":"","place":"Lisbon","sort":"newest","ask":"","options":[]}`, facts)
	if p.Area != nil || len(p.Queries) != 1 || p.Queries[0] != "Lisbon" {
		t.Errorf("only a place without pictures: %+v", p)
	}
	// The model repeats the place in what to look for, or names it with its state.
	p, _ = parsePlan(`{"queries":["food in Kyoto","street scene of Kyoto, Japan","Kyoto"],"from":"","to":"","media":"any","camera":"","place":"Kyoto, Japan","sort":"relevance","ask":"","options":[]}`, facts)
	if p.Area == nil || len(p.Queries) != 2 || p.Queries[0] != "food" || p.Queries[1] != "street scene Japan" || !p.Filtered() {
		t.Errorf("the place repeated: %+v", p)
	}
	// The start of a town's name, after a word that announces a place.
	lib3, _ := placedLibrary()
	if a := lib3.area("san", false); a != nil {
		t.Errorf("too short a start: %+v", a)
	}
	lib3.Towns = append(lib3.Towns, &PlaceGroup{Key: "US.CA/yosemite valley", Kind: "town", Name: "Yosemite Valley", Region: "California", Country: "United States", CC: "US", Lat: 37.741, Lon: -119.578})
	lib3.located = append(lib3.located, geoPoint{it: &Item{Meta: &Meta{HasGPS: true, Lat: 37.7456, Lon: -119.5936}}})
	if a := lib3.area("yosemite", false); a == nil || a.Label != "Yosemite Valley, California" || a.Count != 1 {
		t.Errorf("in yosemite: %+v", a)
	}
	if a := lib3.area("yosemite", true); a != nil {
		t.Errorf("yosemite alone is a word to look for: %+v", a)
	}
}

func TestWithoutPlace(t *testing.T) {
	a := &Area{words: []string{"new", "york"}}
	got := withoutPlace([]string{"food in New York", "New York", "a restaurant meal near new york at night", "photos taken in New York", "skyline"}, a, "")
	want := []string{"food", "a restaurant meal at night", "skyline"}
	if len(got) != len(want) {
		t.Fatalf("withoutPlace = %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: %q, want %q", i, got[i], want[i])
		}
	}
}
