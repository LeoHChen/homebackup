package search

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/LeoHChen/homebackup/internal/places"
	"github.com/LeoHChen/homebackup/internal/thumbs"
)

// Where a picture was taken when the file does not say: a camera without a
// receiver, a scan, a picture that came through a chat. Two things help.
//
// The pictures around it. A camera's picture taken minutes from a phone's
// was taken where the phone was. This needs no model and is worked out
// each time the library is put together (borrowPlaces).
//
// The picture itself. The vision model is shown it and asked where that
// is, together with where the other pictures of that day were taken. It
// must name what it recognises, or say that the picture fits the day's
// places, or say it cannot tell, which is the answer for most pictures.
// Its answers are kept (Indexer.GuessPlaces), also the "cannot tell" ones,
// so each picture is asked about once.
//
// The model is right about four times in five when it names a place, and
// its mistakes are mostly places the owner has never been: a fairground
// that looks like another city's, a castle like one elsewhere. So what it
// says counts as the picture's place only where the library agrees: other
// pictures of those days were taken there, or at least some pictures
// were, at any time. Anything else is kept as an idea and shown as one
// (Item.PlaceIdea), without putting the picture on the map.
//
// A place found either way is a guess and is shown as one.

// How an item's place is known.
const (
	PlaceFromFile   = "file"   // coordinates recorded in the file
	PlaceFromSource = "source" // what Google Photos reported
	PlaceFromNearby = "nearby" // from pictures taken around the same time
	PlaceFromModel  = "model"  // the vision model's reading of the picture
)

const (
	// A picture is where another was taken within nearbyClose of it.
	nearbyClose = 15 * time.Minute
	// Or between two pictures at most nearbySpan away each, if those two
	// were taken within nearbyKm of each other.
	nearbySpan = 3 * time.Hour
	nearbyKm   = 25.0
	// hintDays is how far around a picture's day the places of other
	// pictures are told to the model.
	hintDays = 1
	// agreeKm is how near a place the model names must be to where other
	// pictures were taken for the two to agree.
	agreeKm = 80.0
	// visitedPictures is how many pictures must have been taken around a
	// place for the library to have "been there".
	visitedPictures = 3
)

// guessVersion is stored with each answer of the model. Raising it asks
// about every picture again.
const guessVersion = 2

// PlaceGuess is the model's answer for one picture.
type PlaceGuess struct {
	// Found is false when the model could not tell, or named a place that
	// is not on the list of towns.
	Found    bool
	Lat, Lon float64
	// Sure is true when the model recognised the place in the picture, and
	// false when it only found the picture to fit where others of that day
	// were taken.
	Sure bool
	// Hinted is true when the place is where other pictures of those days
	// were taken.
	Hinted bool
	// Why is what the model recognised, in a few words.
	Why string
	// Said is the place as the model named it, and Confidence how sure it
	// said it was: "sure", "likely", or "unknown".
	Said       string
	Confidence string
}

const guessSchema = `
CREATE TABLE IF NOT EXISTS place_guesses (
	sha256   TEXT PRIMARY KEY,
	ver      INTEGER NOT NULL,
	lat      REAL,                         -- NULL: the model could not tell
	lon      REAL,
	sure     INTEGER NOT NULL DEFAULT 0,
	hinted   INTEGER NOT NULL DEFAULT 0,
	why      TEXT NOT NULL DEFAULT '',
	said     TEXT NOT NULL DEFAULT '',
	conf     TEXT NOT NULL DEFAULT '',
	model    TEXT NOT NULL DEFAULT '',
	asked_at INTEGER NOT NULL
);
-- Counts the rounds of answers that are complete. The library is put
-- together again when it changes, rather than after every single answer.
CREATE TABLE IF NOT EXISTS place_guess_rounds (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	n  INTEGER NOT NULL
);
`

// SetPlaceGuess stores the model's answer for a picture.
func (ix *Index) SetPlaceGuess(ctx context.Context, sha string, g PlaceGuess, model string, at time.Time) error {
	var lat, lon any
	if g.Found {
		lat, lon = g.Lat, g.Lon
	}
	_, err := ix.db.ExecContext(ctx, `INSERT INTO place_guesses (sha256, ver, lat, lon, sure, hinted, why, said, conf, model, asked_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (sha256) DO UPDATE SET ver = excluded.ver, lat = excluded.lat, lon = excluded.lon, sure = excluded.sure, hinted = excluded.hinted,
			why = excluded.why, said = excluded.said, conf = excluded.conf, model = excluded.model, asked_at = excluded.asked_at`,
		sha, guessVersion, lat, lon, g.Sure, g.Hinted, g.Why, g.Said, g.Confidence, model, at.UnixNano())
	return err
}

// PublishPlaceGuesses makes the answers stored since the last call count:
// until then the library goes on without them. A round of questions takes
// minutes, and putting the library together again after every answer
// would make each page wait for it.
func (ix *Index) PublishPlaceGuesses(ctx context.Context) error {
	_, err := ix.db.ExecContext(ctx, `INSERT INTO place_guess_rounds (id, n) VALUES (1, 1) ON CONFLICT (id) DO UPDATE SET n = n + 1`)
	return err
}

// placeGuesses returns the current answers by content hash.
func placeGuesses(ctx context.Context, tx *sql.Tx) (map[string]*PlaceGuess, error) {
	rows, err := tx.QueryContext(ctx, `SELECT sha256, lat, lon, sure, hinted, why, said FROM place_guesses WHERE ver = ?`, guessVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*PlaceGuess{}
	for rows.Next() {
		var sha string
		var g PlaceGuess
		var lat, lon sql.NullFloat64
		if err := rows.Scan(&sha, &lat, &lon, &g.Sure, &g.Hinted, &g.Why, &g.Said); err != nil {
			return nil, err
		}
		if lat.Valid && lon.Valid {
			g.Found, g.Lat, g.Lon = true, lat.Float64, lon.Float64
		}
		out[sha] = &g
	}
	return out, rows.Err()
}

// ---------- from the pictures around it ----------

// timed reports whether an item's time is a capture time to go by.
func timed(it *Item) bool { return it.DateFrom == DateFromFile || it.DateFrom == DateFromSource }

// borrowable reports whether an item without a place may take one from
// pictures taken around the same time: a camera's picture, or a video,
// that says when it was taken. A screenshot or a picture saved from a
// message was not "taken" where the phone happened to be.
func borrowable(it *Item) bool {
	if it.DateFrom != DateFromFile || it.Meta == nil {
		return false
	}
	return it.Meta.Video || it.Meta.Make != "" || it.Meta.Model != ""
}

// withPlace gives an item coordinates it did not have.
func (it *Item) withPlace(lat, lon float64, from, why string) {
	m := Meta{Bytes: it.File.Size, Video: thumbs.Kind(it.File.Name()) == "video"}
	if it.Meta != nil {
		m = *it.Meta
	}
	m.HasGPS, m.Lat, m.Lon = true, lat, lon
	it.Meta, it.PlaceFrom, it.PlaceWhy = &m, from, why
}

// borrowPlaces gives pictures that do not say where they were taken the
// place of pictures taken around the same time that do.
func borrowPlaces(items []*Item) {
	var known []*Item
	for _, it := range items {
		if (it.PlaceFrom == PlaceFromFile || it.PlaceFrom == PlaceFromSource) && timed(it) {
			known = append(known, it)
		}
	}
	if len(known) == 0 {
		return
	}
	sort.SliceStable(known, func(i, j int) bool { return known[i].Taken.Before(known[j].Taken) })
	for _, it := range items {
		if it.PlaceFrom != "" || !borrowable(it) {
			continue
		}
		// The first known picture taken at or after this one, and the one before.
		i := sort.Search(len(known), func(k int) bool { return !known[k].Taken.Before(it.Taken) })
		var before, after *Item
		if i > 0 {
			before = known[i-1]
		}
		if i < len(known) {
			after = known[i]
		}
		gap := func(o *Item) time.Duration {
			if o == nil {
				return 1 << 62
			}
			d := o.Taken.Sub(it.Taken)
			if d < 0 {
				d = -d
			}
			return d
		}
		near := before
		if gap(after) < gap(before) {
			near = after
		}
		switch {
		case gap(near) <= nearbyClose:
		case gap(before) <= nearbySpan && gap(after) <= nearbySpan &&
			places.Km(before.Meta.Lat, before.Meta.Lon, after.Meta.Lat, after.Meta.Lon) <= nearbyKm:
		default:
			continue
		}
		it.withPlace(near.Meta.Lat, near.Meta.Lon, PlaceFromNearby, "")
	}
}

// visits answers whether pictures were taken around a point. It is made
// from the pictures that record their place themselves.
type visits map[[2]int][][2]float64

func visitCell(lat, lon float64) [2]int { return [2]int{int(lat + 90), int(lon + 180)} }

func visitsOf(items []*Item) visits {
	v := visits{}
	for _, it := range items {
		if it.PlaceFrom == PlaceFromFile || it.PlaceFrom == PlaceFromSource {
			c := visitCell(it.Meta.Lat, it.Meta.Lon)
			v[c] = append(v[c], [2]float64{it.Meta.Lat, it.Meta.Lon})
		}
	}
	return v
}

// been reports whether at least visitedPictures pictures, not counting
// one at exactly skip, were taken within agreeKm of a point.
func (v visits) been(lat, lon float64, skip *Meta) bool {
	n := 0
	c := visitCell(lat, lon)
	// agreeKm is under a degree of latitude; a degree of longitude is
	// shorter away from the equator, so look two cells either way.
	for dy := -1; dy <= 1; dy++ {
		for dx := -2; dx <= 2; dx++ {
			for _, p := range v[[2]int{c[0] + dy, ((c[1]+dx)%360 + 360) % 360}] {
				if skip != nil && p[0] == skip.Lat && p[1] == skip.Lon {
					continue
				}
				if places.Km(lat, lon, p[0], p[1]) <= agreeKm {
					if n++; n >= visitedPictures {
						return true
					}
				}
			}
		}
	}
	return false
}

// believed reports whether a place the model found is to be taken for the
// picture's place: where other pictures of those days were taken, or
// recognised by the model in a part of the world the library has pictures
// from.
func (g *PlaceGuess) believed(v visits, skip *Meta) bool {
	return g.Found && (g.Hinted || (g.Sure && v.been(g.Lat, g.Lon, skip)))
}

// PlaceIdea is where the model thinks a picture was taken, when nothing
// else in the library supports it.
type PlaceIdea struct {
	// Label is the place, such as "Istanbul, Turkey", and Why what the
	// model recognised.
	Label, Why string
}

// applyGuesses gives the pictures that still have no place the one the
// model found for them, where the library agrees; the rest keep the
// model's answer as an idea.
func applyGuesses(items []*Item, guesses map[string]*PlaceGuess, where func(*Meta) *places.Place) {
	if len(guesses) == 0 {
		return
	}
	v := visitsOf(items)
	for _, it := range items {
		if it.PlaceFrom != "" {
			continue
		}
		g := guesses[it.File.SHA256]
		if g == nil || !g.Found {
			continue
		}
		if !g.believed(v, nil) {
			if label := PlaceLabel(where(&Meta{HasGPS: true, Lat: g.Lat, Lon: g.Lon})); label != "" {
				it.PlaceIdea = &PlaceIdea{Label: label, Why: g.Why}
			}
			continue
		}
		why := g.Why
		if !g.Sure && why == "" {
			why = "fits the other pictures of that day"
		}
		it.withPlace(g.Lat, g.Lon, PlaceFromModel, why)
		it.PlaceSure = g.Sure
	}
}

// ---------- from the picture itself ----------

const locatePrompt = `This picture is from a personal photo library. The file does not record where it was taken. Say where it was taken only if the picture shows it: a landmark, a skyline, a building, a sign, or a landscape that you recognise as one specific place. Most pictures do not show it (a meal, a face, a room, a street like any other): for those the answer is "unknown". A wrong place is worse than none.
%s
Reply with JSON only:
- "town": the town or city it was taken in, or the nearest one, in English. "" when unknown.
- "region": the state or province that town is in, in English ("California", "Bavaria"). "" when unknown.
- "country": the country, in English. "" when unknown.
- "landmark": what you recognise, in a few words ("Eiffel Tower", "Golden Gate Bridge"). "" when you recognise nothing specific.
- "confidence": "sure" when you recognise a specific place in the picture; "likely" only when places were named above and what the picture shows fits one of them; otherwise "unknown".`

var locateSchema = map[string]any{
	"type": "json_schema",
	"json_schema": map[string]any{
		"name": "place", "strict": true,
		"schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"town":       map[string]any{"type": "string"},
				"region":     map[string]any{"type": "string"},
				"country":    map[string]any{"type": "string"},
				"landmark":   map[string]any{"type": "string"},
				"confidence": map[string]any{"type": "string", "enum": []string{"sure", "likely", "unknown"}},
			},
			"required":             []string{"town", "region", "country", "landmark", "confidence"},
			"additionalProperties": false,
		},
	},
}

// Hint is a place other pictures of the same days were taken in.
type Hint struct {
	Label    string
	Lat, Lon float64
}

// located is the model's raw answer.
type located struct {
	Town       string `json:"town"`
	Region     string `json:"region"`
	Country    string `json:"country"`
	Landmark   string `json:"landmark"`
	Confidence string `json:"confidence"`
}

// Locate asks the vision model where a JPEG picture was taken. day is when
// it was taken (zero if not known) and hints where other pictures of those
// days were. been says whether the library has pictures from around a
// point; of several towns of one name, one where it has is meant.
func (c *Client) Locate(ctx context.Context, jpeg []byte, day time.Time, hints []Hint, been func(lat, lon float64) bool) (PlaceGuess, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	known := "Nothing else is known about it."
	if len(hints) > 0 && !day.IsZero() {
		names := make([]string, len(hints))
		for i, h := range hints {
			names[i] = h.Label
		}
		known = fmt.Sprintf("It was taken on %s. Other pictures of that day and the days next to it were taken in: %s. It may have been taken there or somewhere else.",
			day.Format("2 January 2006"), strings.Join(names, "; "))
	}
	msgs := []chatMessage{{Role: "user", Content: []map[string]any{
		{"type": "image_url", "image_url": map[string]string{"url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpeg)}},
		{"type": "text", "text": fmt.Sprintf(locatePrompt, known)},
	}}}
	content, err := c.chat(ctx, "locate", msgs, 200, locateSchema)
	if err != nil {
		return PlaceGuess{}, err
	}
	s := strings.TrimSpace(content)
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		s = s[i : j+1]
	}
	var raw located
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return PlaceGuess{}, fmt.Errorf("model reply is not the expected JSON: %s", snippet([]byte(content)))
	}
	return resolveGuess(raw, hints, been), nil
}

// resolveGuess turns the model's words into a place on the list of towns.
// Many towns share a name: the one meant is in the region the model
// names, where the day's other pictures were taken, or where the library
// has pictures at all, in that order; failing those, the largest.
func resolveGuess(raw located, hints []Hint, been func(lat, lon float64) bool) PlaceGuess {
	town, country := strings.TrimSpace(raw.Town), strings.TrimSpace(raw.Country)
	said := town
	for _, part := range []string{strings.TrimSpace(raw.Region), country} {
		if part != "" && said != "" {
			said += ", " + part
		}
	}
	g := PlaceGuess{Why: truncate(strings.TrimSpace(raw.Landmark), 120), Said: truncate(said, 120), Confidence: raw.Confidence}
	if town == "" || (raw.Confidence != "sure" && raw.Confidence != "likely") {
		return g
	}
	nearHint := func(lat, lon float64) bool {
		for _, h := range hints {
			if places.Km(lat, lon, h.Lat, h.Lon) <= agreeKm {
				return true
			}
		}
		return false
	}
	cc, _, haveCountry := places.Country(country)
	regions := map[string]bool{}
	for _, r := range places.Regions(raw.Region) {
		regions[r.Key] = true
	}
	var pick *places.Place
	best := -1
	for _, t := range places.Towns(town, 20) { // the largest first
		t := t
		if haveCountry && t.CC != cc {
			continue
		}
		score := 0
		if regions[t.RegionKey()] {
			score += 4
		}
		if nearHint(t.Lat, t.Lon) {
			score += 2
		}
		if been != nil && been(t.Lat, t.Lon) {
			score++
		}
		if score > best {
			pick, best = &t, score
		}
	}
	if pick == nil {
		return g
	}
	g.Hinted = nearHint(pick.Lat, pick.Lon)
	// "Sure" must come with what it sees; "likely" only stands on the
	// day's other pictures.
	g.Sure = raw.Confidence == "sure" && g.Why != ""
	if !g.Sure && !g.Hinted {
		return g
	}
	g.Found, g.Lat, g.Lon = true, pick.Lat, pick.Lon
	return g
}

// Unplaced returns the pictures the model can be asked about: described
// as photos (not screenshots or documents), without a place, and not asked
// about yet. The newest come first.
func (l *Library) Unplaced(snap *snapshot) []*Item {
	var out []*Item
	for _, it := range l.Items {
		if it.PlaceFrom != "" {
			continue
		}
		d := snap.bySHA[it.File.SHA256]
		if d == nil || d.labels.Kind != "photo" || snap.guesses[it.File.SHA256] != nil {
			continue
		}
		out = append(out, it)
	}
	return out
}

// hintsFor lists where the pictures of an item's day, and the days next to
// it, were taken: the towns with the most pictures first, at most three.
func (l *Library) hintsFor(it *Item) []Hint {
	if !timed(it) {
		return nil
	}
	day := func(t time.Time) int { return int(t.Unix() / 86400) }
	want := day(it.Taken)
	type sum struct {
		h Hint
		n int
	}
	by := map[string]*sum{}
	// located is in the order of Items: newest first.
	lo := sort.Search(len(l.located), func(k int) bool { return day(l.located[k].it.Taken) <= want+hintDays })
	for _, pt := range l.located[lo:] {
		o := pt.it
		if day(o.Taken) < want-hintDays {
			break
		}
		if o.Place == nil || !timed(o) || (o.PlaceFrom != PlaceFromFile && o.PlaceFrom != PlaceFromSource) {
			continue
		}
		label := PlaceLabel(o.Place)
		s := by[label]
		if s == nil {
			s = &sum{h: Hint{Label: label, Lat: o.Meta.Lat, Lon: o.Meta.Lon}}
			by[label] = s
		}
		s.n++
	}
	list := make([]*sum, 0, len(by))
	for _, s := range by {
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].n != list[j].n {
			return list[i].n > list[j].n
		}
		return list[i].h.Label < list[j].h.Label
	})
	var out []Hint
	for _, s := range list[:min(len(list), 3)] {
		out = append(out, s.h)
	}
	return out
}

// guessBatch is how many pictures one round asks the model about, so that
// new pictures are described in between.
const guessBatch = 200

// GuessPlaces asks the vision model where pictures were taken that do not
// say so and that the pictures around them do not place. It returns how
// many it asked about.
func (ix *Indexer) GuessPlaces(ctx context.Context) (int, error) {
	if ix.Service == nil || ix.NoPlaceGuesses {
		return 0, nil
	}
	snap, err := ix.Index.snapshot(ctx)
	if err != nil {
		return 0, err
	}
	lib, err := ix.Service.libraryFor(ctx, snap)
	if err != nil || lib == nil {
		return 0, err
	}
	todo := lib.Unplaced(snap)
	if len(todo) == 0 {
		return 0, nil
	}
	ix.Log.Info("photo index: asking the model where pictures were taken", "pictures", len(todo))
	v := visitsOf(lib.Items)
	been := func(lat, lon float64) bool { return v.been(lat, lon, nil) }
	asked, found := 0, 0
	defer func() {
		if asked > 0 {
			if err := ix.Index.PublishPlaceGuesses(context.WithoutCancel(ctx)); err != nil {
				ix.Log.Warn("photo index: cannot publish the places found", "err", err)
			}
		}
	}()
	for _, it := range todo[:min(len(todo), guessBatch)] {
		if err := ctx.Err(); err != nil {
			return asked, err
		}
		f := it.File
		src, err := ix.Engine.Store.DataPath(f.Source, f.Path)
		if err != nil {
			continue
		}
		var g PlaceGuess
		tp, err := ix.Thumbs.Get(ctx, src, f.Name(), f.SHA256, thumbs.Large)
		if err == nil {
			var jpeg []byte
			if jpeg, err = os.ReadFile(tp); err == nil {
				var day time.Time
				hints := lib.hintsFor(it)
				if len(hints) > 0 {
					day = it.Taken
				}
				g, err = ix.LLM.Locate(ctx, jpeg, day, hints, been)
			}
		}
		if err != nil {
			if errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
				return asked, err
			}
			// A picture that cannot be read or answered is not asked about
			// again and again: it is recorded as not placed.
			ix.Log.Warn("photo index: cannot ask where a picture was taken", "file", f.Path, "err", err)
			g = PlaceGuess{}
		}
		if err := ix.Index.SetPlaceGuess(ctx, f.SHA256, g, ix.LLM.VisionModel, time.Now()); err != nil {
			return asked, err
		}
		asked++
		if g.believed(v, nil) {
			found++
		}
	}
	ix.Log.Info("photo index: asked where pictures were taken", "asked", asked, "placed", found, "left", len(todo)-asked)
	return asked, nil
}

// GuessCheck is how the model did on pictures whose place is known.
type GuessCheck struct {
	// Asked is how many pictures it was shown, Named how many it named a
	// place for, Placed how many of those places were believed (the
	// library has other pictures from there), and Right how many of the
	// believed ones were within agreeKm of where the picture was taken.
	Asked, Named, Placed, Right int
	// NamedRight is how many of all named places were right, believed or not.
	NamedRight int
	// Wrong lists the believed places that were wrong: what the model
	// said, and the truth.
	Wrong []string
}

// CheckGuesses shows the model up to n pictures that record where they
// were taken, without telling it anything, and compares what it says with
// the truth: a measure of how far its guesses for the other pictures can
// be trusted. The pictures are spread evenly over the library.
func (ix *Indexer) CheckGuesses(ctx context.Context, n int) (GuessCheck, error) {
	var out GuessCheck
	if ix.Service == nil || n <= 0 {
		return out, nil
	}
	snap, err := ix.Index.snapshot(ctx)
	if err != nil {
		return out, err
	}
	lib, err := ix.Service.libraryFor(ctx, snap)
	if err != nil || lib == nil {
		return out, err
	}
	var known []*Item
	for _, it := range lib.Items {
		if d := snap.bySHA[it.File.SHA256]; it.PlaceFrom == PlaceFromFile && it.Place != nil && d != nil && d.labels.Kind == "photo" && !it.Meta.Video {
			known = append(known, it)
		}
	}
	v := visitsOf(lib.Items)
	step := max(1, len(known)/n)
	for i := 0; i < len(known) && out.Asked < n; i += step {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		it := known[i]
		src, err := ix.Engine.Store.DataPath(it.File.Source, it.File.Path)
		if err != nil {
			continue
		}
		tp, err := ix.Thumbs.Get(ctx, src, it.File.Name(), it.File.SHA256, thumbs.Large)
		if err != nil {
			continue
		}
		jpeg, err := os.ReadFile(tp)
		if err != nil {
			continue
		}
		// The picture itself does not count as the library having been there.
		g, err := ix.LLM.Locate(ctx, jpeg, time.Time{}, nil, func(lat, lon float64) bool { return v.been(lat, lon, it.Meta) })
		if err != nil {
			if errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
				return out, err
			}
			continue
		}
		out.Asked++
		if !g.Found {
			continue
		}
		out.Named++
		km := places.Km(g.Lat, g.Lon, it.Meta.Lat, it.Meta.Lon)
		if km <= agreeKm {
			out.NamedRight++
		}
		if !g.believed(v, it.Meta) {
			continue
		}
		out.Placed++
		if km <= agreeKm {
			out.Right++
		} else {
			out.Wrong = append(out.Wrong, fmt.Sprintf("%s: the model says %s (%s), it was taken in %s, %.0f km away", it.File.Path, g.Said, g.Why, PlaceLabel(it.Place), km))
		}
	}
	return out, nil
}
