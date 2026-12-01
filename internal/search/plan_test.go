package search

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

func d(y int, m time.Month, dd int) time.Time { return time.Date(y, m, dd, 0, 0, 0, 0, time.UTC) }

func TestQuickPlan(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC) // a Tuesday
	cams := camerasOf(map[string]*Meta{
		"a": {Make: "Apple", Model: "iPhone 16 Pro Max"}, "b": {Make: "Apple", Model: "iPhone 15 Pro"},
		"c": {Make: "NIKON CORPORATION", Model: "NIKON D780"}, "d": {Make: "Arashi Vision", Model: "Insta360 GO"},
	})
	for _, tc := range []struct {
		q    string
		want Plan
		when string
	}{
		{"yosemite", Plan{Queries: []string{"yosemite"}}, ""},
		{"2024", Plan{From: d(2024, 1, 1), To: d(2025, 1, 1), year: "2024"}, "2024"},
		{"yosemite 2025", Plan{Queries: []string{"yosemite"}, From: d(2025, 1, 1), To: d(2026, 1, 1), year: "2025"}, "2025"},
		{"beach in june 2025", Plan{Queries: []string{"beach"}, From: d(2025, 6, 1), To: d(2025, 7, 1)}, "June 2025"},
		{"last summer", Plan{From: d(2026, 6, 1), To: d(2026, 9, 1)}, "Jun to Aug 2026"},
		{"snow last winter", Plan{Queries: []string{"snow"}, From: d(2025, 12, 1), To: d(2026, 3, 1)}, "Dec 2025 to Feb 2026"},
		{"this winter", Plan{From: d(2026, 12, 1), To: d(2027, 3, 1)}, "Dec 2026 to Feb 2027"},
		{"summer 2023 hiking", Plan{Queries: []string{"hiking"}, From: d(2023, 6, 1), To: d(2023, 9, 1)}, "Jun to Aug 2023"},
		{"christmas tree in december", Plan{Queries: []string{"christmas tree"}, Months: []time.Month{12}}, "December, any year"},
		{"last month", Plan{From: d(2026, 11, 1), To: d(2026, 12, 1)}, "November 2026"},
		{"this year", Plan{From: d(2026, 1, 1), To: d(2027, 1, 1)}, "2026"},
		{"last week", Plan{From: d(2026, 11, 23), To: d(2026, 11, 30)}, "Nov 23 to Nov 29, 2026"},
		{"yesterday", Plan{From: d(2026, 11, 30), To: d(2026, 12, 1)}, "Nov 30, 2026"},
		{"dog 2 years ago", Plan{Queries: []string{"dog"}, From: d(2024, 1, 1), To: d(2025, 1, 1)}, "2024"},
		{"latest videos", Plan{Media: "video", Sort: "newest"}, ""},
		{"oldest screenshots", Plan{Media: "screenshot", Sort: "oldest"}, ""},
		{"sunset taken with my iphone 16", Plan{Queries: []string{"sunset"}, Camera: "iphone 16"}, ""},
		{"insta360 videos", Plan{Media: "video", Camera: "insta360"}, ""},
		// Words that only look like dates or cameras.
		{"apple pie", Plan{Queries: []string{"apple pie"}}, ""},
		{"may flowers", Plan{Queries: []string{"may flowers"}}, ""},
		{"spring rolls", Plan{Queries: []string{"spring rolls"}}, ""},
		{"room 2046", Plan{Queries: []string{"room 2046"}}, ""},
		{"the", Plan{Queries: []string{"the"}}, ""},
	} {
		got := quickPlan(tc.q, now, cams, nil)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q:\n got  %+v\n want %+v", tc.q, got, tc.want)
		}
		if w := got.When(); w != tc.when {
			t.Errorf("%q: When = %q, want %q", tc.q, w, tc.when)
		}
	}
}

func TestParsePlan(t *testing.T) {
	facts := LibraryFacts{Now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), cameraTokens: camerasOf(map[string]*Meta{"a": {Make: "Apple", Model: "iPhone 16 Pro"}})}
	p, err := parsePlan("```json\n"+`{"queries":["a dog on a beach","", "photo taken with Apple iPhone 16 Pro"],"from":"2025-06-01","to":"2025-08-31","media":"video","camera":"Apple iPhone 16 Pro","sort":"oldest","ask":"Which dog?","options":["the brown dog"," "]}`+"\n```", facts)
	want := Plan{Queries: []string{"a dog on a beach"}, From: d(2025, 6, 1), To: d(2025, 9, 1), Media: "video", Camera: "apple iphone 16 pro", Sort: "oldest", Ask: "Which dog?", Options: []string{"the brown dog"}, Smart: true}
	if err != nil || !reflect.DeepEqual(p, want) {
		t.Errorf("got %+v, %v\nwant %+v", p, err, want)
	}
	// What the library does not have, or cannot be, is dropped.
	p, err = parsePlan(`{"queries":[],"from":"2025-09-01","to":"2025-01-01","media":"hologram","camera":"Leica M11","sort":"random","ask":"","options":["x"]}`, facts)
	if err != nil || !reflect.DeepEqual(p, Plan{Smart: true}) {
		t.Errorf("got %+v, %v", p, err)
	}
	// A phrase that only repeats the request's frame is not something to look for.
	if p, _ := parsePlan(`{"queries":["first photos taken with Apple camera","a red bicycle"],"camera":"Apple iPhone 16 Pro","sort":"oldest"}`, facts); !reflect.DeepEqual(p.Queries, []string{"a red bicycle"}) {
		t.Errorf("queries = %q", p.Queries)
	}
	// "Until today" is no limit.
	if p, _ := parsePlan(`{"queries":["dog"],"from":"","to":"2026-12-01"}`, facts); !p.To.IsZero() {
		t.Errorf("to today kept: %+v", p)
	}
	if _, err := parsePlan("I cannot help with that", facts); err == nil {
		t.Error("no error for a reply that is not JSON")
	}
}

func TestCameraName(t *testing.T) {
	for _, tc := range [][3]string{
		{"Apple", "iPhone 16 Pro", "Apple iPhone 16 Pro"}, {"Canon", "Canon EOS R5", "Canon EOS R5"},
		{"NIKON CORPORATION", "NIKON D780", "NIKON D780"}, {"", "Pixel 3", "Pixel 3"}, {"Apple", "", "Apple"}, {"", "", ""},
	} {
		if got := CameraName(tc[0], tc[1]); got != tc[2] {
			t.Errorf("CameraName(%q, %q) = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
}

// A request in a sentence is read by the model: several phrasings, a time,
// an order, and sometimes a question back.
func TestSearchFollowsThePlan(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.put(t, "IMG_1.png", pngOf(green, 0))
	e.put(t, "IMG_2.png", pngOf(green, 1))
	e.put(t, "IMG_3.png", pngOf(green, 2))
	e.put(t, "IMG_4.png", pngOf(red, 0))
	if _, err := e.ix.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	// Three dogs: July 2026, August 2026, and the summer before.
	for name, at := range map[string]time.Time{
		"IMG_1.png": time.Date(2026, 7, 4, 10, 0, 0, 0, time.UTC), "IMG_2.png": time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC),
		"IMG_3.png": time.Date(2025, 7, 4, 10, 0, 0, 0, time.UTC), "IMG_4.png": time.Date(2026, 7, 5, 10, 0, 0, 0, time.UTC),
	} {
		f, err := e.eng.Catalog.LiveFileByPath(ctx, "iphone", name)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.idx.SetMeta(ctx, f.SHA256, Meta{Taken: at}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	names := func(res Result) string {
		var out []string
		for _, h := range res.Hits {
			out = append(out, h.Taken.Format("2006-01"))
		}
		return strings.Join(out, " ")
	}

	res, err := e.svc.Search(ctx, "the newest pictures of my dog from last summer", Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Plan.Smart || len(res.Plan.Queries) != 2 || res.Plan.When() != "Jun to Aug 2026" || names(res) != "2026-08 2026-07" {
		t.Errorf("plan %+v, hits %q", res.Plan, names(res))
	}
	// The order can be set whatever the request says.
	if res, _ := e.svc.Search(ctx, "the newest pictures of my dog from last summer", Options{Now: now, Sort: "oldest"}); names(res) != "2026-07 2026-08" {
		t.Errorf("oldest first: %q", names(res))
	}
	// Plain: the rules answer at once, and say that the model could do more.
	plans := e.fake.plans.Load()
	res, _ = e.svc.Search(ctx, "the newest pictures of my dog from last summer", Options{Now: now, Plain: true})
	if res.Plan.Smart || !res.CanThink || e.fake.plans.Load() != plans || res.Plan.When() != "Jun to Aug 2026" || res.Plan.Sort != "newest" {
		t.Errorf("plain: %+v, canThink %v", res.Plan, res.CanThink)
	}
	// A word or two is not sent to the model.
	if res, _ := e.svc.Search(ctx, "dog", Options{Now: now}); res.Plan.Smart || res.CanThink || e.fake.plans.Load() != plans || len(res.Hits) != 3 {
		t.Errorf("short query: %+v, %d hits, %d plans", res.Plan, len(res.Hits), e.fake.plans.Load()-plans)
	}
	// A question back comes with the best guess.
	res, _ = e.svc.Search(ctx, "pictures of Emma", Options{Now: now})
	if res.Plan.Ask == "" || len(res.Plan.Options) != 2 {
		t.Errorf("no question: %+v", res.Plan)
	}
	// Only a time: everything from then, newest first.
	res, _ = e.svc.Search(ctx, "2026", Options{Now: now})
	if res.Mode != "browse" || names(res) != "2026-08 2026-07 2026-07" || res.Total != 3 {
		t.Errorf("browse 2026: mode %s, hits %q", res.Mode, names(res))
	}
	// When the model cannot read the request, the rules do.
	res, err = e.svc.Search(ctx, "a dog in a meadow in 2025", Options{Now: now})
	if err != nil || res.Plan.Smart || names(res) != "2025-07" {
		t.Errorf("fallback: %+v, %v, hits %q", res.Plan, err, names(res))
	}
}
