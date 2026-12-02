package search

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/places"
)

func TestBorrowPlaces(t *testing.T) {
	t0 := time.Date(2024, 5, 14, 10, 0, 0, 0, time.UTC)
	kyoto, osaka, tokyo := [2]float64{35.0116, 135.7681}, [2]float64{34.6937, 135.5023}, [2]float64{35.6762, 139.6503}
	phone := func(min int, at [2]float64) *Item {
		return &Item{Taken: t0.Add(time.Duration(min) * time.Minute), DateFrom: DateFromFile, PlaceFrom: PlaceFromFile,
			Meta: &Meta{HasGPS: true, Lat: at[0], Lon: at[1], Make: "Apple"}}
	}
	camera := func(min int) *Item {
		return &Item{Taken: t0.Add(time.Duration(min) * time.Minute), DateFrom: DateFromFile, Meta: &Meta{Make: "NIKON CORPORATION", Model: "NIKON D780"}}
	}
	items := []*Item{
		phone(0, kyoto), phone(100, kyoto), phone(400, osaka), phone(2000, tokyo),
		camera(8),    // minutes after a phone picture
		camera(60),   // an hour from either, but both of those were in Kyoto
		camera(250),  // between Kyoto and Osaka, hours from both: within reach of both, 40 km apart
		camera(1200), // half a day from anything
		camera(2010), // minutes after the one in Tokyo
		{Taken: t0.Add(5 * time.Minute), DateFrom: DateFromFile, Meta: &Meta{}},              // a screenshot: no camera
		{Taken: t0.Add(5 * time.Minute), DateFrom: DateFromName, Meta: &Meta{Make: "Canon"}}, // its time is only from its name
		{Taken: t0.Add(5 * time.Minute), DateFrom: DateFromFile, Meta: &Meta{Video: true}},   // a video says when; that will do
		{Taken: t0.Add(5 * time.Minute), DateFrom: DateFromFile},                             // nothing read from it yet
	}
	borrowPlaces(items)
	want := []struct {
		from string
		lat  float64
	}{4: {PlaceFromNearby, kyoto[0]}, 5: {PlaceFromNearby, kyoto[0]}, 6: {"", 0}, 7: {"", 0}, 8: {PlaceFromNearby, tokyo[0]},
		9: {"", 0}, 10: {"", 0}, 11: {PlaceFromNearby, kyoto[0]}, 12: {"", 0}}
	for i := 4; i < len(items); i++ {
		it := items[i]
		got := 0.0
		if it.Meta != nil && it.Meta.HasGPS {
			got = it.Meta.Lat
		}
		if it.PlaceFrom != want[i].from || got != want[i].lat {
			t.Errorf("item %d: from %q at %v, want %q at %v", i, it.PlaceFrom, got, want[i].from, want[i].lat)
		}
	}
	// The camera keeps what it said about itself.
	if items[4].Meta.Model != "NIKON D780" {
		t.Errorf("meta = %+v", items[4].Meta)
	}
	// Kyoto and Osaka are 43 km apart: too far for a picture hours from both.
	if km := places.Km(kyoto[0], kyoto[1], osaka[0], osaka[1]); km <= nearbyKm {
		t.Fatalf("the test's two cities are %v km apart", km)
	}
}

func TestResolveGuess(t *testing.T) {
	kyoto := Hint{Label: "Kyoto, Japan", Lat: 35.0116, Lon: 135.7681}
	beenInUtah := func(lat, lon float64) bool { return places.Km(lat, lon, 37.19, -112.99) < 80 }
	for name, c := range map[string]struct {
		raw   located
		hints []Hint
		been  func(lat, lon float64) bool
		found bool
		sure  bool
		hint  bool
		near  [2]float64
	}{
		"recognised":                     {raw: located{Town: "Kyoto", Country: "Japan", Landmark: "Kinkaku-ji", Confidence: "sure"}, found: true, sure: true, near: [2]float64{35.01, 135.77}},
		"recognised, and the day agrees": {raw: located{Town: "Kyoto", Country: "Japan", Landmark: "Kinkaku-ji", Confidence: "sure"}, hints: []Hint{kyoto}, found: true, sure: true, hint: true, near: [2]float64{35.01, 135.77}},
		"fits the day":                   {raw: located{Town: "Uji", Country: "Japan", Confidence: "likely"}, hints: []Hint{kyoto}, found: true, hint: true, near: [2]float64{34.88, 135.80}},
		"likely without a day":           {raw: located{Town: "Kyoto", Country: "Japan", Landmark: "a temple", Confidence: "likely"}},
		"likely, far from the day":       {raw: located{Town: "Tokyo", Country: "Japan", Confidence: "likely"}, hints: []Hint{kyoto}},
		"sure of nothing it can name":    {raw: located{Town: "Kyoto", Country: "Japan", Confidence: "sure"}},
		"unknown":                        {raw: located{Town: "Kyoto", Country: "Japan", Landmark: "Kinkaku-ji", Confidence: "unknown"}},
		"no town":                        {raw: located{Country: "Japan", Landmark: "Mount Fuji", Confidence: "sure"}},
		"not a town":                     {raw: located{Town: "Zzyzzyx Qq", Country: "Japan", Landmark: "a gate", Confidence: "sure"}},
		"the wrong country":              {raw: located{Town: "Kyoto", Country: "France", Landmark: "a gate", Confidence: "sure"}},
		// Many towns are called Springdale. The region settles it; without
		// one, the one the library has pictures around; else the largest.
		"the region names it":        {raw: located{Town: "Springdale", Region: "Utah", Country: "United States", Landmark: "Zion National Park", Confidence: "sure"}, found: true, sure: true, near: [2]float64{37.19, -112.99}},
		"where the library has been": {raw: located{Town: "Springdale", Country: "United States", Landmark: "Zion National Park", Confidence: "sure"}, been: beenInUtah, found: true, sure: true, near: [2]float64{37.19, -112.99}},
		"the largest":                {raw: located{Town: "Springdale", Country: "United States", Landmark: "a water tower", Confidence: "sure"}, found: true, sure: true, near: [2]float64{36.19, -94.13}},
	} {
		g := resolveGuess(c.raw, c.hints, c.been)
		if g.Found != c.found || g.Sure != c.sure || g.Hinted != c.hint {
			t.Errorf("%s: %+v", name, g)
		}
		if c.found && places.Km(g.Lat, g.Lon, c.near[0], c.near[1]) > 15 {
			t.Errorf("%s: at %v, %v", name, g.Lat, g.Lon)
		}
	}
	if g := resolveGuess(located{Town: "Springdale", Region: "Utah", Country: "United States", Landmark: "Zion", Confidence: "likely"}, nil, nil); g.Said != "Springdale, Utah, United States" || g.Confidence != "likely" || g.Why != "Zion" {
		t.Errorf("what it said is kept: %+v", g)
	}
}

func TestVisitsAndBelief(t *testing.T) {
	at := func(lat, lon float64) *Item {
		return &Item{PlaceFrom: PlaceFromFile, Meta: &Meta{HasGPS: true, Lat: lat, Lon: lon}}
	}
	items := []*Item{at(35.0116, 135.7681), at(35.02, 135.75), at(34.6937, 135.5023), // Kyoto twice, Osaka
		at(-16.80, 179.99), at(-16.81, -179.99), at(-16.79, 179.98), // either side of the date line
		at(48.8584, 2.2945), // Paris once
		{PlaceFrom: PlaceFromNearby, Meta: &Meta{HasGPS: true, Lat: 48.86, Lon: 2.30}}, {PlaceFrom: PlaceFromModel, Meta: &Meta{HasGPS: true, Lat: 48.85, Lon: 2.29}}} // guesses do not count
	v := visitsOf(items)
	if !v.been(35.0, 135.7, nil) || !v.been(-16.8, -179.995, nil) {
		t.Error("three pictures around a point: the library has been there")
	}
	if v.been(48.86, 2.3, nil) || v.been(40.7, -74.0, nil) {
		t.Error("one picture, or none, is not having been there")
	}
	// Asked about one of the three itself, two others are not enough.
	if v.been(35.0, 135.7, items[0].Meta) {
		t.Error("the picture asked about counted for itself")
	}
	sure := &PlaceGuess{Found: true, Sure: true, Lat: 35.0, Lon: 135.7}
	elsewhere := &PlaceGuess{Found: true, Sure: true, Lat: 41.0, Lon: 28.9}
	fits := &PlaceGuess{Found: true, Hinted: true, Lat: 41.0, Lon: 28.9}
	if !sure.believed(v, nil) || elsewhere.believed(v, nil) || !fits.believed(v, nil) || (&PlaceGuess{Sure: true, Hinted: true}).believed(v, nil) {
		t.Error("a guess is believed where the day's pictures were taken, or recognised where the library has been")
	}
}

// files returns the catalog's files by name.
func (e *env) files(t *testing.T, names ...string) map[string]catalog.File {
	t.Helper()
	out := map[string]catalog.File{}
	for _, n := range names {
		f, err := e.eng.Catalog.LiveFileByPath(context.Background(), "iphone", n)
		if err != nil {
			t.Fatal(err)
		}
		out[n] = f
	}
	return out
}

func TestGuessPlaces(t *testing.T) {
	e := newEnv(t)
	e.ix.Service = e.svc
	ctx := context.Background()
	names := []string{"phone1.png", "phone2.png", "phone3.png", "temple.png", "lunch.png", "wall.png"}
	e.put(t, "phone1.png", pngOf(red, 1))
	e.put(t, "phone2.png", pngOf(red, 2))
	e.put(t, "phone3.png", pngOf(green, 3))
	e.put(t, "temple.png", pngOf(red, 4))  // the model recognises it
	e.put(t, "lunch.png", pngOf(green, 5)) // shows nothing itself, but fits the day
	e.put(t, "wall.png", pngOf(blue, 6))   // a document, says the model: never asked about
	if n, err := e.ix.Pass(ctx); err != nil || n != 6 {
		t.Fatalf("Pass = %d, %v", n, err)
	}
	fs := e.files(t, names...)
	for _, n := range names[:3] {
		if err := e.idx.SetMeta(ctx, fs[n].SHA256, Meta{HasGPS: true, Lat: 35.0116, Lon: 135.7681}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := e.ix.GuessPlaces(ctx)
	if err != nil || n != 2 || e.fake.locates.Load() != 2 {
		t.Fatalf("GuessPlaces = %d, %v (%d questions)", n, err, e.fake.locates.Load())
	}
	// The pictures came from a phone today, so the question names the day's place.
	if q, _ := e.fake.lastLocate.Load().(string); !strings.Contains(q, "were taken in: Kyoto, Japan") {
		t.Errorf("the question does not name the day's place: %s", q)
	}
	lib, err := e.svc.Library(ctx)
	if err != nil {
		t.Fatal(err)
	}
	temple, lunch, wall := lib.BySHA(fs["temple.png"].SHA256), lib.BySHA(fs["lunch.png"].SHA256), lib.BySHA(fs["wall.png"].SHA256)
	if temple.PlaceFrom != PlaceFromModel || !temple.PlaceSure || temple.PlaceWhy != "Kinkaku-ji, the golden pavilion" || PlaceLabel(temple.Place) != "Kyoto, Japan" {
		t.Errorf("temple: %+v, %s", temple, PlaceLabel(temple.Place))
	}
	if lunch.PlaceFrom != PlaceFromModel || lunch.PlaceSure || lunch.PlaceWhy != "fits the other pictures of that day" || lunch.Place == nil {
		t.Errorf("lunch: %+v", lunch)
	}
	if wall.PlaceFrom != "" || wall.Place != nil || wall.PlaceIdea != nil {
		t.Errorf("wall: %+v", wall)
	}
	if nearby, model := lib.Guessed(); nearby != 0 || model != 2 || lib.Located() != 5 {
		t.Errorf("guessed %d nearby, %d by the model, %d located", nearby, model, lib.Located())
	}
	// A guessed place is found like any other.
	if res, err := e.svc.Search(ctx, "kyoto", Options{Plain: true}); err != nil || res.Plan.Area == nil || len(res.Hits) != 5 {
		t.Errorf("search by the guessed place: %d hits, %v", len(res.Hits), err)
	}
	// Each picture is asked about once.
	if n, err := e.ix.GuessPlaces(ctx); err != nil || n != 0 || e.fake.locates.Load() != 2 {
		t.Errorf("second GuessPlaces = %d, %v (%d questions)", n, err, e.fake.locates.Load())
	}
	// While the model is away the question waits.
	e.put(t, "gate.png", pngOf(red, 7))
	if n, err := e.ix.Pass(ctx); err != nil || n != 1 {
		t.Fatalf("Pass = %d, %v", n, err)
	}
	e.fake.down.Store(true)
	if n, err := e.ix.GuessPlaces(ctx); !errors.Is(err, ErrUnavailable) || n != 0 {
		t.Fatalf("GuessPlaces while down = %d, %v", n, err)
	}
	e.fake.down.Store(false)
	if n, err := e.ix.GuessPlaces(ctx); err != nil || n != 1 {
		t.Fatalf("GuessPlaces after recovery = %d, %v", n, err)
	}
	// Without the service (guessing turned off) nothing is asked.
	e.ix.Service = nil
	e.put(t, "door.png", pngOf(red, 8))
	e.ix.Pass(ctx)
	if n, err := e.ix.GuessPlaces(ctx); err != nil || n != 0 {
		t.Errorf("turned off: %d, %v", n, err)
	}
}

func TestAGuessNothingElseSupportsIsOnlyAnIdea(t *testing.T) {
	e := newEnv(t)
	e.ix.Service = e.svc
	ctx := context.Background()
	e.put(t, "temple.png", pngOf(red, 1))
	if n, err := e.ix.Pass(ctx); err != nil || n != 1 {
		t.Fatalf("Pass = %d, %v", n, err)
	}
	if n, err := e.ix.GuessPlaces(ctx); err != nil || n != 1 {
		t.Fatalf("GuessPlaces = %d, %v", n, err)
	}
	// No picture of the library was taken in Kyoto, so the question named no
	// place, and the model's "Kyoto" is not put on the map.
	if q, _ := e.fake.lastLocate.Load().(string); !strings.Contains(q, "Nothing else is known about it.") {
		t.Errorf("question: %s", q)
	}
	lib, _ := e.svc.Library(ctx)
	f := e.files(t, "temple.png")["temple.png"]
	it := lib.BySHA(f.SHA256)
	if it.Place != nil || it.PlaceFrom != "" || lib.Located() != 0 || it.PlaceIdea == nil || it.PlaceIdea.Label != "Kyoto, Japan" || it.PlaceIdea.Why == "" {
		t.Fatalf("item: %+v, idea %+v", it, it.PlaceIdea)
	}
	// Once the library has pictures from there, the same answer counts.
	for i, lon := range []float64{135.76, 135.77, 135.78} {
		name := "phone" + string(rune('1'+i)) + ".png"
		e.put(t, name, pngOf(blue, 10+i))
		pf := e.files(t, name)[name]
		if err := e.idx.SetMeta(ctx, pf.SHA256, Meta{HasGPS: true, Lat: 35.01, Lon: lon}); err != nil {
			t.Fatal(err)
		}
	}
	lib, _ = e.svc.Library(ctx)
	if it := lib.BySHA(f.SHA256); it.PlaceFrom != PlaceFromModel || it.PlaceIdea != nil || PlaceLabel(it.Place) != "Kyoto, Japan" {
		t.Errorf("after pictures from Kyoto arrived: %+v", it)
	}
}
