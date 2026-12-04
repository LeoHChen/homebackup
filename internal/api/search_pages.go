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
	created time.Time
	items   []SearchItemJSON
}

type searchPages struct {
	mu    sync.Mutex
	pages []searchSnapshot
}

func (s *searchPages) keep(items []SearchItemJSON) string {
	var token [16]byte
	rand.Read(token[:])
	id := hex.EncodeToString(token[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pages) >= 6 {
		s.pages = append([]searchSnapshot(nil), s.pages[1:]...)
	}
	s.pages = append(s.pages, searchSnapshot{id, time.Now(), items})
	return id
}

func (s *searchPages) get(id string) ([]SearchItemJSON, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.pages {
		if p.id == id && time.Since(p.created) < 30*time.Minute {
			return p.items, true
		}
	}
	return nil, false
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
