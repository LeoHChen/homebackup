package api

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/search"
	"github.com/LeoHChen/homebackup/internal/thumbs"
)

// Search is what the API needs for photo search (see package search).
type Search struct {
	Service *search.Service
	Browser *search.Browser
	// Indexer reports progress. Optional: nil when another process indexes.
	Indexer *search.Indexer
}

// browseLibrary reads the daemon's published view. Standalone users without
// a refresh worker read the current library directly.
func (p *Search) browseLibrary(ctx context.Context) (*search.Library, error) {
	if p.Browser != nil {
		return p.Browser.Library(), nil
	}
	return p.Service.Library(ctx)
}

func (s *Server) photoSearch() *Search {
	if s.Search == nil {
		return nil
	}
	return s.Search()
}

// withPhotoIndex keeps photo requests out of the database until startup
// finishes. When search is disabled, each endpoint keeps its usual response.
func (s *Server) withPhotoIndex(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		photos := s.photoSearch()
		if s.Search != nil && photos == nil {
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusServiceUnavailable, "busy", "the photo index is loading; try again in a moment")
			return
		}
		if photos != nil && photos.Browser != nil && r.Method == http.MethodGet {
			r = r.WithContext(photos.Browser.ReadContext(r.Context()))
		}
		next(w, r)
	}
}

// SearchItemJSON is one search result: a file and why it matched.
type SearchItemJSON struct {
	File    FileJSON `json:"file"`
	Caption string   `json:"caption"`
	Tags    []string `json:"tags"`
	Text    string   `json:"text,omitempty"`
	Score   float64  `json:"score"`
	// Copies is how many files have this same content (1 when unique).
	Copies int    `json:"copies"`
	Rating string `json:"rating,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Stack is set when this picture stands for several similar ones taken
	// moments apart; GET /stacks/{id} lists them.
	Stack *StackJSON `json:"stack,omitempty"`
	// Taken is the capture time as the wall clock where it was taken
	// ("2024-05-14T10:22:33", no zone).
	Taken string `json:"taken,omitempty"`
	// Place is where it was taken, such as "Kyoto, Japan".
	Place string `json:"place,omitempty"`
}

// UnderstoodJSON is what a search request was taken to mean.
type UnderstoodJSON struct {
	// Queries describe what the pictures show; empty when the request was
	// only about time, kind, or camera.
	Queries  []string `json:"queries"`
	Excluded []string `json:"excluded,omitempty"`
	// When says which dates were asked for, in words.
	When string `json:"when,omitempty"`
	// From and To are those dates (To is the day after the last).
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Media  string `json:"media,omitempty"`
	Camera string `json:"camera,omitempty"`
	// Place is where the pictures were to be taken, such as "Kyoto, Japan".
	Place string `json:"place,omitempty"`
	// People are the people the pictures were to show, by name.
	People []string `json:"people,omitempty"`
	// Sort is "relevance", "newest", or "oldest": the order of the items.
	Sort string `json:"sort"`
	// Smart is true when the model read the request, false when rules did.
	Smart bool `json:"smart"`
	// Ask is a question back to the user, with requests they might have
	// meant as Options.
	Ask     string   `json:"ask,omitempty"`
	Options []string `json:"options,omitempty"`
}

func understood(p search.Plan, mode string) UnderstoodJSON {
	u := UnderstoodJSON{Excluded: p.Excluded, Queries: p.Queries, When: p.When(), Media: p.Media, Camera: p.Camera, People: p.People, Sort: p.Sort, Smart: p.Smart, Ask: p.Ask, Options: p.Options}
	if u.Queries == nil {
		u.Queries = []string{}
	}
	if p.Area != nil {
		u.Place = p.Area.Label
	}
	if u.Sort == "" {
		u.Sort = "relevance"
		if mode == "browse" {
			u.Sort = "newest"
		}
	}
	if !p.From.IsZero() {
		u.From = p.From.Format("2006-01-02")
	}
	if !p.To.IsZero() {
		u.To = p.To.Format("2006-01-02")
	}
	return u
}

// StackJSON says which stack of similar pictures a file is in.
type StackJSON struct {
	ID    string `json:"id"`
	Count int    `json:"count"`
	// Cover marks the picture to show for the stack (in folder listings,
	// which hold every member).
	Cover bool `json:"cover,omitempty"`
}

func stackJSON(r *search.StackRef) *StackJSON {
	if r == nil {
		return nil
	}
	return &StackJSON{ID: r.ID, Count: r.Count, Cover: r.Cover}
}

func searchItem(h search.Hit, f catalog.File, copies int) SearchItemJSON {
	tags := h.Tags
	if tags == nil {
		tags = []string{}
	}
	it := SearchItemJSON{File: fileJSON(f), Caption: h.Caption, Tags: tags, Text: h.Text, Score: h.Score, Copies: copies, Stack: stackJSON(h.Stack), Place: h.Place}
	if it.Stack != nil {
		it.Stack.Cover = false // a result list has one picture per stack anyway
	}
	if !h.Taken.IsZero() {
		it.Taken = h.Taken.Format(wallTime)
	}
	return it
}

// LabelsJSON is the description of one photo or video.
type LabelsJSON struct {
	Caption string   `json:"caption"`
	Tags    []string `json:"tags"`
	Text    string   `json:"text,omitempty"`
	Kind    string   `json:"kind,omitempty"`
}

func (s *Server) searchRoutes(mux *http.ServeMux) {
	h := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, s.auth(s.withPhotoIndex(fn))) }
	h("GET /api/v1/search", s.search)
	h("PUT /api/v1/search/feedback/{id}", s.rateSearch)
	h("GET /api/v1/search/feedback", s.exportSearchFeedback)
	h("GET /api/v1/search/status", s.searchStatus)
	h("GET /api/v1/search/usage", s.modelUsage)
	h("GET /api/v1/search/explore", s.searchExplore)
	h("GET /api/v1/stacks/{id}", s.stackMembers)
	h("GET /api/v1/files/{id}/labels", s.fileLabels)
}

func (s *Server) modelUsage(w http.ResponseWriter, r *http.Request) {
	photos := s.photoSearch()
	if photos == nil {
		writeError(w, http.StatusNotFound, "not_enabled", "photo search is not set up on this server")
		return
	}
	report, err := photos.Service.Index.ModelUsage(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, report)
}

// searchStatus serves GET /search/status. It answers on every server, so
// the dashboard can tell "not set up" from "still indexing".
func (s *Server) searchStatus(w http.ResponseWriter, r *http.Request) {
	photos := s.photoSearch()
	out := map[string]any{"enabled": photos != nil}
	if photos == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	st, err := photos.Service.Index.Stats(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	out["indexed"], out["failed"] = st.Indexed, st.Failed
	if ix := photos.Indexer; ix != nil {
		p := ix.Progress()
		out["running"], out["pending"] = p.Running, p.Pending
		if p.LastError != "" {
			out["lastError"] = p.LastError
		}
		if ix.Pictures != nil {
			out["picturesLeft"] = ix.PicturesLeft()
		}
	}
	tags, err := photos.Service.Index.TopTags(r.Context(), 40)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if tags == nil {
		tags = []search.TagCount{}
	}
	out["topTags"] = tags
	writeJSON(w, http.StatusOK, out)
}

const (
	defaultSearchLimit = 60
	maxSearchLimit     = 300
)

// search serves GET /search?q=&limit=&source=&sort=&plain=.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	photos := s.photoSearch()
	if photos == nil {
		writeError(w, http.StatusNotFound, "not_enabled", "photo search is not set up on this server")
		return
	}
	q := r.URL.Query()
	limit := defaultSearchLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be a positive number")
			return
		}
		limit = min(n, maxSearchLimit)
	}
	if q.Get("q") == "" && (q.Get("tag") != "" || q.Get("kind") != "") {
		s.browseTag(w, r, limit)
		return
	}
	offset := 0
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, 400, "bad_request", "offset must not be negative")
			return
		}
		offset = n
	}
	if id := q.Get("page"); id != "" {
		s.continueSearch(w, r, id, offset, limit)
		return
	}
	opt := search.Options{KeepStackMembers: true, Plain: q.Get("plain") != ""}
	switch v := q.Get("sort"); v {
	case "", "relevance", "newest", "oldest":
		opt.Sort = v
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "sort must be relevance, newest, or oldest")
		return
	}
	ctx, trace := search.TraceModelCalls(r.Context())
	res, err := photos.Service.Search(ctx, q.Get("q"), opt)
	if errors.Is(err, search.ErrEmptyQuery) {
		writeError(w, http.StatusBadRequest, "bad_request", "q is required")
		return
	}
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		s.internalError(w, err)
		return
	}
	lib, err := photos.Service.Library(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	src := q.Get("source")
	var copies map[string][]catalog.File
	if src != "" || lib == nil {
		shas := make([]string, len(res.Hits))
		for i, h := range res.Hits {
			shas[i] = h.SHA256
		}
		copies, err = s.Engine.Catalog.LiveFilesBySHA256(r.Context(), shas)
		if err != nil {
			s.internalError(w, err)
			return
		}
	}
	bySHA, hidden, err := s.searchVotes(r, q.Get("q"))
	if err != nil {
		s.internalError(w, err)
		return
	}
	relevance := res.Plan.Sort == "" && (res.Mode != "browse" || opt.Sort == "relevance")
	if relevance && len(bySHA) > 0 {
		sort.SliceStable(res.Hits, func(i, j int) bool {
			return bySHA[res.Hits[i].SHA256].Rating == "good" && bySHA[res.Hits[j].SHA256].Rating != "good"
		})
	}
	hiddenInStack := map[string]int{}
	if lib != nil {
		for sha, vote := range bySHA {
			if vote.Rating == "bad" {
				if it := lib.BySHA(sha); it != nil && it.Stack != nil {
					hiddenInStack[it.Stack.ID]++
				}
			}
		}
	}
	all := make([]SearchItemJSON, 0, len(res.Hits))
	stacks := map[string]bool{}
	for _, h := range res.Hits {
		if bySHA[h.SHA256].Rating == "bad" || (h.Stack != nil && stacks[h.Stack.ID]) {
			continue
		}
		var f *catalog.File
		var count int
		if copies == nil {
			if it := lib.BySHA(h.SHA256); it != nil {
				f, count = &it.File, it.Copies
			}
		} else {
			f, count = shown(lib, copies[h.SHA256], src)
			if f != nil && s.livePhotoHalf(r, *f) {
				continue
			}
		}
		if f == nil {
			continue
		}
		if h.Stack != nil {
			stacks[h.Stack.ID] = true
		}
		it := searchItem(h, *f, count)
		if it.Stack != nil {
			it.Stack.Count -= hiddenInStack[it.Stack.ID]
			if it.Stack.Count < 2 {
				it.Stack = nil
			}
		}
		review := bySHA[h.SHA256]
		it.Rating, it.Reason = review.Rating, review.Reason
		all = append(all, it)
	}
	items := s.searchPage(r, all, offset, limit)
	out := map[string]any{"query": q.Get("q"), "mode": res.Mode, "items": items, "offset": offset, "total": len(all), "hidden": hidden, "modelCalls": trace.Calls(), "understood": understood(res.Plan, res.Mode)}
	if offset < len(all) && len(items) < len(all)-offset {
		out["page"] = s.pages.keep(q.Get("q"), all)
	}
	if res.Translated != "" {
		out["translated"] = res.Translated
	}
	if res.CanThink {
		// The model has not read this request yet: the same search without
		// plain=1 asks it, which takes a few seconds.
		out["canThink"] = true
	}
	writeJSON(w, http.StatusOK, out)
}

// browseTag serves GET /search?tag=&kind=&limit=&offset=: every picture
// with exactly that tag (or of that kind), newest path first. Photo folders
// are named by date, so this is close to newest picture first.
func (s *Server) browseTag(w http.ResponseWriter, r *http.Request, limit int) {
	q := r.URL.Query()
	offset := 0
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "offset must not be negative")
			return
		}
		offset = n
	}
	hits, err := s.photoSearch().Service.Index.WithTag(r.Context(), q.Get("tag"), q.Get("kind"))
	if err != nil {
		s.internalError(w, err)
		return
	}
	shas := make([]string, len(hits))
	for i, h := range hits {
		shas[i] = h.SHA256
	}
	files, err := s.Engine.Catalog.LiveFilesBySHA256(r.Context(), shas)
	if err != nil {
		s.internalError(w, err)
		return
	}
	src := q.Get("source")
	lib, _ := s.photoSearch().Service.Library(r.Context())
	all := make([]SearchItemJSON, 0, len(hits))
	for _, h := range hits {
		f, copies := shown(lib, files[h.SHA256], src)
		if f == nil || s.livePhotoHalf(r, *f) {
			continue
		}
		all = append(all, searchItem(h, *f, copies))
	}
	sort.Slice(all, func(i, j int) bool { return all[i].File.Path > all[j].File.Path })
	total := len(all)
	all = all[min(offset, total):]
	if len(all) > limit {
		all = all[:limit]
	}
	parents := s.parents(r)
	for i := range all {
		all[i].File = parents.fill(all[i].File)
	}
	writeJSON(w, http.StatusOK, map[string]any{"mode": "tag", "tag": q.Get("tag"), "kind": q.Get("kind"), "total": total, "offset": offset, "items": all})
}

// shown picks which of the copies of one picture to show, and counts them:
// the copy the timeline shows when it is among them, else the first. With
// src only copies in that source count.
func shown(lib *search.Library, copies []catalog.File, src string) (*catalog.File, int) {
	var f *catalog.File
	n := 0
	for i := range copies {
		c := &copies[i]
		if src != "" && c.Source != src {
			continue
		}
		n++
		if f == nil {
			f = c
		}
		if lib != nil {
			if it := lib.BySHA(c.SHA256); it != nil && it.File.ID == c.ID {
				f = c
			}
		}
	}
	return f, n
}

// stackMembers serves GET /stacks/{id}: the similar pictures of one stack,
// in the order they were taken.
func (s *Server) stackMembers(w http.ResponseWriter, r *http.Request) {
	photos := s.photoSearch()
	if photos == nil {
		writeError(w, http.StatusNotFound, "not_enabled", "photo search is not set up on this server")
		return
	}
	hits, err := photos.Service.Index.StackMembers(r.Context(), r.PathValue("id"))
	if err != nil {
		s.internalError(w, err)
		return
	}
	if query := r.URL.Query().Get("q"); query != "" {
		votes, err := s.Engine.Catalog.SearchFeedback(r.Context(), query)
		if err != nil {
			s.internalError(w, err)
			return
		}
		hidden := make(map[string]bool, len(votes))
		for _, v := range votes {
			if v.Rating == "bad" {
				hidden[v.SHA256] = true
			}
		}
		visible := make([]search.Hit, 0, len(hits))
		for _, hit := range hits {
			if !hidden[hit.SHA256] {
				visible = append(visible, hit)
			}
		}
		hits = visible
	}
	shas := make([]string, len(hits))
	for i, h := range hits {
		shas[i] = h.SHA256
	}
	files, err := s.Engine.Catalog.LiveFilesBySHA256(r.Context(), shas)
	if err != nil {
		s.internalError(w, err)
		return
	}
	parents := s.parents(r)
	lib, err := photos.Service.Library(r.Context())
	var views *search.PhotoCollections
	if r.URL.Query().Get("collection") == "timeline" {
		if err != nil {
			s.internalError(w, err)
			return
		}
		views, err = photos.Service.Collections(r.Context(), lib)
		if err != nil {
			s.internalError(w, err)
			return
		}
	}
	items := make([]SearchItemJSON, 0, len(hits))
	for _, h := range hits {
		if f, n := shown(lib, files[h.SHA256], ""); f != nil {
			it := searchItem(h, *f, n)
			it.File = parents.fill(it.File)
			it.Stack = stackJSON(h.Stack) // here the cover flag matters
			if views != nil {
				member := lib.ByFile(*f)
				if member == nil || views.Archived(member) {
					continue
				}
				it.Stack = stackJSON(views.TimelineStack(member))
			}
			items = append(items, it)
		}
	}
	if len(items) == 0 {
		// Stacks are rebuilt as pictures arrive, so an old ID can be gone.
		writeError(w, http.StatusNotFound, "not_found", "these pictures are no longer grouped; reload the page")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// livePhotoHalf reports whether f is the video half of a Live Photo: a
// video with a photo of the same name beside it. The photo stands for
// both, so the video is not a result of its own. (It can have a
// description from a time when the two were in different folders.)
func (s *Server) livePhotoHalf(r *http.Request, f catalog.File) bool {
	if thumbs.Kind(f.Name()) != "video" {
		return false
	}
	sibs, err := s.Engine.Catalog.LiveSiblings(r.Context(), f.Source, f.Path)
	if err != nil {
		return false
	}
	for _, sib := range sibs {
		if thumbs.Kind(sib.Name()) == "photo" {
			return true
		}
	}
	return false
}

// ExploreTagJSON is one tile on the Explore page.
type ExploreTagJSON struct {
	Tag   string    `json:"tag"`
	Count int       `json:"count"`
	Cover *FileJSON `json:"cover,omitempty"`
}

// ExploreGroupJSON is one row of tiles: a category of tags.
type ExploreGroupJSON struct {
	Category string           `json:"category"`
	Tags     []ExploreTagJSON `json:"tags"`
}

const (
	exploreWords   = 150 // words in the cloud
	exploreTop     = 300 // tags considered for the groups
	exploreTiles   = 18  // tiles per group
	exploreMinTile = 3   // a tag on fewer pictures is not worth a tile
)

// searchExplore serves GET /search/explore: what is in the library, as a
// word cloud and as groups of tags with a cover picture each.
func (s *Server) searchExplore(w http.ResponseWriter, r *http.Request) {
	photos := s.photoSearch()
	if photos == nil {
		writeError(w, http.StatusNotFound, "not_enabled", "photo search is not set up on this server")
		return
	}
	ov, err := photos.Service.Index.Overview(r.Context(), exploreTop)
	if err != nil {
		s.internalError(w, err)
		return
	}
	// Which tags get a tile, then one lookup for all their covers.
	byCat := map[string][]search.TagInfo{}
	var covers []string
	for _, t := range ov.Tags {
		c := t.Category
		if c == "" || c == "other" || t.Count < exploreMinTile || len(byCat[c]) >= exploreTiles {
			continue
		}
		byCat[c] = append(byCat[c], t)
		covers = append(covers, t.Covers...)
	}
	for _, k := range ov.Kinds {
		covers = append(covers, k.Covers...)
	}
	files, err := s.Engine.Catalog.LiveFilesBySHA256(r.Context(), covers)
	if err != nil {
		s.internalError(w, err)
		return
	}
	cover := func(shas []string) *FileJSON {
		for _, sha := range shas {
			if fs := files[sha]; len(fs) > 0 {
				j := fileJSON(fs[0])
				return &j
			}
		}
		return nil
	}
	words := make([]search.TagCount, 0, exploreWords)
	for _, t := range ov.Tags[:min(len(ov.Tags), exploreWords)] {
		words = append(words, search.TagCount{Tag: t.Tag, Count: t.Count})
	}
	groups := []ExploreGroupJSON{}
	for _, c := range search.Categories {
		if len(byCat[c]) == 0 {
			continue
		}
		g := ExploreGroupJSON{Category: c}
		for _, t := range byCat[c] {
			g.Tags = append(g.Tags, ExploreTagJSON{Tag: t.Tag, Count: t.Count, Cover: cover(t.Covers)})
		}
		groups = append(groups, g)
	}
	kinds := []map[string]any{}
	for _, k := range ov.Kinds {
		kinds = append(kinds, map[string]any{"kind": k.Kind, "count": k.Count, "cover": cover(k.Covers)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"indexed": ov.Indexed, "words": words, "groups": groups, "kinds": kinds})
}

// fileLabels serves GET /files/{id}/labels: the description of one file,
// or 404 when it has none (yet).
func (s *Server) fileLabels(w http.ResponseWriter, r *http.Request) {
	f, ok := s.fileByPathID(w, r)
	if !ok {
		return
	}
	photos := s.photoSearch()
	if photos == nil || f.IsDir || f.SHA256 == "" {
		writeError(w, http.StatusNotFound, "not_found", "no description for this file")
		return
	}
	e, found, err := photos.Service.Index.Get(r.Context(), f.SHA256)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "no description for this file")
		return
	}
	tags := e.Tags
	if tags == nil {
		tags = []string{}
	}
	writeJSON(w, http.StatusOK, LabelsJSON{Caption: e.Caption, Tags: tags, Text: e.Text, Kind: e.Kind})
}
