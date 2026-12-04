package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/LeoHChen/homebackup/internal/catalog"
)

// Paired owner clients can edit their private judgments. Guest shares have separate routes.
func (s *Server) rateSearch(w http.ResponseWriter, r *http.Request) {
	var v struct {
		Query, Reason, Mode string
		Rating              *string
		Rank                int
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&v) != nil {
		writeError(w, 400, "bad_request", "invalid search feedback")
		return
	}
	v.Query = strings.TrimSpace(v.Query)
	if v.Query == "" || len(v.Query) > 4096 || v.Rank < 0 || v.Rating == nil || (*v.Rating != "" && *v.Rating != "good" && *v.Rating != "bad") {
		writeError(w, 400, "bad_request", "provide a query and a valid rating")
		return
	}
	switch v.Reason {
	case "", "excluded-subject", "missing-subject", "wrong-caption", "other":
	default:
		writeError(w, 400, "bad_request", "invalid feedback reason")
		return
	}
	if *v.Rating != "bad" && v.Reason != "" {
		writeError(w, 400, "bad_request", "reasons apply to poor matches")
		return
	}
	switch v.Mode {
	case "", "semantic", "keyword", "browse":
	default:
		writeError(w, 400, "bad_request", "invalid search mode")
		return
	}
	f, ok := s.fileByPathID(w, r)
	if !ok {
		return
	}
	photos := s.photoSearch()
	if photos == nil {
		writeError(w, 404, "not_enabled", "photo search is not set up")
		return
	}
	ex := catalog.SearchFeedback{Query: v.Query, SHA256: f.SHA256, Rating: *v.Rating, Reason: v.Reason, Rank: v.Rank, Mode: v.Mode, Version: s.Version}
	if *v.Rating != "" {
		entry, found, err := photos.Service.Index.Get(r.Context(), f.SHA256)
		if err != nil {
			s.internalError(w, err)
			return
		}
		if !found || f.DeletedAt != nil {
			writeError(w, 404, "not_found", "search result is unavailable")
			return
		}
		ex.Caption, ex.Tags, ex.VisionModel, ex.EmbedModel = entry.Caption, entry.Tags, entry.VisionModel, entry.EmbedModel
	}
	if err := s.Engine.Catalog.SetSearchFeedback(r.Context(), ex); err != nil {
		s.internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) exportSearchFeedback(w http.ResponseWriter, r *http.Request) {
	examples, err := s.Engine.Catalog.SearchFeedback(r.Context(), "")
	if err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="search-feedback.jsonl"`)
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	for _, v := range examples {
		if enc.Encode(v) != nil {
			return
		}
	}
}
