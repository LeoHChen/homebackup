package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/search"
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
		if f == nil {
			continue
		}
		tags := h.Tags
		if tags == nil {
			tags = []string{}
		}
		items = append(items, SearchItemJSON{
			File: parents.fill(fileJSON(*f)), Caption: h.Caption, Tags: tags, Text: h.Text, Score: h.Score, Copies: copies,
		})
	}
	out := map[string]any{"query": q.Get("q"), "mode": res.Mode, "items": items}
	if res.Translated != "" {
		out["translated"] = res.Translated
	}
	writeJSON(w, http.StatusOK, out)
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
