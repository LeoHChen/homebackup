package search

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/LeoHChen/homebackup/internal/engine"
	"github.com/LeoHChen/homebackup/internal/places"
)

// Hit is one search result.
type Hit struct {
	SHA256 string
	Labels
	// Score is higher for better matches; it is only comparable within one search.
	Score float64
	// Stack is set when similar pictures were taken moments apart; a result
	// list holds one picture per stack.
	Stack *StackRef
	// Taken is the capture time, zero if unknown.
	Taken time.Time
	// Place is where it was taken, such as "Kyoto, Japan", or "".
	Place string
}

// Result is the answer to one query.
type Result struct {
	Hits []Hit
	// Total is how many pictures matched, before the limit.
	Total int
	// Mode is "semantic" when the query was matched by meaning, "keyword"
	// when the model server was unreachable and only words in the
	// descriptions were matched, or "browse" when the request was only
	// about time, place, kind, or camera and every such picture is listed.
	Mode string
	// Translated is the English form of a query asked in another language.
	Translated string
	// Plan is what the request was taken to mean.
	Plan Plan
	// CanThink is true when rules read the request although the model could
	// have (Options.Plain): asking again without Plain may do better.
	CanThink bool
}

// Options are the settings of one search.
type Options struct {
	// Limit is the most hits to return; 0 for all.
	Limit int
	// KeepStackMembers lets the API pick a visible representative after source filtering.
	KeepStackMembers bool
	// Sort is "newest", "oldest", or "relevance" to set the order whatever
	// the request says, or "" to follow the request.
	Sort string
	// Plain answers with the rules alone, at once, without asking the model
	// what the request means.
	Plain bool
	// Now is the current time; zero for the clock.
	Now time.Time
}

// ErrEmptyQuery is returned for a query without any words.
var ErrEmptyQuery = errors.New("empty query")

// Service answers searches over an Index.
type Service struct {
	Index *Index
	// LLM embeds queries. Without it only keywords are matched.
	LLM *Client
	Log *slog.Logger
	// Engine gives the files, for the timeline and for dates that are not in
	// the files themselves. Optional.
	Engine *engine.Engine
	// Pictures embeds requests for searching by how pictures look
	// (pictures.go). Optional.
	Pictures *PictureClient

	library     libraryCache
	collections collectionCache
	places      placeCache
}

// Ranking. The cosine between the query and a description decides the
// order. Query words that literally appear add to it, so an exact match
// ("receipt") is not outranked by a merely related picture.
//
// Where a word appears matters. In the caption or the tags it says what the
// picture shows. In the text read off the picture it only says the word is
// printed somewhere in it: a park's name on a sweatshirt does not make a
// photo of that park. So printed text counts in full only for documents and
// screenshots, where the text is the content, and for photos it adds little.
//
// By meaning everything scores something, so results far below the best one
// are dropped instead of being shown as if they matched, and more strictly
// when the library has pictures that are described with the query's own
// words: then those are what the search is about.
const (
	keywordBonus = 0.10
	// printedBonus is the bonus for words found only in a photo's printed text.
	printedBonus = 0.02
	// kindBonus is added to pictures of the kind asked for ("receipts",
	// "screenshots").
	kindBonus = 0.05
	// With centered embeddings (see Index.snapshot) unrelated items score
	// about 0, the best item for a query nothing matches about 0.25, and
	// real matches 0.4 and up.
	centeredFloor = 0.30
	centeredRatio = 0.55
	// exactRatio replaces centeredRatio when some description contains
	// every query word.
	exactRatio = 0.70
	// Without centering (a small collection) scores are bunched together;
	// keep what is close to the best.
	rawWindow = 0.10
)

// wordMatch says how much of the query's words an item contains: described
// counts words in the caption and tags and in note (what the owner wrote
// about the picture), printed those found only in the text read off the
// picture. Both are fractions of the number of terms.
func wordMatch(d *doc, note string, terms []string) (described, printed float64) {
	if len(terms) == 0 {
		return 0, 0
	}
	inText := textIsContent(d.labels.Kind)
	var nd, np int
	for _, t := range terms {
		switch {
		case containsWord(d.lower, t) || (note != "" && containsWord(note, t)):
			nd++
		case d.lowerText != "" && containsWord(d.lowerText, t):
			if inText {
				nd++
			} else {
				np++
			}
		}
	}
	return float64(nd) / float64(len(terms)), float64(np) / float64(len(terms))
}

// thinkWords is how long a request must be for the model to be asked what
// it means. A word or two ("yosemite", "birthday cake") is searched as it is.
const thinkWords = 3

// facts collects what the model is told about the library.
func (s *Service) facts(snap *snapshot, now time.Time) LibraryFacts {
	snap.factsOnce.Do(func() {
		counts := map[string]int{}
		for i := range snap.docs {
			for _, t := range snap.docs[i].labels.Tags {
				counts[t]++
			}
		}
		tags := make([]string, 0, len(counts))
		for t := range counts {
			tags = append(tags, t)
		}
		sort.Slice(tags, func(i, j int) bool {
			if counts[tags[i]] != counts[tags[j]] {
				return counts[tags[i]] > counts[tags[j]]
			}
			return tags[i] < tags[j]
		})
		snap.facts.Tags = tags[:min(len(tags), 40)]
		for _, m := range snap.metas {
			if m.Taken.IsZero() {
				continue
			}
			if snap.facts.First.IsZero() || m.Taken.Before(snap.facts.First) {
				snap.facts.First = m.Taken
			}
			if m.Taken.After(snap.facts.Last) {
				snap.facts.Last = m.Taken
			}
		}
		for _, c := range snap.cameras[:min(len(snap.cameras), 8)] {
			snap.facts.Cameras = append(snap.facts.Cameras, c.name)
		}
		snap.facts.cameraTokens = snap.cameras
	})
	f := snap.facts
	f.Now = now
	return f
}

// atlas returns the finder of places for requests. A word that is one of
// the library's own tags ("orange", "bath") is not taken for a place on its
// own account, unless more pictures were taken there than have the tag.
func (s *Service) atlas(lib *Library, snap *snapshot) atlas {
	if lib == nil {
		return nil
	}
	return func(name string, plain bool) *Area {
		a := lib.area(name, plain)
		if a != nil && plain {
			snap.tagsOnce.Do(func() {
				snap.tagCount = map[string]int{}
				for i := range snap.docs {
					for _, t := range snap.docs[i].labels.Tags {
						snap.tagCount[strings.ToLower(t)]++
					}
				}
			})
			if a.Count <= snap.tagCount[strings.ToLower(strings.TrimSpace(name))] {
				return nil
			}
		}
		return a
	}
}

// plan works out what q means.
func (s *Service) plan(ctx context.Context, q string, snap *snapshot, lib *Library, opt Options, res *Result) (Plan, error) {
	now := opt.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = wallClock(now)
	foreign := hasNonLatin(q)
	where := s.atlas(lib, snap)
	think := s.LLM != nil && (foreign || len(wordsOf(q)) >= thinkWords)
	if think && !opt.Plain {
		facts := s.facts(snap, now)
		if lib != nil {
			facts.Places, facts.where = lib.topPlaces(14), where
		}
		p, err := s.LLM.Understand(ctx, q, facts)
		switch {
		case err == nil && (len(p.Queries) > 0 || p.Filtered() || p.Sort != ""):
			// The model reads meaning well and counts days badly: it decides
			// whether the request names a time ("June" may be a person), and
			// when the rules know that time, their dates stand.
			r := quickPlan(q, now, snap.cameras, where)
			if p.timed() && r.timed() {
				p.From, p.To, p.Months, p.year = r.From, r.To, r.Months, r.year
			}
			if p.Camera == "" {
				p.Camera = r.Camera
			}
			if p.Area == nil && r.Area != nil {
				// "in buenos aires", and the library has pictures from there.
				p.Area = r.Area
				p.Queries = withoutPlace(p.Queries, r.Area, p.Camera)
			}
			// When the rules account for every word ("photos from Japan in
			// 2019"), nothing was said about what the pictures show: what
			// the model added to look for is its own idea.
			if len(r.Queries) == 0 && (r.Filtered() || r.Sort != "") {
				p.Queries = nil
			}
			return p, nil
		case ctx.Err() != nil:
			return Plan{}, ctx.Err()
		case err != nil && s.Log != nil:
			s.Log.Warn("search: the model could not read the request, using rules", "err", err)
		}
	}
	english := q
	if foreign && s.LLM != nil {
		// Captions are in English; embedding models match across
		// languages poorly, so translate the query first.
		if t, err := s.LLM.Translate(ctx, q); err == nil {
			english, res.Translated = t, t
		} else if ctx.Err() != nil {
			return Plan{}, ctx.Err()
		}
	}
	res.CanThink = think && opt.Plain
	return quickPlan(english, now, snap.cameras, where), nil
}

// Search answers the request q.
func (s *Service) Search(ctx context.Context, q string, opt Options) (Result, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return Result{}, ErrEmptyQuery
	}
	snap, err := s.Index.snapshot(ctx)
	if err != nil {
		return Result{}, err
	}
	lib, err := s.libraryFor(ctx, snap)
	if err != nil {
		return Result{}, err
	}
	res := Result{Mode: "keyword"}
	positive, exclude := splitSubjects(q)
	var plan Plan
	if positive != "" {
		plan, err = s.plan(ctx, positive, snap, lib, opt, &res)
	}
	plan.Excluded = exclude
	if err != nil {
		return Result{}, err
	}
	switch opt.Sort {
	case "newest", "oldest":
		plan.Sort = opt.Sort
	case "relevance":
		plan.Sort = ""
	}
	// People the request names: the search is limited to pictures they
	// are in, and their names are not looked for in the descriptions.
	var inAll map[string]bool
	people, err := s.Index.People(ctx)
	if err != nil {
		return Result{}, err
	} else if who, words := people.namedIn(positive); len(who) > 0 {
		for i, ps := range who {
			plan.People = append(plan.People, ps.Name)
			with := map[string]bool{}
			for _, f := range ps.Faces {
				if i == 0 || inAll[f.SHA] {
					with[f.SHA] = true
				}
			}
			inAll = with
		}
		plan.Queries = withoutWords(plan.Queries, words, plan.Camera)
	}
	res.Plan = plan

	// When a picture was taken: the library knows more than the file (a
	// date in its name, or its neighbours').
	dateOf := func(d *doc) time.Time {
		if lib != nil {
			if it := lib.BySHA(d.sha); it != nil && it.DateFrom != DateFromAdded {
				return it.Taken
			}
		}
		return d.meta.Taken
	}
	camera := wordsOf(plan.Camera)
	// Where it was taken, and what its owner wrote about it: the library
	// may know that from where the file came from.
	itemOf := func(d *doc) *Item {
		if lib != nil {
			return lib.BySHA(d.sha)
		}
		return nil
	}
	placeOf := func(d *doc) *places.Place {
		if it := itemOf(d); it != nil {
			return it.Place
		}
		return s.places.of(&d.meta)
	}
	noteOf := func(d *doc) string {
		if it := itemOf(d); it != nil && it.Origin != nil && it.Origin.Description != "" {
			return strings.ToLower(it.Origin.Description)
		}
		return ""
	}
	pass := func(d *doc) bool {
		if inAll != nil && !inAll[d.sha] {
			return false
		}
		if plan.Area != nil {
			m := &d.meta
			if it := itemOf(d); it != nil && it.Meta != nil {
				m = it.Meta
			}
			if !plan.Area.holds(placeOf(d), m, d.lower+" "+noteOf(d)) {
				return false
			}
		}
		if plan.timed() && !plan.inTime(dateOf(d)) &&
			!(plan.year != "" && (containsWord(d.lower, plan.year) || containsWord(d.lowerText, plan.year))) {
			return false
		}
		switch plan.Media {
		case "video":
			if !d.meta.Video {
				return false
			}
		case "screenshot", "document":
			// What kind a picture is was judged by the vision model, so it
			// decides alone only when there is nothing else to go by.
			if len(plan.Queries) == 0 && d.labels.Kind != plan.Media {
				return false
			}
		}
		return len(camera) == 0 || cameraMatch(&d.meta, camera)
	}

	var qvs [][]float32
	terms := make([][]string, len(plan.Queries))
	for i, pq := range plan.Queries {
		terms[i] = keywords(pq)
	}
	if s.LLM != nil && len(plan.Queries) > 0 {
		if qvs, err = s.LLM.EmbedQueries(ctx, plan.Queries); err != nil {
			if ctx.Err() != nil {
				return Result{}, ctx.Err()
			}
			if s.Log != nil {
				s.Log.Warn("search: cannot embed the query, matching keywords only", "err", err)
			}
			qvs = nil
		} else {
			res.Mode = "semantic"
			for i, qv := range qvs {
				if len(snap.mean) == len(qv) {
					qvs[i] = center(qv, snap.mean)
				}
			}
		}
	}
	// How the pictures look counts too, when the picture model has seen
	// enough of them. Without it the captions decide alone.
	pvs, pmodel := s.pictureQueries(ctx, snap, plan.Queries, qvs != nil)

	type scored struct {
		Hit
		exact bool // every word of a query appears literally
	}
	all := make([]scored, 0, 256)
	best := 0.0
	anyExact := false
	docs := snap.docs
	for i := range docs {
		d := &docs[i]
		if len(exclude) > 0 && excludesSubject(exclude, d, people) {
			continue
		}
		if len(plan.Queries) == 0 {
			if pass(d) {
				all = append(all, scored{hitOf(d, 0), true})
			}
			continue
		}
		score, exact, matched := 0.0, false, false
		note := noteOf(d)
		for k := range plan.Queries {
			described, printed := wordMatch(d, note, terms[k])
			bonus := keywordBonus*described + printedBonus*printed
			var sc float64
			switch {
			case qvs != nil && len(d.vec) == len(qvs[k]) && d.model == s.LLM.EmbedModel:
				sc = dot(qvs[k], d.vec) + bonus
				if pvs != nil && d.pmodel == pmodel && len(d.pvec) == len(pvs[k]) {
					sc += pictureWeight * dot(pvs[k], d.pvec)
				}
			case described+printed > 0:
				// No comparable embedding (keyword mode, or described with
				// another model): rank by words alone, below semantic matches.
				sc = centeredFloor * (described + printed*printedBonus/keywordBonus)
			default:
				continue
			}
			if !matched || sc > score {
				score = sc
			}
			matched = true
			exact = exact || described == 1
		}
		if !matched {
			continue
		}
		if plan.Media != "" && d.labels.Kind == plan.Media {
			score += kindBonus
		}
		// What counts as a match is set by the best match in the whole
		// library, so a narrow time does not let weak ones through.
		best = max(best, score)
		anyExact = anyExact || exact
		if pass(d) {
			all = append(all, scored{hitOf(d, score), exact})
		}
	}
	// By meaning, everything scores something: keep what is close to the
	// best match, and whatever contains the query's own words.
	cut := 0.0
	switch {
	case len(plan.Queries) == 0:
		res.Mode = "browse"
	case qvs == nil:
	case snap.mean != nil && anyExact:
		cut = max(centeredFloor, exactRatio*best)
	case snap.mean != nil:
		cut = max(centeredFloor, centeredRatio*best)
	default:
		cut = best - rawWindow
	}
	hits := make([]Hit, 0, len(all))
	for _, h := range all {
		if h.Score >= cut || h.exact {
			d := snap.bySHA[h.SHA256]
			h.Taken, h.Place = dateOf(d), PlaceLabel(placeOf(d))
			hits = append(hits, h.Hit)
		}
	}
	order := plan.Sort
	if order == "" && len(plan.Queries) == 0 {
		order = "newest"
	}
	sort.Slice(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if order != "" && !a.Taken.Equal(b.Taken) {
			// Pictures without a date go last either way.
			if a.Taken.IsZero() || b.Taken.IsZero() {
				return b.Taken.IsZero()
			}
			return a.Taken.After(b.Taken) == (order == "newest")
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.SHA256 < b.SHA256
	})
	if !opt.KeepStackMembers {
		hits = oncePerStack(hits)
	}
	res.Total = len(hits)
	if opt.Limit > 0 && len(hits) > opt.Limit {
		hits = hits[:opt.Limit]
	}
	res.Hits = hits
	return res, nil
}

// pictureTimeout is how long a search waits for the picture service before
// it answers with the captions alone.
const pictureTimeout = 10 * time.Second

// pictureQueries turns the requests into the picture model's numbers,
// centered like the pictures', and returns them with the model's name. It
// returns nil when they cannot take part: no picture service, too few
// pictures seen, a search by words alone (semantic is false), or the service
// not answering in time.
func (s *Service) pictureQueries(ctx context.Context, snap *snapshot, queries []string, semantic bool) ([][]float32, string) {
	if s.Pictures == nil || snap.pmean == nil || !semantic || len(queries) == 0 {
		return nil, ""
	}
	pctx, cancel := context.WithTimeout(ctx, pictureTimeout)
	defer cancel()
	pvs, model, err := s.Pictures.EmbedTexts(pctx, queries)
	if err != nil {
		if s.Log != nil && ctx.Err() == nil {
			s.Log.Warn("search: cannot ask the picture model, using captions alone", "err", err)
		}
		return nil, ""
	}
	for i, pv := range pvs {
		if len(pv) != len(snap.pmean) {
			return nil, ""
		}
		pvs[i] = center(pv, snap.pmean)
	}
	return pvs, model
}

// oncePerStack keeps the first (best) hit of each stack.
func oncePerStack(hits []Hit) []Hit {
	seen := map[string]bool{}
	out := hits[:0]
	for _, h := range hits {
		if h.Stack != nil {
			if seen[h.Stack.ID] {
				continue
			}
			seen[h.Stack.ID] = true
		}
		out = append(out, h)
	}
	return out
}

func dot(a, b []float32) float64 {
	var s float32
	for i := range a {
		s += a[i] * b[i]
	}
	return float64(s)
}

// stopwords are query words that say nothing about the picture.
var stopwords = map[string]bool{
	"a": true, "an": true, "the": true, "of": true, "in": true, "on": true, "at": true, "with": true,
	"and": true, "or": true, "my": true, "me": true, "for": true, "from": true, "to": true, "is": true,
	"are": true, "that": true, "this": true, "show": true, "find": true, "all": true, "some": true,
	"photo": true, "photos": true, "picture": true, "pictures": true, "image": true, "images": true,
	"pic": true, "pics": true, "where": true, "we": true, "i": true,
}

// keywords splits a query into lower-case words worth matching.
func keywords(q string) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(q), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if stopwords[w] || seen[w] || (len(w) < 2 && w[0] < 0x80) {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

// containsWord reports whether text has w as a whole word, also accepting a
// plural or singular form (dog/dogs). Words in scripts without spaces match
// anywhere.
func containsWord(text, w string) bool {
	if hasNonLatin(w) {
		return strings.Contains(text, w)
	}
	forms := []string{w, w + "s"}
	if strings.HasSuffix(w, "s") && len(w) > 3 {
		forms = append(forms, strings.TrimSuffix(w, "s"))
	}
	for _, f := range forms {
		for from := 0; ; {
			i := strings.Index(text[from:], f)
			if i < 0 {
				break
			}
			i += from
			end := i + len(f)
			if (i == 0 || !isWordByte(text[i-1])) && (end == len(text) || !isWordByte(text[end])) {
				return true
			}
			from = i + 1
		}
	}
	return false
}

func isWordByte(b byte) bool {
	return b >= 0x80 || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

// hasNonLatin reports whether s has letters outside the Latin script.
func hasNonLatin(s string) bool {
	for _, r := range s {
		if r > unicode.MaxLatin1 && unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) {
			return true
		}
	}
	return false
}
