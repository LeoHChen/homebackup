package search

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unicode"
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
}

// Result is the answer to one query.
type Result struct {
	Hits []Hit
	// Mode is "semantic" when the query was matched by meaning, or
	// "keyword" when the model server was unreachable and only words in
	// the descriptions were matched.
	Mode string
	// Translated is the English form of a query asked in another language.
	Translated string
}

// ErrEmptyQuery is returned for a query without any words.
var ErrEmptyQuery = errors.New("empty query")

// Service answers searches over an Index.
type Service struct {
	Index *Index
	// LLM embeds queries. Without it only keywords are matched.
	LLM *Client
	Log *slog.Logger
}

// Ranking: the cosine between the query and a description decides the
// order, and query words that literally appear add a little, so an exact
// match ("receipt") is not outranked by a merely related picture. By
// meaning everything scores something, so results far below the best one
// are dropped instead of being shown as if they matched.
const (
	keywordBonus = 0.10
	// With centered embeddings (see Index.snapshot) unrelated items score
	// about 0, the best item for a query nothing matches about 0.25, and
	// real matches 0.4 and up.
	centeredFloor = 0.30
	centeredRatio = 0.55
	// Without centering (a small collection) scores are bunched together;
	// keep what is close to the best.
	rawWindow = 0.10
)

// Search returns up to limit results for q, best first.
func (s *Service) Search(ctx context.Context, q string, limit int) (Result, error) {
	q = strings.TrimSpace(q)
	terms := keywords(q)
	if q == "" {
		return Result{}, ErrEmptyQuery
	}
	snap, err := s.Index.snapshot(ctx)
	if err != nil {
		return Result{}, err
	}
	docs := snap.docs
	res := Result{Mode: "keyword"}
	var qv []float32
	if s.LLM != nil {
		english := q
		if hasNonLatin(q) {
			// Captions are in English; embedding models match across
			// languages poorly, so translate the query first.
			if t, err := s.LLM.Translate(ctx, q); err == nil {
				english, res.Translated = t, t
				terms = keywords(t)
			} else if ctx.Err() != nil {
				return Result{}, ctx.Err()
			}
		}
		if qv, err = s.LLM.EmbedQuery(ctx, english); err != nil {
			if ctx.Err() != nil {
				return Result{}, ctx.Err()
			}
			if s.Log != nil {
				s.Log.Warn("search: cannot embed the query, matching keywords only", "err", err)
			}
			qv = nil
		} else {
			res.Mode = "semantic"
			if len(snap.mean) == len(qv) {
				qv = center(qv, snap.mean)
			}
		}
	}

	type scored struct {
		Hit
		exact bool // every query word appears literally
	}
	all := make([]scored, 0, 256)
	best := 0.0
	for i := range docs {
		d := &docs[i]
		kw := keywordScore(d.lower, terms)
		var score float64
		switch {
		case qv != nil && len(d.vec) == len(qv) && d.model == s.LLM.EmbedModel:
			score = dot(qv, d.vec) + keywordBonus*kw
		case kw > 0:
			// No comparable embedding (keyword mode, or described with
			// another model): rank by words alone, below semantic matches.
			score = centeredFloor * kw
		default:
			continue
		}
		best = max(best, score)
		all = append(all, scored{hitOf(d, score), kw == 1})
	}
	// By meaning, everything scores something: keep what is close to the
	// best match, and whatever contains the query's own words.
	cut := 0.0
	switch {
	case qv == nil:
	case snap.mean != nil:
		cut = max(centeredFloor, centeredRatio*best)
	default:
		cut = best - rawWindow
	}
	hits := make([]Hit, 0, len(all))
	for _, h := range all {
		if h.Score >= cut || h.exact {
			hits = append(hits, h.Hit)
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].SHA256 < hits[j].SHA256
	})
	hits = oncePerStack(hits)
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	res.Hits = hits
	return res, nil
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

// keywordScore is the fraction of terms found in the lower-case text.
func keywordScore(lower string, terms []string) float64 {
	if len(terms) == 0 {
		return 0
	}
	n := 0
	for _, t := range terms {
		if containsWord(lower, t) {
			n++
		}
	}
	return float64(n) / float64(len(terms))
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
