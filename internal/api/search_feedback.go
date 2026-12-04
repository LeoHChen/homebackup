package api

import (
	"encoding/json"
	"net/http"
	"strconv"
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

// hiddenSearchResult lets an owner edit the reason or undo a vote after
// the result is gone. It contains no thumbnail or original-media URL.
type hiddenSearchResult struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
	Label  string `json:"label"`
	Reason string `json:"reason,omitempty"`
	Rank   int    `json:"rank,omitempty"`
	Mode   string `json:"mode,omitempty"`
}

func (s *Server) searchVotes(r *http.Request, query string) (map[string]catalog.SearchFeedback, []hiddenSearchResult, error) {
	rows, err := s.Engine.Catalog.SearchFeedback(r.Context(), query)
	if err != nil {
		return nil, nil, err
	}
	bySHA := make(map[string]catalog.SearchFeedback, len(rows))
	var poor []string
	for _, v := range rows {
		bySHA[v.SHA256] = v
		if v.Rating == "bad" {
			poor = append(poor, v.SHA256)
		}
	}
	files, err := s.Engine.Catalog.LiveFilesBySHA256(r.Context(), poor)
	if err != nil {
		return nil, nil, err
	}
	hidden := make([]hiddenSearchResult, 0, len(poor))
	for _, sha := range poor {
		if len(files[sha]) == 0 {
			continue
		}
		f := files[sha][0]
		v := bySHA[sha]
		label := v.Caption
		if label == "" {
			label = f.Name()
		}
		hidden = append(hidden, hiddenSearchResult{ID: strconv.FormatInt(f.ID, 10), SHA256: sha, Label: label, Reason: v.Reason, Rank: v.Rank, Mode: v.Mode})
	}
	return bySHA, hidden, nil
}
