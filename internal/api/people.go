package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/image/draw"

	"github.com/LeoHChen/homebackup/internal/search"
	"github.com/LeoHChen/homebackup/internal/thumbs"
)

// People: the faces in the pictures, grouped into persons that the owner
// names.

// FaceRefJSON names a face: the file it is in and the face itself. Its
// picture is GET /files/{file}/faces/{face}.
type FaceRefJSON struct {
	File string `json:"file"`
	Face string `json:"face"`
}

// PersonJSON is one person.
type PersonJSON struct {
	ID string `json:"id"`
	// Name is empty until the owner gives one.
	Name   string `json:"name"`
	Hidden bool   `json:"hidden,omitempty"`
	// Pictures is how many pictures the person is in.
	Pictures int `json:"pictures"`
	// Cover is the face that stands for the person.
	Cover *FaceRefJSON `json:"cover,omitempty"`
	// First and Last are when the oldest and the newest of the pictures
	// were taken.
	First string `json:"first,omitempty"`
	Last  string `json:"last,omitempty"`
}

// FaceJSON is a face in a picture.
type FaceJSON struct {
	ID string `json:"id"`
	// X, Y, W, and H are the box around the face, as parts of the
	// picture's width and height.
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
	// Person is whose it is, when that is known.
	Person *PersonJSON `json:"person,omitempty"`
	// File is the picture it is in, where a list holds faces of several.
	File string `json:"file,omitempty"`
}

func (s *Server) peopleRoutes(mux *http.ServeMux) {
	h := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, s.auth(s.withPhotoIndex(fn))) }
	h("GET /api/v1/people", s.people)
	h("GET /api/v1/people/{id}", s.person)
	h("PATCH /api/v1/people/{id}", s.changePerson)
	h("GET /api/v1/people/{id}/photos", s.personPhotos)
	h("GET /api/v1/people/{id}/faces", s.personFaces)
	h("POST /api/v1/people/{id}/merge", s.mergePeople)
	h("POST /api/v1/people/{id}/different", s.differentPeople)
	h("POST /api/v1/faces/move", s.moveFaces)
	mux.Handle("GET /api/v1/files/{id}/faces/{face}", s.mediaAuth(s.withPhotoIndex(s.facePicture)))
}

// peopleOf returns the faces and people with the library they belong to.
func (s *Server) peopleOf(w http.ResponseWriter, r *http.Request) (*search.People, *search.Library, bool) {
	lib, ok := s.library(w, r)
	if !ok {
		return nil, nil, false
	}
	p, err := s.photoSearch().Service.Index.People(r.Context())
	if err != nil {
		s.internalError(w, err)
		return nil, nil, false
	}
	return p, lib, true
}

// personItems returns the pictures a person is in, newest first.
func personItems(ps *search.Person, lib *search.Library) []*search.Item {
	seen := map[*search.Item]bool{}
	var out []*search.Item
	for _, f := range ps.Faces {
		if it := lib.BySHA(f.SHA); it != nil && !seen[it] {
			seen[it] = true
			out = append(out, it)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Taken.After(out[j].Taken) })
	return out
}

// coverOf chooses the face that stands for a person: the owner's choice,
// else the largest clear one.
func coverOf(ps *search.Person, lib *search.Library) *FaceRefJSON {
	var best *search.Face
	bestScore := -1.0
	for _, f := range ps.Faces {
		it := lib.BySHA(f.SHA)
		if it == nil {
			continue
		}
		if f.ID == ps.Cover {
			best = f
			break
		}
		q := f.Score * float64(min(f.Px, 220))
		if f.Eyes < 0.36 {
			q *= 0.5 // turned away
		}
		if q > bestScore {
			best, bestScore = f, q
		}
	}
	if best == nil {
		return nil
	}
	return faceRef(best, lib)
}

func faceRef(f *search.Face, lib *search.Library) *FaceRefJSON {
	it := lib.BySHA(f.SHA)
	if it == nil {
		return nil
	}
	return &FaceRefJSON{File: strconv.FormatInt(it.File.ID, 10), Face: strconv.FormatInt(f.ID, 10)}
}

func personJSON(ps *search.Person, lib *search.Library, full bool) *PersonJSON {
	j := &PersonJSON{ID: strconv.FormatInt(ps.ID, 10), Name: ps.Name, Hidden: ps.Hidden}
	if !full {
		return j
	}
	items := personItems(ps, lib)
	j.Pictures = len(items)
	j.Cover = coverOf(ps, lib)
	for _, it := range items {
		if it.DateFrom == search.DateFromAdded {
			continue
		}
		t := it.Taken.Format(wallTime)
		if j.Last == "" {
			j.Last = t
		}
		j.First = t
	}
	return j
}

// people serves GET /people: the people who are in the pictures, those
// with a name first, then by how many pictures they are in. hidden=1
// includes the hidden ones.
func (s *Server) people(w http.ResponseWriter, r *http.Request) {
	photos := s.photoSearch()
	if photos == nil {
		writeError(w, http.StatusNotFound, "not_enabled", "the photo index is not set up on this server")
		return
	}
	p, lib, ok := s.peopleOf(w, r)
	if !ok {
		return
	}
	out := map[string]any{"enabled": photos.Indexer != nil && photos.Indexer.Faces != nil}
	withHidden := r.URL.Query().Get("hidden") == "1"
	list := []*PersonJSON{}
	hidden := 0
	for _, ps := range p.Persons {
		if ps.Hidden {
			hidden++
			if !withHidden {
				continue
			}
		}
		j := personJSON(ps, lib, true)
		if j.Pictures == 0 || j.Cover == nil {
			continue
		}
		list = append(list, j)
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if (a.Name != "") != (b.Name != "") {
			return a.Name != ""
		}
		return a.Pictures > b.Pictures
	})
	out["people"], out["hidden"] = list, hidden
	out["scanned"], out["faces"] = p.Scanned, p.Faces
	if ix := photos.Indexer; ix != nil {
		out["left"] = ix.FacesLeft()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) personByPath(w http.ResponseWriter, r *http.Request) (*search.Person, *search.People, *search.Library, bool) {
	p, lib, ok := s.peopleOf(w, r)
	if !ok {
		return nil, nil, nil, false
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	ps := p.Person(id)
	if err != nil || ps == nil {
		writeError(w, http.StatusNotFound, "not_found", "no such person")
		return nil, nil, nil, false
	}
	return ps, p, lib, true
}

// person serves GET /people/{id}: the person, and the other groups of
// faces that may be the same person.
func (s *Server) person(w http.ResponseWriter, r *http.Request) {
	ps, p, lib, ok := s.personByPath(w, r)
	if !ok {
		return
	}
	type maybe struct {
		*PersonJSON
		Alike float64 `json:"alike"`
	}
	same := []maybe{}
	for _, sg := range p.Suggestions(ps, 8) {
		j := personJSON(sg.Person, lib, true)
		if j.Pictures == 0 || j.Cover == nil {
			continue
		}
		same = append(same, maybe{j, sg.Alike})
	}
	writeJSON(w, http.StatusOK, map[string]any{"person": personJSON(ps, lib, true), "maybeSame": same})
}

// personPhotos serves GET /people/{id}/photos?limit=&offset=: the pictures
// the person is in, newest first, as timeline tiles.
func (s *Server) personPhotos(w http.ResponseWriter, r *http.Request) {
	ps, _, lib, ok := s.personByPath(w, r)
	if !ok {
		return
	}
	limit, offset, ok := pageOf(w, r, 300, 1000)
	if !ok {
		return
	}
	tiles := personItems(ps, lib)
	total := len(tiles)
	tiles = tiles[min(offset, total):]
	tiles = tiles[:min(limit, len(tiles))]
	items := make([]TimelineItemJSON, 0, len(tiles))
	for _, it := range tiles {
		items = append(items, timelineItem(it))
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "offset": offset, "items": items})
}

// personFaces serves GET /people/{id}/faces?limit=&offset=&order=: the
// person's faces, the doubtful ones first, for taking out those that are
// somebody else's; with order=best the clearest first.
func (s *Server) personFaces(w http.ResponseWriter, r *http.Request) {
	ps, _, lib, ok := s.personByPath(w, r)
	if !ok {
		return
	}
	limit, offset, ok := pageOf(w, r, 200, 1000)
	if !ok {
		return
	}
	var faces []*search.Face
	for _, f := range ps.Faces {
		if lib.BySHA(f.SHA) != nil {
			faces = append(faces, f)
		}
	}
	if r.URL.Query().Get("order") == "best" {
		// The clearest ones first, for showing who it is.
		q := func(f *search.Face) float64 {
			v := f.Score * float64(min(f.Px, 220))
			if f.Eyes < 0.36 {
				v *= 0.5
			}
			return v
		}
		sort.SliceStable(faces, func(i, j int) bool { return q(faces[i]) > q(faces[j]) })
	} else {
		// The doubtful ones first: small, turned, or barely a face.
		sort.SliceStable(faces, func(i, j int) bool { return faces[i].Good() != faces[j].Good() && !faces[i].Good() })
	}
	total := len(faces)
	faces = faces[min(offset, total):]
	faces = faces[:min(limit, len(faces))]
	out := make([]FaceJSON, 0, len(faces))
	for _, f := range faces {
		j := faceJSON(f)
		j.File = strconv.FormatInt(lib.BySHA(f.SHA).File.ID, 10)
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "offset": offset, "faces": out})
}

func faceJSON(f *search.Face) FaceJSON {
	return FaceJSON{ID: strconv.FormatInt(f.ID, 10), X: f.X, Y: f.Y, W: f.W, H: f.H}
}

// facesIn lists the faces in a picture with whose they are, for the viewer.
func (s *Server) facesIn(r *http.Request, sha string, lib *search.Library) []FaceJSON {
	p, err := s.photoSearch().Service.Index.People(r.Context())
	if err != nil {
		return nil
	}
	var out []FaceJSON
	for _, f := range p.In(sha) {
		ps := p.Person(f.Person)
		if ps == nil && !f.Good() {
			continue // a blur in the background
		}
		j := faceJSON(f)
		if ps != nil {
			if ps.Hidden {
				continue
			}
			j.Person = personJSON(ps, lib, false)
		}
		out = append(out, j)
	}
	return out
}

func (s *Server) peopleError(w http.ResponseWriter, err error) {
	if errors.Is(err, search.ErrNoPerson) {
		writeError(w, http.StatusNotFound, "not_found", "no such person or face")
		return
	}
	s.internalError(w, err)
}

// changePerson serves PATCH /people/{id} with any of name, hidden, and
// cover (a face of the person). Giving the name of another person merges
// the two; the answer is the person as it is afterwards.
func (s *Server) changePerson(w http.ResponseWriter, r *http.Request) {
	ps, _, _, ok := s.personByPath(w, r)
	if !ok {
		return
	}
	var req struct {
		Name   *string `json:"name"`
		Hidden *bool   `json:"hidden"`
		Cover  *string `json:"cover"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	ix := s.photoSearch().Service.Index
	id := ps.ID
	if req.Hidden != nil || req.Cover != nil {
		var cover *int64
		if req.Cover != nil {
			n, err := strconv.ParseInt(*req.Cover, 10, 64)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "cover must be a face of the person")
				return
			}
			cover = &n
		}
		if err := ix.SetPerson(r.Context(), id, req.Hidden, cover); err != nil {
			s.peopleError(w, err)
			return
		}
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if len(name) > 80 {
			writeError(w, http.StatusBadRequest, "bad_request", "a name has at most 80 characters")
			return
		}
		var err error
		if id, err = ix.NamePerson(r.Context(), id, name); err != nil {
			s.peopleError(w, err)
			return
		}
	}
	s.writePerson(w, r, id)
}

func (s *Server) writePerson(w http.ResponseWriter, r *http.Request, id int64) {
	p, lib, ok := s.peopleOf(w, r)
	if !ok {
		return
	}
	ps := p.Person(id)
	if ps == nil {
		writeJSON(w, http.StatusOK, map[string]any{"person": nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"person": personJSON(ps, lib, true)})
}

func idsOf(list []string) ([]int64, bool) {
	out := make([]int64, 0, len(list))
	for _, v := range list {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// mergePeople serves POST /people/{id}/merge {"from": [ids]}: those people
// are the same as this one.
func (s *Server) mergePeople(w http.ResponseWriter, r *http.Request) {
	ps, _, _, ok := s.personByPath(w, r)
	if !ok {
		return
	}
	var req struct {
		From []string `json:"from"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	from, ok := idsOf(req.From)
	if !ok || len(from) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "from must list the people to merge into this one")
		return
	}
	if err := s.photoSearch().Service.Index.MergePeople(r.Context(), ps.ID, from); err != nil {
		s.peopleError(w, err)
		return
	}
	s.writePerson(w, r, ps.ID)
}

// differentPeople serves POST /people/{id}/different {"other": id}: the
// two are not the same person, and are not suggested as such again.
func (s *Server) differentPeople(w http.ResponseWriter, r *http.Request) {
	ps, p, _, ok := s.personByPath(w, r)
	if !ok {
		return
	}
	var req struct {
		Other string `json:"other"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	other, err := strconv.ParseInt(req.Other, 10, 64)
	if err != nil || p.Person(other) == nil || other == ps.ID {
		writeError(w, http.StatusNotFound, "not_found", "no such person")
		return
	}
	if err := s.photoSearch().Service.Index.DifferentPeople(r.Context(), ps.ID, other); err != nil {
		s.peopleError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// moveFaces serves POST /faces/move {"faces": [ids], "person": id | "new"
// | "none"}: whose the faces are. They stay where they are put.
func (s *Server) moveFaces(w http.ResponseWriter, r *http.Request) {
	photos := s.photoSearch()
	if photos == nil {
		writeError(w, http.StatusNotFound, "not_enabled", "the photo index is not set up on this server")
		return
	}
	var req struct {
		Faces  []string `json:"faces"`
		Person string   `json:"person"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	faces, ok := idsOf(req.Faces)
	if !ok || len(faces) == 0 || len(faces) > 5000 {
		writeError(w, http.StatusBadRequest, "bad_request", "faces must list the faces to move")
		return
	}
	var to int64
	switch req.Person {
	case "none":
	case "new":
		to = -1
	default:
		n, err := strconv.ParseInt(req.Person, 10, 64)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", `person must be a person's id, "new", or "none"`)
			return
		}
		to = n
	}
	to, err := photos.Service.Index.MoveFaces(r.Context(), faces, to)
	if err != nil {
		s.peopleError(w, err)
		return
	}
	if to <= 0 {
		writeJSON(w, http.StatusOK, map[string]any{"person": nil})
		return
	}
	s.writePerson(w, r, to)
}

// faceCrops remembers the small pictures of faces that were asked for.
type faceCrops struct {
	mu sync.Mutex
	m  map[int64][]byte
}

const (
	faceCropSize = 240
	faceCropKeep = 4000
)

func (c *faceCrops) get(id int64) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[id]
}

func (c *faceCrops) put(id int64, b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[int64][]byte{}
	}
	if len(c.m) >= faceCropKeep {
		for k := range c.m { // any one makes room
			delete(c.m, k)
			break
		}
	}
	c.m[id] = b
}

// facePicture serves GET /files/{id}/faces/{face}: the face cut out of
// the picture, as a square JPEG.
func (s *Server) facePicture(w http.ResponseWriter, r *http.Request) {
	photos := s.photoSearch()
	if s.Thumbs == nil || photos == nil {
		writeError(w, http.StatusNotFound, "not_found", "faces are not enabled")
		return
	}
	f, ok := s.fileByPathID(w, r)
	if !ok {
		return
	}
	p, err := photos.Service.Index.People(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("face"), 10, 64)
	face := p.Face(id)
	if err != nil || face == nil || face.SHA != f.SHA256 || f.DeletedAt != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such face in this picture")
		return
	}
	send := func(b []byte) {
		w.Header().Set("Content-Type", "image/jpeg")
		// A face keeps its number for as long as it is the same cut-out.
		w.Header().Set("Cache-Control", "private, max-age=604800, immutable")
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		_, _ = w.Write(b)
	}
	if b := s.faces.get(id); b != nil {
		send(b)
		return
	}
	src, err := s.Engine.Store.DataPath(f.Source, f.Path)
	if err != nil {
		s.internalError(w, err)
		return
	}
	tp, err := s.Thumbs.Get(r.Context(), src, f.Name(), f.SHA256, thumbs.Large)
	switch {
	case errors.Is(err, thumbs.ErrUnsupported), errors.Is(err, os.ErrNotExist):
		writeError(w, http.StatusNotFound, "not_found", "the picture cannot be shown")
		return
	case r.Context().Err() != nil:
		return
	case err != nil:
		s.internalError(w, err)
		return
	}
	fh, err := os.Open(tp)
	if err != nil {
		s.internalError(w, err)
		return
	}
	img, err := jpeg.Decode(fh)
	fh.Close()
	if err != nil {
		s.internalError(w, err)
		return
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, cropFace(img, face), &jpeg.Options{Quality: 86}); err != nil {
		s.internalError(w, err)
		return
	}
	s.faces.put(id, buf.Bytes())
	send(buf.Bytes())
}

// cropFace cuts a square around a face out of a picture: the head with
// some room around it, as far as the picture reaches.
func cropFace(img image.Image, f *search.Face) image.Image {
	b := img.Bounds()
	W, H := float64(b.Dx()), float64(b.Dy())
	side := 1.9 * max(f.W*W, f.H*H)
	side = min(side, W, H)
	cx := (f.X + f.W/2) * W
	cy := (f.Y+f.H/2)*H - 0.06*side // the box ends at the forehead: leave room for hair
	x0 := min(max(cx-side/2, 0), W-side)
	y0 := min(max(cy-side/2, 0), H-side)
	src := image.Rect(b.Min.X+int(x0), b.Min.Y+int(y0), b.Min.X+int(x0+side), b.Min.Y+int(y0+side))
	n := min(faceCropSize, max(src.Dx(), 48))
	dst := image.NewRGBA(image.Rect(0, 0, n, n))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, src, draw.Src, nil)
	return dst
}
