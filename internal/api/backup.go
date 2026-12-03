package api

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/search"
)

// What a phone asks before and after backing up its photos.
//
// POST /backup/known spares it work: for a photo's name, size, and capture
// time it says whether the server has that very file already, so the phone
// need not fetch the original from iCloud only to find that out.
//
// POST /backup/check is what "safe to delete from this phone" rests on: for
// fingerprints (SHA-256) the phone computed from its originals, it says
// which the server holds right now, in a place that keeps its files, with
// the file on disk at its full size.

const maxBackupItems = 2000

func (s *Server) backupRoutes(mux *http.ServeMux) {
	h := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, s.auth(fn)) }
	h("POST /api/v1/backup/known", s.backupKnown)
	h("POST /api/v1/backup/check", s.backupCheck)
}

// heldFiles remembers the files in sources that keep them, by name and
// size, until the catalog changes.
type heldFiles struct {
	mu     sync.Mutex
	seq    int64
	loaded bool
	byName map[string][]catalog.File
}

func nameKey(name string, size int64) string {
	return strings.ToLower(name) + "\x00" + strconv.FormatInt(size, 10)
}

func (h *heldFiles) get(r *http.Request, s *Server) (map[string][]catalog.File, error) {
	seq, err := s.Engine.Catalog.LatestSeq(r.Context())
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.loaded && h.seq == seq {
		return h.byName, nil
	}
	files, err := s.Engine.Catalog.LiveFiles(r.Context())
	if err != nil {
		return nil, err
	}
	by := map[string][]catalog.File{}
	for _, f := range files {
		if f.IsDir || f.SHA256 == "" {
			continue
		}
		if _, held, err := s.heldIn(r, f); err != nil {
			return nil, err
		} else if held {
			k := nameKey(f.Name(), f.Size)
			by[k] = append(by[k], f)
		}
	}
	h.byName, h.seq, h.loaded = by, seq, true
	return by, nil
}

// heldIn reports whether a file is in a source that keeps its files, and
// the source's type.
func (s *Server) heldIn(_ *http.Request, f catalog.File) (string, bool, error) {
	typ, ok := s.Engine.SourceType(f.Source)
	return typ, ok && s.Engine.Keeps(typ), nil
}

func near(a, b time.Time, within time.Duration) bool {
	d := a.Sub(b)
	return d <= within && d >= -within
}

// sameMoment reports whether a file on the server was taken at the instant
// a phone gives for one of its photos.
func sameMoment(f catalog.File, typ string, lib *search.Library, taken time.Time) bool {
	const slack = 2 * time.Second
	if (typ == "device-upload" || typ == "gphotos-takeout") && near(f.Modified, taken, slack) {
		return true // these sources set the file time to the capture time
	}
	if lib == nil {
		return false
	}
	it := lib.ByFile(f)
	if it == nil || it.Meta == nil || it.DateFrom != search.DateFromFile {
		return false
	}
	if it.Meta.HasZone {
		return near(it.Taken.Add(-time.Duration(it.Meta.ZoneMin)*time.Minute), taken, slack)
	}
	// The file gives the wall clock where it was taken but not the zone:
	// it is the same instant in some zone when the difference is a whole
	// number of quarter hours, at most 14 hours.
	d := it.Taken.Sub(taken.UTC())
	if d < 0 {
		d = -d
	}
	rest := d % (15 * time.Minute)
	return d <= 14*time.Hour+slack && (rest <= slack || rest >= 15*time.Minute-slack)
}

// backupKnown serves POST /backup/known.
func (s *Server) backupKnown(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Items []struct {
			Name  string    `json:"name"`
			Size  int64     `json:"size"`
			Taken time.Time `json:"taken"`
		} `json:"items"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || len(req.Items) > maxBackupItems {
		writeError(w, http.StatusBadRequest, "bad_request", "send {\"items\": [{name, size, taken}]} with at most 2000 items")
		return
	}
	by, err := s.held.get(r, s)
	if err != nil {
		s.internalError(w, err)
		return
	}
	var lib *search.Library
	// During startup we can still match sources with reliable capture times.
	// The phone fingerprints any originals it does not match here.
	if photos := s.photoSearch(); photos != nil {
		if lib, err = photos.Service.Library(r.Context()); err != nil {
			s.internalError(w, err)
			return
		}
	}
	type known struct {
		SHA256 string `json:"sha256"`
		File   string `json:"file"`
	}
	out := make([]*known, len(req.Items))
	for i, it := range req.Items {
		if it.Name == "" || it.Size <= 0 || it.Taken.IsZero() {
			continue
		}
		for _, f := range by[nameKey(it.Name, it.Size)] {
			typ, _ := s.Engine.SourceType(f.Source)
			if sameMoment(f, typ, lib, it.Taken) {
				out[i] = &known{SHA256: f.SHA256, File: fileJSON(f).ID}
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"known": out})
}

// backupCheck serves POST /backup/check.
func (s *Server) backupCheck(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SHA256 []string `json:"sha256"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || len(req.SHA256) > maxBackupItems {
		writeError(w, http.StatusBadRequest, "bad_request", "send {\"sha256\": [...]} with at most 2000 fingerprints")
		return
	}
	for _, h := range req.SHA256 {
		if !sha256Hex.MatchString(h) {
			writeError(w, http.StatusBadRequest, "bad_request", "sha256 must be lowercase hex SHA-256 fingerprints")
			return
		}
	}
	files, err := s.Engine.Catalog.LiveFilesBySHA256(r.Context(), req.SHA256)
	if err != nil {
		s.internalError(w, err)
		return
	}
	held, missing := []string{}, []string{}
	for _, h := range req.SHA256 {
		ok := false
		for _, f := range files[h] {
			if _, keeps, _ := s.heldIn(r, f); !keeps {
				continue
			}
			p, err := s.Engine.Store.DataPath(f.Source, f.Path)
			if err != nil {
				continue
			}
			if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Size() == f.Size {
				ok = true
				break
			}
		}
		if ok {
			held = append(held, h)
		} else {
			missing = append(missing, h)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"held": held, "missing": missing})
}
