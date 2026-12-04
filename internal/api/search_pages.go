package api

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sync"
	"time"
)

// Keep a short, bounded history so Show more never consults the model again
// or interleaves pages from differently interpreted versions of a request.
type searchSnapshot struct {
	id      string
	query   string
	created time.Time
	items   []SearchItemJSON
}

type searchPages struct {
	mu    sync.Mutex
	pages []searchSnapshot
}

func (s *searchPages) keep(query string, items []SearchItemJSON) string {
	var token [16]byte
	rand.Read(token[:])
	id := hex.EncodeToString(token[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pages) >= 6 {
		s.pages = append([]searchSnapshot(nil), s.pages[1:]...)
	}
	s.pages = append(s.pages, searchSnapshot{id: id, query: query, created: time.Now(), items: items})
	return id
}

func (s *searchPages) get(id string) (searchSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.pages {
		if p.id == id && time.Since(p.created) < 30*time.Minute {
			return p, true
		}
	}
	return searchSnapshot{}, false
}

func (s *Server) searchPage(r *http.Request, all []SearchItemJSON, offset, limit int) []SearchItemJSON {
	from := min(offset, len(all))
	page := all[from : from+min(limit, len(all)-from)]
	items := make([]SearchItemJSON, len(page))
	parents := s.parents(r)
	for i, it := range page {
		it.File = parents.fill(it.File)
		items[i] = it
	}
	return items
}

func (s *Server) continueSearch(w http.ResponseWriter, r *http.Request, id string, offset, limit int) {
	snapshot, ok := s.pages.get(id)
	if !ok {
		writeError(w, 410, "expired", "these results expired; repeat the search")
		return
	}
	votes, hidden, err := s.searchVotes(r, snapshot.query)
	if err != nil {
		s.internalError(w, err)
		return
	}
	// The last fetched ID is a stable boundary even if that photo has
	// since been hidden. Older clients can still use visible offsets.
	all := make([]SearchItemJSON, 0, len(snapshot.items))
	after := r.URL.Query().Get("after")
	found := after == ""
	for _, it := range snapshot.items {
		if votes[it.File.SHA256].Rating != "bad" {
			it.Rating = votes[it.File.SHA256].Rating
			all = append(all, it)
		}
		if it.File.ID == after {
			found = true
			offset = len(all)
		}
	}
	if !found {
		writeError(w, http.StatusBadRequest, "bad_request", "after must be a file in this saved search")
		return
	}
	writeJSON(w, 200, map[string]any{"items": s.searchPage(r, all, offset, limit), "total": len(all), "offset": offset, "page": id, "hidden": hidden})
}
