package search

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/LeoHChen/homebackup/internal/places"
)

// A Plan is what a search request is taken to mean: what the pictures
// show, when and where they were taken, what kind they are, and in what
// order to list them. The model writes it from the request (Client.Understand); when the
// model is away, or the request is a word or two, simple rules do
// (quickPlan).
type Plan struct {
	// Queries describe what the pictures show, each worded like a caption.
	// A picture matches when it is close to any of them. Empty means
	// anything: the request was only about time, kind, or camera.
	Queries []string
	// Excluded lists explicit visual subjects to leave out.
	Excluded []string
	// From and To bound when the pictures were taken: From <= t < To. Zero
	// means open.
	From, To time.Time
	// Months, when set, are the months of any year to keep ("in December").
	Months []time.Month
	// Media is "video", "screenshot", "document", or "" for anything.
	Media string
	// Camera is the camera the pictures were taken with, as the library
	// names it, or "".
	Camera string
	// Area is where the pictures were taken, when the request names a
	// place the library has pictures from; else nil.
	Area *Area
	// People are the people the pictures must show, by the names the
	// owner gave them, when the request names any.
	People []string
	// Sort is "newest", "oldest", or "" for best match first.
	Sort string
	// Ask is a question back to the user when the request cannot be answered
	// well as it stands, and Options are requests they might have meant.
	Ask     string
	Options []string
	// Smart is true when the model wrote the plan.
	Smart bool

	// year is a bare year in the request ("2020"): a picture that mentions
	// it passes the date filter too, since it may be what a document is
	// about rather than when it was scanned.
	year string
}

// Filtered reports whether the plan limits the pictures by anything other
// than what they show.
func (p Plan) Filtered() bool {
	return !p.From.IsZero() || !p.To.IsZero() || len(p.Months) > 0 || p.Media != "" || p.Camera != "" || p.Area != nil || len(p.People) > 0 || len(p.Excluded) > 0
}

// When describes the plan's time limits for display, or "".
func (p Plan) When() string {
	if len(p.Months) > 0 {
		names := make([]string, len(p.Months))
		for i, m := range p.Months {
			names[i] = m.String()
		}
		s := names[0]
		if len(names) > 1 {
			s += " to " + names[len(names)-1]
		}
		if p.From.IsZero() && p.To.IsZero() {
			return s + ", any year"
		}
		return s
	}
	from, to := p.From, p.To
	switch {
	case from.IsZero() && to.IsZero():
		return ""
	case from.IsZero():
		return "before " + to.Format("Jan 2, 2006")
	case to.IsZero():
		return "since " + from.Format("Jan 2, 2006")
	}
	last := to.AddDate(0, 0, -1) // the last day in the range
	firstOfMonth := from.Day() == 1 && to.Day() == 1
	switch {
	case from.Equal(last):
		return from.Format("Jan 2, 2006")
	case firstOfMonth && from.Month() == 1 && to.Month() == 1 && to.Year() == from.Year()+1:
		return strconv.Itoa(from.Year())
	case firstOfMonth && from.AddDate(0, 1, 0).Equal(to):
		return from.Format("January 2006")
	case firstOfMonth && from.Year() == last.Year():
		return from.Format("Jan") + " to " + last.Format("Jan 2006")
	case firstOfMonth:
		return from.Format("Jan 2006") + " to " + last.Format("Jan 2006")
	case from.Year() == last.Year():
		return from.Format("Jan 2") + " to " + last.Format("Jan 2, 2006")
	}
	return from.Format("Jan 2, 2006") + " to " + last.Format("Jan 2, 2006")
}

// inTime reports whether a capture time passes the plan's time limits.
func (p Plan) inTime(t time.Time) bool {
	if t.IsZero() {
		return false
	}
	if !p.From.IsZero() && t.Before(p.From) {
		return false
	}
	if !p.To.IsZero() && !t.Before(p.To) {
		return false
	}
	if len(p.Months) > 0 {
		ok := false
		for _, m := range p.Months {
			ok = ok || t.Month() == m
		}
		return ok
	}
	return true
}

func (p Plan) timed() bool { return !p.From.IsZero() || !p.To.IsZero() || len(p.Months) > 0 }

// ---------- cameras ----------

// camera is one camera the library has pictures from.
type camera struct {
	name   string
	tokens []string
	count  int
}

// CameraName joins a make and model for display: "Apple iPhone 16 Pro",
// but "Canon EOS R5" when the model is "Canon EOS R5" already.
func CameraName(make, model string) string {
	make, model = strings.TrimSpace(make), strings.TrimSpace(model)
	// "NIKON CORPORATION" + "NIKON D780": the model already says who made it.
	if mk, md := strings.Fields(strings.ToLower(make)), strings.Fields(strings.ToLower(model)); len(mk) == 0 || (len(md) > 0 && mk[0] == md[0]) {
		return model
	}
	if model == "" {
		return make
	}
	return make + " " + model
}

func wordsOf(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func camerasOf(metas map[string]*Meta) []camera {
	counts := map[string]int{}
	for _, m := range metas {
		if n := CameraName(m.Make, m.Model); n != "" {
			counts[n]++
		}
	}
	out := make([]camera, 0, len(counts))
	for n, c := range counts {
		out = append(out, camera{name: n, tokens: wordsOf(n), count: c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].count != out[j].count {
			return out[i].count > out[j].count
		}
		return out[i].name < out[j].name
	})
	return out
}

// run reports whether words appear in tokens one after the other.
func run(tokens, words []string) bool {
	for i := 0; i+len(words) <= len(tokens); i++ {
		ok := true
		for j, w := range words {
			ok = ok && tokens[i+j] == w
		}
		if ok {
			return true
		}
	}
	return false
}

// cameraMatch reports whether a picture's camera is the one a plan names.
// The plan may name it loosely ("iphone 16" for every iPhone 16 model).
func cameraMatch(m *Meta, want []string) bool {
	if m == nil || len(want) == 0 {
		return false
	}
	return run(wordsOf(CameraName(m.Make, m.Model)), want)
}

// findCamera looks for a camera named in the words of a request: at least
// two words in a row that are part of a camera's name ("iphone 16"), or a
// single word that is only ever a camera ("insta360"). It returns where the
// name is in words.
func findCamera(cams []camera, words []string) (from, n int) {
	for size := min(len(words), 6); size >= 1; size-- {
		for i := 0; i+size <= len(words); i++ {
			w := words[i : i+size]
			if size == 1 && (len(w[0]) < 5 || !strings.ContainsAny(w[0], "0123456789")) {
				continue // "apple" is a fruit, "canon" a law; "insta360" is a camera
			}
			for _, c := range cams {
				if run(c.tokens, w) {
					return i, size
				}
			}
		}
	}
	return 0, 0
}

// ---------- rules ----------

var monthNames = map[string]time.Month{
	"january": 1, "jan": 1, "february": 2, "feb": 2, "march": 3, "mar": 3, "april": 4, "apr": 4, "may": 5,
	"june": 6, "jun": 6, "july": 7, "jul": 7, "august": 8, "aug": 8, "september": 9, "sep": 9, "sept": 9,
	"october": 10, "oct": 10, "november": 11, "nov": 11, "december": 12, "dec": 12,
}

// seasons are the meteorological ones of the northern hemisphere, by first month.
var seasons = map[string]time.Month{"spring": 3, "summer": 6, "fall": 9, "autumn": 9, "winter": 12}

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func seasonRange(first time.Month, year int) (time.Time, time.Time) {
	from := day(year, first, 1)
	return from, from.AddDate(0, 3, 0)
}

func yearOf(w string, now time.Time) (int, bool) {
	if len(w) != 4 {
		return 0, false
	}
	y, err := strconv.Atoi(w)
	return y, err == nil && y >= 1990 && y <= now.Year()
}

// An atlas finds the part of the world a name stands for, or nil (see
// Library.area).
type atlas func(name string, plain bool) *Area

// placeWords are the words that say a place follows.
var placeWords = map[string]bool{"in": true, "at": true, "from": true, "near": true, "around": true}

// quickPlan reads a request with simple rules: the words that name a time,
// a kind of picture, a camera, a place, or an order are taken out, and the
// rest is what to look for. now is the current wall-clock time; where may
// be nil.
func quickPlan(q string, now time.Time, cams []camera, where atlas) Plan {
	var p Plan
	words := wordsOf(q)
	used := make([]bool, len(words))
	take := func(i, n int) {
		for k := i; k < i+n && k < len(used); k++ {
			used[k] = true
		}
	}
	at := func(i int) string {
		if i >= 0 && i < len(words) && !used[i] {
			return words[i]
		}
		return ""
	}
	today := day(now.Year(), now.Month(), now.Day())

	if i, n := findCamera(cams, words); n > 0 {
		p.Camera = strings.Join(words[i:i+n], " ")
		take(i, n)
		for k := i - 1; k >= 0 && k >= i-3; k-- { // "taken with my", "shot on the"
			switch words[k] {
			case "with", "on", "by", "taken", "shot", "from", "my", "the", "an", "a":
				take(k, 1)
				continue
			}
			break
		}
	}
	for i, w := range words {
		if used[i] {
			continue
		}
		switch w {
		case "video", "videos", "clip", "clips", "movie", "movies":
			p.Media = "video"
			take(i, 1)
		case "screenshot", "screenshots":
			p.Media = "screenshot"
			take(i, 1)
		case "latest", "newest":
			p.Sort = "newest"
			take(i, 1)
		case "recent":
			p.Sort = "newest"
			take(i, 1)
			if i > 0 && words[i-1] == "most" {
				take(i-1, 1)
			}
		case "oldest", "earliest":
			p.Sort = "oldest"
			take(i, 1)
		}
	}
	setRange := func(from, to time.Time) { p.From, p.To = from, to }
	for i := 0; i < len(words) && !p.timed(); i++ {
		w := at(i)
		if w == "" {
			continue
		}
		prev, next := "", at(i+1)
		if i > 0 {
			prev = words[i-1]
		}
		rel := prev == "last" || prev == "this"
		y, isYear := yearOf(w, now)
		ny, nextYear := yearOf(next, now)
		switch {
		case w == "today":
			setRange(today, today.AddDate(0, 0, 1))
			take(i, 1)
		case w == "yesterday":
			setRange(today.AddDate(0, 0, -1), today)
			take(i, 1)
		case rel && (w == "week" || w == "month" || w == "year"):
			var from, to time.Time
			switch w {
			case "week":
				from = today.AddDate(0, 0, -(int(today.Weekday())+6)%7) // Monday
				to = from.AddDate(0, 0, 7)
				if prev == "last" {
					from, to = from.AddDate(0, 0, -7), from
				}
			case "month":
				from = day(now.Year(), now.Month(), 1)
				to = from.AddDate(0, 1, 0)
				if prev == "last" {
					from, to = from.AddDate(0, -1, 0), from
				}
			case "year":
				from = day(now.Year(), 1, 1)
				to = from.AddDate(1, 0, 0)
				if prev == "last" {
					from, to = from.AddDate(-1, 0, 0), from
				}
			}
			setRange(from, to)
			take(i-1, 2)
		case seasons[w] != 0 && (rel || nextYear || prev == "in" || len(words) == 1):
			first := seasons[w]
			switch {
			case nextYear:
				setRange(seasonRange(first, ny))
				take(i, 2)
			case prev == "last":
				// The latest one that is over.
				from, to := seasonRange(first, now.Year())
				for to.After(today) {
					from, to = seasonRange(first, from.Year()-1)
				}
				setRange(from, to)
				take(i-1, 2)
			case prev == "this":
				// The one that is on, or this year's.
				from, to := seasonRange(first, now.Year())
				if from.After(today) && first == 12 {
					from, to = seasonRange(first, now.Year()-1)
				}
				setRange(from, to)
				take(i-1, 2)
			default:
				p.Months = []time.Month{first, (first)%12 + 1, (first+1)%12 + 1}
				take(i, 1)
			}
			if prev == "in" {
				take(i-1, 1)
			}
		case monthNames[w] != 0 && (nextYear || prev == "in" || prev == "last" || len(words) == 1 || (w != "may" && w != "march" && w != "mar")):
			m := monthNames[w]
			switch {
			case nextYear:
				setRange(day(ny, m, 1), day(ny, m, 1).AddDate(0, 1, 0))
				take(i, 2)
			case prev == "last":
				from := day(now.Year(), m, 1)
				for !from.AddDate(0, 1, 0).Before(today) {
					from = from.AddDate(-1, 0, 0)
				}
				setRange(from, from.AddDate(0, 1, 0))
				take(i-1, 2)
			default:
				p.Months = []time.Month{m}
				take(i, 1)
			}
			if prev == "in" || prev == "from" {
				take(i-1, 1)
			}
		case isYear:
			setRange(day(y, 1, 1), day(y+1, 1, 1))
			p.year = w
			take(i, 1)
			if prev == "in" || prev == "from" {
				take(i-1, 1)
			}
		case next == "years" || next == "year" || next == "months" || next == "month":
			if n, err := strconv.Atoi(w); err == nil && n > 0 && n < 100 && at(i+2) == "ago" {
				if strings.HasPrefix(next, "year") {
					setRange(day(now.Year()-n, 1, 1), day(now.Year()-n+1, 1, 1))
				} else {
					from := day(now.Year(), now.Month(), 1).AddDate(0, -n, 0)
					setRange(from, from.AddDate(0, 1, 0))
				}
				take(i, 3)
			}
		}
	}
	if where != nil {
		// "in new york", "from japan": up to three words after a word that
		// announces a place.
	announced:
		for i, w := range words {
			if used[i] || !placeWords[w] {
				continue
			}
			for n := 3; n >= 1; n-- {
				if i+n >= len(words) {
					continue
				}
				free := true
				for k := i + 1; k <= i+n; k++ {
					free = free && !used[k]
				}
				if !free {
					continue
				}
				if a := where(strings.Join(words[i+1:i+1+n], " "), false); a != nil {
					p.Area = a
					take(i, n+1)
					break announced
				}
			}
		}
	}
	var rest []string
	for i, w := range words {
		if !used[i] {
			rest = append(rest, w)
		}
	}
	if where != nil && p.Area == nil && len(rest) > 0 && len(rest) <= 3 {
		// The request, or what is left of it, is the name of a place: "kyoto".
		if a := where(strings.Join(rest, " "), true); a != nil {
			p.Area, rest = a, nil
		}
	}
	if text := strings.Join(rest, " "); len(keywords(text)) > 0 {
		p.Queries = []string{text}
	}
	if len(p.Queries) == 0 && !p.Filtered() && p.Sort == "" {
		p.Queries = []string{q} // nothing understood: search for the words as they are
	}
	return p
}

// ---------- the model ----------

const understandPrompt = `You turn a request for pictures from someone's personal photo library into a search plan. Reply with JSON only.

Today is %s. The library holds photos and videos taken from %s. Seasons: spring is March to May, summer June to August, fall September to November, winter December to February.
Each picture has a caption written by a vision model, such as "A child in a red jacket sleds down a snowy hill", and tags. The library does not know people's names. Most pictures record the town, region, and country they were taken in.
Common tags: %s
Cameras: %s
Most pictures were taken in: %s

Fields:
- "queries": up to 3 short English descriptions of what the wanted pictures show, each worded as a caption would be. Keep the request's own key words (a shop, a landmark, an object). Leave out dates, camera names, towns and countries, and filler such as "photos of". Add a second or third only when the request can look different ways (a synonym, a more concrete scene). Use an empty list when the request says only when, where, or with what the pictures were taken ("photos from Japan", "pictures taken in Lisbon last year"): do not make up what they might show.
- "from", "to": the first and last day (YYYY-MM-DD) the pictures were taken, only when the request states a time ("last summer", "in 2023", "two years ago", "since March"). Do not guess a time from the subject. Otherwise "".
- "media": "video", "screenshot", or "document" (receipts, letters, scans) only when the request asks for that kind. Otherwise "any".
- "camera": one of the cameras above when the request names it, else "". Do not repeat the camera in "queries".
- "place": the town, state, province, or country the pictures were taken in, in English ("Kyoto", "California", "Japan"), when the request names one; else "". A park, a shop, a building, or "home" is not a place of this kind: keep it in "queries". Do not repeat the place in "queries".
- "sort": "newest" for latest or most recent, "oldest" for first or earliest, else "relevance".
- "ask": a short question (one sentence), only when you cannot search well without an answer: the request depends on something the library cannot know (who a named person is, a private event) or could mean very different things. Otherwise "". Still fill in "queries" with your best guess.
- "options": when "ask" is set, 2 or 3 complete rewritten requests the user might mean, worded as they would type them. Otherwise an empty list.

Examples:
"receipts from costco in 2025" -> {"queries":["Costco receipt"],"from":"2025-01-01","to":"2025-12-31","media":"document","camera":"","place":"","sort":"relevance","ask":"","options":[]}
"my latest videos" -> {"queries":[],"from":"","to":"","media":"video","camera":"","place":"","sort":"newest","ask":"","options":[]}
"sunset at the beach" -> {"queries":["sunset over the ocean at a beach"],"from":"","to":"","media":"any","camera":"","place":"","sort":"relevance","ask":"","options":[]}
"what we ate in tokyo" -> {"queries":["a meal on a restaurant table","street food"],"from":"","to":"","media":"any","camera":"","place":"Tokyo","sort":"relevance","ask":"","options":[]}
"pictures from our trip to spain" -> {"queries":[],"from":"","to":"","media":"any","camera":"","place":"Spain","sort":"relevance","ask":"","options":[]}`

var planSchema = map[string]any{
	"type": "json_schema",
	"json_schema": map[string]any{
		"name": "plan", "strict": true,
		"schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"queries": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 3},
				"from":    map[string]any{"type": "string"},
				"to":      map[string]any{"type": "string"},
				"media":   map[string]any{"type": "string", "enum": []string{"any", "video", "screenshot", "document"}},
				"camera":  map[string]any{"type": "string"},
				"place":   map[string]any{"type": "string"},
				"sort":    map[string]any{"type": "string", "enum": []string{"relevance", "newest", "oldest"}},
				"ask":     map[string]any{"type": "string"},
				"options": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 3},
			},
			"required":             []string{"queries", "from", "to", "media", "camera", "place", "sort", "ask", "options"},
			"additionalProperties": false,
		},
	},
}

// LibraryFacts is what the model is told about the library before it reads
// a request.
type LibraryFacts struct {
	Now         time.Time
	First, Last time.Time // the oldest and newest capture times
	Tags        []string
	Cameras     []string
	// Places are where most pictures were taken.
	Places       []string
	cameraTokens []camera
	// where finds the place a name stands for; nil when places are not known.
	where atlas
}

// Understand asks the model what a request means. The request may be in
// any language.
func (c *Client) Understand(ctx context.Context, q string, facts LibraryFacts) (Plan, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	span := "many years"
	if !facts.First.IsZero() {
		span = fmt.Sprintf("%d to %d", facts.First.Year(), facts.Last.Year())
	}
	list := func(xs []string) string {
		if len(xs) == 0 {
			return "(none)"
		}
		return strings.Join(xs, ", ")
	}
	sys := fmt.Sprintf(understandPrompt, facts.Now.Format("Monday, 2006-01-02"), span, list(facts.Tags), list(facts.Cameras), list(facts.Places))
	content, err := c.chat(ctx, "interpret", []chatMessage{{Role: "system", Content: sys}, {Role: "user", Content: q}}, 400, planSchema)
	if err != nil {
		return Plan{}, err
	}
	return parsePlan(content, facts)
}

// planFiller are words the model sometimes leaves in a query although they
// describe the request, not the picture.
var planFiller = map[string]bool{
	"first": true, "last": true, "latest": true, "newest": true, "oldest": true, "earliest": true, "recent": true, "most": true,
	"taken": true, "shot": true, "captured": true, "camera": true, "video": true, "videos": true, "by": true, "using": true, "ever": true,
}

// withoutPlace takes the name of the place a search is limited to out of
// its queries ("beach in Hawaii" is "beach" once the pictures are from
// Hawaii), and drops a query that says nothing else.
func withoutPlace(queries []string, a *Area, camera string) []string {
	var out []string
	for _, q := range queries {
		fields := strings.Fields(q)
		folded := make([]string, len(fields))
		for i, f := range fields {
			folded[i] = places.Fold(f)
		}
		for i := 0; len(a.words) > 0 && i+len(a.words) <= len(fields); i++ {
			same := true
			for j, w := range a.words {
				same = same && folded[i+j] == w
			}
			if !same {
				continue
			}
			from := i
			if from > 0 && (placeWords[folded[from-1]] || folded[from-1] == "of") {
				from--
			}
			fields = append(fields[:from:from], fields[i+len(a.words):]...)
			folded = append(folded[:from:from], folded[i+len(a.words):]...)
			i = from - 1
		}
		q = strings.Trim(strings.Join(fields, " "), " ,")
		if q != "" && !saysNothing(q, camera) {
			out = append(out, q)
		}
	}
	return out
}

// saysNothing reports whether a query of the model's says nothing about
// what a picture shows: only the camera's or the place's name and words
// such as "first photos taken with".
func saysNothing(q string, names ...string) bool {
	cam := map[string]bool{}
	for _, n := range names {
		for _, w := range wordsOf(n) {
			cam[w] = true
		}
	}
	for _, w := range keywords(q) {
		if !cam[w] && !planFiller[w] {
			return false
		}
	}
	return true
}

func parsePlan(content string, facts LibraryFacts) (Plan, error) {
	s := strings.TrimSpace(content)
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		s = s[i : j+1]
	}
	var raw struct {
		Queries []string `json:"queries"`
		From    string   `json:"from"`
		To      string   `json:"to"`
		Media   string   `json:"media"`
		Camera  string   `json:"camera"`
		Place   string   `json:"place"`
		Sort    string   `json:"sort"`
		Ask     string   `json:"ask"`
		Options []string `json:"options"`
	}
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return Plan{}, fmt.Errorf("model reply is not the expected JSON: %s", snippet([]byte(content)))
	}
	p := Plan{Smart: true}
	if cam := wordsOf(raw.Camera); len(cam) > 0 {
		for _, c := range facts.cameraTokens {
			if run(c.tokens, cam) {
				p.Camera = strings.Join(cam, " ")
				break
			}
		}
	}
	// A place counts when the library has pictures from there; any other
	// is a word to look for, like the rest of the request.
	place := strings.TrimSpace(raw.Place)
	if first, _, found := strings.Cut(place, ","); found && strings.TrimSpace(first) != "" {
		place = strings.TrimSpace(first) // "Yosemite Valley, California"
	}
	if place != "" && facts.where != nil {
		p.Area = facts.where(place, false)
	}
	for _, q := range raw.Queries {
		q = strings.TrimSpace(q)
		if q == "" || len(p.Queries) == 3 || saysNothing(q, raw.Camera) {
			continue
		}
		p.Queries = append(p.Queries, truncate(q, 200))
	}
	if p.Area != nil {
		p.Queries = withoutPlace(p.Queries, p.Area, raw.Camera)
	}
	if place != "" && p.Area == nil {
		told := false
		for _, q := range p.Queries {
			told = told || strings.Contains(strings.ToLower(q), strings.ToLower(place))
		}
		switch {
		case told:
		case len(p.Queries) == 0:
			p.Queries = []string{truncate(place, 200)}
		default:
			p.Queries[0] = truncate(p.Queries[0]+" in "+place, 200)
		}
	}
	if t, err := time.Parse("2006-01-02", strings.TrimSpace(raw.From)); err == nil {
		p.From = t
	}
	if t, err := time.Parse("2006-01-02", strings.TrimSpace(raw.To)); err == nil {
		p.To = t.AddDate(0, 0, 1) // the model gives the last day
	}
	if !p.From.IsZero() && !p.To.IsZero() && !p.From.Before(p.To) {
		p.From, p.To = time.Time{}, time.Time{}
	}
	// "Up to today" limits nothing.
	if p.From.IsZero() && !p.To.IsZero() && !p.To.Before(day(facts.Now.Year(), facts.Now.Month(), facts.Now.Day())) {
		p.To = time.Time{}
	}
	switch raw.Media {
	case "video", "screenshot", "document":
		p.Media = raw.Media
	}
	switch raw.Sort {
	case "newest", "oldest":
		p.Sort = raw.Sort
	}
	if ask := strings.TrimSpace(raw.Ask); ask != "" {
		p.Ask = truncate(ask, 300)
		for _, o := range raw.Options {
			if o = strings.TrimSpace(o); o != "" && len(p.Options) < 3 {
				p.Options = append(p.Options, truncate(o, 200))
			}
		}
	}
	return p, nil
}
