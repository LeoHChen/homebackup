package api

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/search"
	"github.com/LeoHChen/homebackup/internal/thumbs"
)

// Search is what the API needs for photo search (see package search).
type Search struct {
	Service *search.Service
	// Indexer reports progress. Optional: nil when another process indexes.
	Indexer *search.Indexer
}

// SearchItemJSON is one search result: a file and why it matched.
type SearchItemJSON struct {
	File    FileJSON `json:"file"`
	Caption string   `json:"caption"`
	Tags    []string `json:"tags"`
	Text    string   `json:"text,omitempty"`
	Score   float64  `json:"score"`
	// Copies is how many files have this same content (1 when unique).
	Copies int `json:"copies"`
	// Stack is set when this picture stands for several similar ones taken
	// moments apart; GET /stacks/{id} lists them.
	Stack *StackJSON `json:"stack,omitempty"`
	// Taken is the capture time as the camera's wall clock.
	Taken *time.Time `json:"taken,omitempty"`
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
	it := SearchItemJSON{File: fileJSON(f), Caption: h.Caption, Tags: tags, Text: h.Text, Score: h.Score, Copies: copies, Stack: stackJSON(h.Stack)}
	if it.Stack != nil {
		it.Stack.Cover = false // a result list has one picture per stack anyway
	}
	if !h.Taken.IsZero() {
		t := h.Taken
		it.Taken = &t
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
	h := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, s.auth(fn)) }
	h("GET /api/v1/search", s.search)
	h("GET /api/v1/search/status", s.searchStatus)
	h("GET /api/v1/search/explore", s.searchExplore)
	h("GET /api/v1/stacks/{id}", s.stackMembers)
	h("GET /api/v1/files/{id}/labels", s.fileLabels)
}

// searchStatus serves GET /search/status. It answers on every server, so
// the dashboard can tell "not set up" from "still indexing".
func (s *Server) searchStatus(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"enabled": s.Search != nil}
	if s.Search == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	st, err := s.Search.Service.Index.Stats(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	out["indexed"], out["failed"] = st.Indexed, st.Failed
	if ix := s.Search.Indexer; ix != nil {
		p := ix.Progress()
		out["running"], out["pending"] = p.Running, p.Pending
		if p.LastError != "" {
			out["lastError"] = p.LastError
		}
	}
	tags, err := s.Search.Service.Index.TopTags(r.Context(), 40)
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

// search serves GET /search?q=&limit=&source=.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	if s.Search == nil {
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
	// Ask for more than limit: some hits are files that were deleted since.
	res, err := s.Search.Service.Search(r.Context(), q.Get("q"), limit*2)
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
	shas := make([]string, len(res.Hits))
	for i, h := range res.Hits {
		shas[i] = h.SHA256
	}
	files, err := s.Engine.Catalog.LiveFilesBySHA256(r.Context(), shas)
	if err != nil {
		s.internalError(w, err)
		return
	}
	src := q.Get("source")
	parents := s.parents(r)
	items := make([]SearchItemJSON, 0, min(limit, len(res.Hits)))
	for _, h := range res.Hits {
		if len(items) == limit {
			break
		}
		var f *catalog.File
		copies := 0
		for i := range files[h.SHA256] {
			c := &files[h.SHA256][i]
			if src != "" && c.Source != src {
				continue
			}
			copies++
			if f == nil {
				f = c
			}
		}
		if f == nil || s.livePhotoHalf(r, *f) {
			continue
		}
		it := searchItem(h, *f, copies)
		it.File = parents.fill(it.File)
		items = append(items, it)
	}
	out := map[string]any{"query": q.Get("q"), "mode": res.Mode, "items": items}
	if res.Translated != "" {
		out["translated"] = res.Translated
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
	hits, err := s.Search.Service.Index.WithTag(r.Context(), q.Get("tag"), q.Get("kind"))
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
	all := make([]SearchItemJSON, 0, len(hits))
	for _, h := range hits {
		var f *catalog.File
		copies := 0
		for i := range files[h.SHA256] {
			c := &files[h.SHA256][i]
			if src != "" && c.Source != src {
				continue
			}
			copies++
			if f == nil {
				f = c
			}
		}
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

// stackMembers serves GET /stacks/{id}: the similar pictures of one stack,
// in the order they were taken.
func (s *Server) stackMembers(w http.ResponseWriter, r *http.Request) {
	if s.Search == nil {
		writeError(w, http.StatusNotFound, "not_enabled", "photo search is not set up on this server")
		return
	}
	hits, err := s.Search.Service.Index.StackMembers(r.Context(), r.PathValue("id"))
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
	parents := s.parents(r)
	items := make([]SearchItemJSON, 0, len(hits))
	for _, h := range hits {
		if fs := files[h.SHA256]; len(fs) > 0 {
			it := searchItem(h, fs[0], len(fs))
			it.File = parents.fill(it.File)
			it.Stack = stackJSON(h.Stack) // here the cover flag matters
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
	if s.Search == nil {
		writeError(w, http.StatusNotFound, "not_enabled", "photo search is not set up on this server")
		return
	}
	ov, err := s.Search.Service.Index.Overview(r.Context(), exploreTop)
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
	if s.Search == nil || f.IsDir || f.SHA256 == "" {
		writeError(w, http.StatusNotFound, "not_found", "no description for this file")
		return
	}
	e, found, err := s.Search.Service.Index.Get(r.Context(), f.SHA256)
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
