package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/search"
)

type albumView struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Imported bool   `json:"imported"`
	Count    int    `json:"count"`
	Cover    string `json:"cover,omitempty"`
	items    []*search.Item
}

func (a *albumView) describe() {
	a.Count = len(a.items)
	if a.Count > 0 {
		a.Cover = strconv.FormatInt(a.items[0].File.ID, 10)
	}
}

func (s *Server) albumRoutes(mux *http.ServeMux) {
	h := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, s.auth(s.withPhotoIndex(fn))) }
	h("GET /api/v1/albums", s.readAlbums)
	h("GET /api/v1/albums/{id}", s.readAlbums)
	h("POST /api/v1/albums", s.saveAlbum)
	h("PATCH /api/v1/albums/{id}", s.saveAlbum)
	h("DELETE /api/v1/albums/{id}", s.deleteAlbum)
}

func importedAlbum(title string, items []*search.Item) *albumView {
	return &albumView{ID: "g-" + base64.RawURLEncoding.EncodeToString([]byte(title)), Title: title, Imported: true, items: items}
}

// Resolve catalog memberships against the live, date-ordered library. A video
// added before its Live Photo still arrived now belongs to the paired tile.
func manualAlbumViews(manual []catalog.Album, lib *search.Library) []*albumView {
	albums := make([]*albumView, 0, len(manual))
	byHash := make(map[string][]*albumView)
	for _, a := range manual {
		v := &albumView{ID: strconv.FormatInt(a.ID, 10), Title: a.Title}
		albums = append(albums, v)
		for _, sha := range a.Hashes {
			byHash[sha] = append(byHash[sha], v)
		}
	}
	if len(byHash) == 0 {
		return albums
	}
	for _, it := range lib.Items {
		for _, a := range byHash[it.File.SHA256] {
			a.items = append(a.items, it)
		}
		if it.Live != nil {
			for _, a := range byHash[it.Live.SHA256] {
				if len(a.items) == 0 || a.items[len(a.items)-1] != it {
					a.items = append(a.items, it)
				}
			}
		}
	}
	return albums
}

func (s *Server) readAlbums(w http.ResponseWriter, r *http.Request) {
	lib, ok := s.library(w, r)
	if !ok {
		return
	}
	key := r.PathValue("id")
	albums := []*albumView{}
	if encoded, imported := strings.CutPrefix(key, "g-"); imported {
		name, err := base64.RawURLEncoding.DecodeString(encoded)
		if items := lib.TakeoutAlbums[string(name)]; err == nil && len(items) > 0 {
			albums = append(albums, importedAlbum(string(name), items))
		}
	} else {
		var id int64
		if key != "" {
			var err error
			if id, err = strconv.ParseInt(key, 10, 64); err != nil || id <= 0 {
				writeError(w, http.StatusNotFound, "not_found", "album not found")
				return
			}
		}
		manual, err := s.Engine.Catalog.Albums(r.Context(), id)
		if err != nil {
			s.internalError(w, err)
			return
		}
		albums = manualAlbumViews(manual, lib)
		if key == "" {
			for title, items := range lib.TakeoutAlbums {
				albums = append(albums, importedAlbum(title, items))
			}
		}
	}
	for _, a := range albums {
		a.describe()
	}
	if key == "" {
		sort.Slice(albums, func(i, j int) bool {
			a, b := albums[i], albums[j]
			if a.Title == b.Title {
				return a.ID < b.ID
			}
			return a.Title < b.Title
		})
		writeJSON(w, http.StatusOK, map[string]any{"albums": albums})
		return
	}
	if len(albums) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "album not found")
		return
	}
	limit, offset, ok := pageOf(w, r, 200, 500)
	if !ok {
		return
	}
	a := albums[0]
	start := min(offset, a.Count)
	end := start + min(limit, a.Count-start)
	items := make([]TimelineItemJSON, 0, end-start)
	for _, it := range a.items[start:end] {
		items = append(items, timelineItem(it))
	}
	writeJSON(w, http.StatusOK, map[string]any{"album": a, "items": items})
}

func editableAlbumID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	key := r.PathValue("id")
	if strings.HasPrefix(key, "g-") {
		writeError(w, http.StatusForbidden, "read_only", "Google Takeout albums are read-only")
		return 0, false
	}
	id, err := strconv.ParseInt(key, 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "album not found")
		return 0, false
	}
	return id, true
}

func (s *Server) saveAlbum(w http.ResponseWriter, r *http.Request) {
	lib, ok := s.library(w, r)
	if !ok {
		return
	}
	var id int64
	if r.Method == http.MethodPatch {
		if id, ok = editableAlbumID(w, r); !ok {
			return
		}
	}
	var req struct {
		Title  *string  `json:"title"`
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid album request")
		return
	}
	if req.Title != nil {
		*req.Title = strings.TrimSpace(*req.Title)
	}
	if (id == 0 && req.Title == nil) || (req.Title != nil && (*req.Title == "" || len(*req.Title) > 200)) {
		writeError(w, http.StatusBadRequest, "bad_request", "use an album title of 1 to 200 bytes")
		return
	}
	if len(req.Add)+len(req.Remove) > 2000 || (id == 0 && len(req.Remove) > 0) {
		writeError(w, http.StatusBadRequest, "bad_request", "send up to 2000 photos and only remove from an existing album")
		return
	}
	hashes := func(ids []string, remove bool) ([]string, bool) {
		out := make([]string, 0, len(ids))
		for _, v := range ids {
			n, err := strconv.ParseInt(v, 10, 64)
			it := lib.ByFile(catalog.File{ID: n})
			if err != nil || it == nil {
				writeError(w, http.StatusBadRequest, "bad_request", "choose photos and videos that are still in the library")
				return nil, false
			}
			out = append(out, it.File.SHA256)
			if remove && it.Live != nil {
				out = append(out, it.Live.SHA256)
			}
		}
		return out, true
	}
	add, ok := hashes(req.Add, false)
	if !ok {
		return
	}
	remove, ok := hashes(req.Remove, true)
	if !ok {
		return
	}
	saved, err := s.Engine.Catalog.SaveAlbum(r.Context(), id, req.Title, add, remove)
	if errors.Is(err, catalog.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "album not found")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]string{"id": strconv.FormatInt(saved, 10)})
}

func (s *Server) deleteAlbum(w http.ResponseWriter, r *http.Request) {
	id, ok := editableAlbumID(w, r)
	if !ok {
		return
	}
	err := s.Engine.Catalog.DeleteAlbum(r.Context(), id)
	if errors.Is(err, catalog.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "album not found")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
