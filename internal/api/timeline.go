package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/search"
)

// wallTime is how capture times travel: the wall clock where the picture
// was taken, without a zone, so every client shows the same hour.
const wallTime = "2006-01-02T15:04:05"

// TimelineItemJSON is one tile of the timeline. It is kept small: a month
// can hold thousands. GET /files/{id}/info has the rest.
type TimelineItemJSON struct {
	ID       string `json:"id"`
	Favorite bool   `json:"favorite,omitempty"`
	// Taken is the capture time as the wall clock where it was taken.
	Taken string `json:"t"`
	Video bool   `json:"video,omitempty"`
	// Duration is a video's length in seconds.
	Duration float64 `json:"dur,omitempty"`
	// Live marks a Live Photo.
	Live  bool       `json:"live,omitempty"`
	Stack *StackJSON `json:"stack,omitempty"`
	// Placeholder is 4 x 4 RGB colours in base64, to show until the
	// thumbnail has loaded.
	Placeholder string `json:"ph,omitempty"`
}

func (s *Server) timelineRoutes(mux *http.ServeMux) {
	h := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, s.auth(s.withPhotoIndex(fn))) }
	h("PATCH /api/v1/photo-state", s.setPhotoState)
	h("GET /api/v1/timeline", s.timeline)
	h("GET /api/v1/timeline/{month}", s.timelineMonth)
	h("GET /api/v1/files/{id}/info", s.fileInfo)
	mux.Handle("POST /api/v1/session", s.auth(http.HandlerFunc(s.mediaSession)))
	s.albumRoutes(mux)
	s.placeRoutes(mux)
	s.peopleRoutes(mux)
	s.summaryRoutes(mux)
}

func (s *Server) library(w http.ResponseWriter, r *http.Request) (*search.Library, bool) {
	photos := s.photoSearch()
	if photos == nil {
		writeError(w, http.StatusNotFound, "not_enabled", "the photo index is not set up on this server")
		return nil, false
	}
	lib, err := photos.Service.Library(r.Context())
	if err != nil {
		s.internalError(w, err)
		return nil, false
	}
	if lib == nil {
		writeError(w, http.StatusNotFound, "not_enabled", "the photo index is not set up on this server")
		return nil, false
	}
	return lib, true
}

func (s *Server) photoTimeline(w http.ResponseWriter, r *http.Request) (*search.PhotoCollections, *search.Timeline) {
	var views *search.PhotoCollections
	if photos := s.photoSearch(); photos != nil && photos.Browser != nil {
		views = photos.Browser.Collections()
	} else {
		lib, ok := s.library(w, r)
		if !ok {
			return nil, nil
		}
		var err error
		views, err = s.photoSearch().Service.Collections(r.Context(), lib)
		if err != nil {
			s.internalError(w, err)
			return nil, nil
		}
	}
	switch r.URL.Query().Get("collection") {
	case "", "timeline":
		return views, views.Timeline
	case "favorites":
		return views, &views.Favorites
	case "archive":
		return views, &views.Archive
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "choose timeline, favorites, or archive")
		return nil, nil
	}
}

// The same month summaries and lazy monthly pages serve all three collections.
func (s *Server) timeline(w http.ResponseWriter, r *http.Request) {
	_, t := s.photoTimeline(w, r)
	if t == nil {
		return
	}
	months := t.Months
	if months == nil {
		months = []search.Month{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": t.Tiles(), "pictures": t.Pictures, "months": months})
}

func (s *Server) timelineMonth(w http.ResponseWriter, r *http.Request) {
	views, t := s.photoTimeline(w, r)
	if t == nil {
		return
	}
	month := r.PathValue("month")
	tiles := t.Month(month)
	items := make([]TimelineItemJSON, 0, len(tiles))
	for _, it := range tiles {
		j := timelineItem(it)
		j.Stack = nil
		if t == views.Timeline {
			j.Stack = stackJSON(views.TimelineStack(it))
			if j.Stack != nil {
				j.Stack.Cover = false
			}
		}
		j.Favorite = views.Favorite(it)
		items = append(items, j)
	}
	writeJSON(w, http.StatusOK, map[string]any{"month": month, "items": items})
}

func (s *Server) setPhotoState(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs      []string `json:"ids"`
		Favorite *bool    `json:"favorite"`
		Archived *bool    `json:"archived"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || len(req.IDs) == 0 || len(req.IDs) > 2000 || (req.Favorite == nil && req.Archived == nil) {
		writeError(w, http.StatusBadRequest, "bad_request", "choose 1 to 2000 pictures and set favorite or archived")
		return
	}
	lib, ok := s.library(w, r)
	if !ok {
		return
	}
	hashes := make([]string, 0, len(req.IDs))
	seen := map[string]bool{}
	add := func(sha string) {
		if !seen[sha] {
			seen[sha] = true
			hashes = append(hashes, sha)
		}
	}
	for _, raw := range req.IDs {
		id, err := strconv.ParseInt(raw, 10, 64)
		it := lib.ByFile(catalog.File{ID: id})
		if err != nil || it == nil {
			writeError(w, http.StatusBadRequest, "bad_request", "choose photos or videos still in the library")
			return
		}
		add(it.File.SHA256)
		if it.Live != nil {
			add(it.Live.SHA256)
		}
	}
	if err := s.Engine.Catalog.SetPhotoState(r.Context(), hashes, catalog.PhotoState{Favorite: req.Favorite, Archived: req.Archived}); err != nil {
		s.internalError(w, err)
		return
	}
	if b := s.photoSearch().Browser; b != nil {
		if err := b.ReloadCollections(r.Context()); err != nil {
			s.internalError(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// FileInfoJSON is everything known about one file, for the viewer.
type FileInfoJSON struct {
	File FileJSON `json:"file"`
	// Taken is the capture time as the wall clock where it was taken, and
	// DateFrom how it is known: "file", "source", "name", "nearby",
	// "folder", or "added" (only when the file arrived is known).
	Taken    string `json:"taken,omitempty"`
	DateFrom string `json:"dateFrom,omitempty"`
	// Zone is the offset of Taken from UTC, such as "-07:00", when known.
	Zone     string  `json:"zone,omitempty"`
	Camera   string  `json:"camera,omitempty"`
	Width    int     `json:"width,omitempty"`
	Height   int     `json:"height,omitempty"`
	Duration float64 `json:"duration,omitempty"`
	// Lat and Lon are where it was taken, in degrees, and Place the town,
	// region, and country there.
	Lat   *float64   `json:"lat,omitempty"`
	Lon   *float64   `json:"lon,omitempty"`
	Place *PlaceJSON `json:"place,omitempty"`
	// PlaceFrom says how the place is known: "file" (coordinates in the
	// file), "source" (Google Photos), "nearby" (pictures taken around the
	// same time), or "model" (the vision model's reading of the picture).
	// The last two are guesses, and Lat and Lon then only point at the
	// neighbouring picture or the middle of the town. PlaceWhy is what the
	// model recognised, and PlaceSure whether it recognised the place or
	// only found the picture to fit where others of that day were taken.
	PlaceFrom string `json:"placeFrom,omitempty"`
	PlaceWhy  string `json:"placeWhy,omitempty"`
	PlaceSure bool   `json:"placeSure,omitempty"`
	// PlaceIdea is where the vision model thinks the picture was taken
	// when no other picture of the library was taken there: an idea, not
	// used for the map or for search.
	PlaceIdea *PlaceIdeaJSON `json:"placeIdea,omitempty"`
	// Labels is the description, once the file has one.
	Labels *LabelsJSON `json:"labels,omitempty"`
	// Note is what the owner wrote about the picture where it came from
	// (the description in Google Photos); Albums and People are the albums
	// it was in and the people named in it there. From says where these
	// come from: "google-photos".
	Note     string   `json:"note,omitempty"`
	Albums   []string `json:"albums,omitempty"`
	People   []string `json:"people,omitempty"`
	Favorite bool     `json:"favorite,omitempty"`
	Archived bool     `json:"archived,omitempty"`
	From     string   `json:"from,omitempty"`
	// Faces are the faces found in the picture, from left to right, with
	// whose they are where that is known.
	Faces []FaceJSON `json:"faces,omitempty"`
	// Live is the video half of a Live Photo.
	Live *FileJSON `json:"live,omitempty"`
	// Stack is set when similar pictures were taken moments apart.
	Stack *StackJSON `json:"stack,omitempty"`
	// Copies is how many files have this content.
	Copies int `json:"copies,omitempty"`
}

// PlaceIdeaJSON is an unconfirmed idea of the model's about a place.
type PlaceIdeaJSON struct {
	Label string `json:"label"`
	// Why is what the model recognised in the picture.
	Why string `json:"why,omitempty"`
}

// fileInfo serves GET /files/{id}/info.
func (s *Server) fileInfo(w http.ResponseWriter, r *http.Request) {
	f, ok := s.fileByPathID(w, r)
	if !ok {
		return
	}
	out := FileInfoJSON{File: s.parents(r).fill(fileJSON(f))}
	photos := s.photoSearch()
	if photos == nil || f.IsDir || f.SHA256 == "" || f.DeletedAt != nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	ix := photos.Service.Index
	var m *search.Meta
	if lib, err := photos.browseLibrary(r.Context()); err != nil {
		s.internalError(w, err)
		return
	} else if lib != nil {
		if it := lib.ByFile(f); it != nil {
			out.Taken, out.DateFrom, out.Copies, out.Stack, m = it.Taken.Format(wallTime), it.DateFrom, it.Copies, stackJSON(it.Stack), it.Meta
			views, err := photos.Service.Collections(r.Context(), lib)
			if err != nil {
				s.internalError(w, err)
				return
			}
			out.Favorite, out.Archived = views.Favorite(it), views.Archived(it)
			out.Place = placeJSON(it.Place)
			out.PlaceFrom, out.PlaceWhy, out.PlaceSure = it.PlaceFrom, it.PlaceWhy, it.PlaceSure
			if it.PlaceIdea != nil {
				out.PlaceIdea = &PlaceIdeaJSON{Label: it.PlaceIdea.Label, Why: it.PlaceIdea.Why}
			}
			if o := it.Origin; o != nil {
				out.Note, out.Albums, out.People, out.From = o.Description, o.Albums, o.People, o.From
			}
			if it.Live != nil {
				j := fileJSON(*it.Live)
				out.Live = &j
			}
			out.Faces = s.facesIn(r, it.File.SHA256, lib)
		}
	}
	if m == nil {
		if got, ok, err := ix.MetaOf(r.Context(), f.SHA256); err != nil {
			s.internalError(w, err)
			return
		} else if ok {
			m = &got
		}
	}
	if m != nil {
		out.Camera, out.Width, out.Height = search.CameraName(m.Make, m.Model), m.Width, m.Height
		out.Duration = float64(m.Duration.Milliseconds()) / 1000
		if m.HasZone && out.DateFrom == search.DateFromFile {
			sign, min := "+", m.ZoneMin
			if min < 0 {
				sign, min = "-", -min
			}
			out.Zone = fmt.Sprintf("%s%02d:%02d", sign, min/60, min%60)
		}
		if m.HasGPS {
			out.Lat, out.Lon = &m.Lat, &m.Lon
		}
	}
	if e, found, err := ix.Get(r.Context(), f.SHA256); err != nil {
		s.internalError(w, err)
		return
	} else if found {
		tags := e.Tags
		if tags == nil {
			tags = []string{}
		}
		out.Labels = &LabelsJSON{Caption: e.Caption, Tags: tags, Text: e.Text, Kind: e.Kind}
	}
	writeJSON(w, http.StatusOK, out)
}

// The media cookie. A browser cannot put the device token on the requests
// an <img> or <video> element makes, so a signed-in dashboard asks for this
// cookie, which stands for the token on thumbnails and file contents only:
// GET requests that change nothing. It names the device, so revoking the
// device ends it, and lasts mediaFor.
const (
	mediaCookie = "hb_media"
	mediaFor    = 24 * time.Hour
)

func (s *Server) mediaMAC(device, exp string) string {
	m := hmac.New(sha256.New, s.Sharing.Key)
	m.Write([]byte("media\x00" + device + "\x00" + exp))
	return hex.EncodeToString(m.Sum(nil))
}

// mediaSession serves POST /session: it sets the media cookie.
func (s *Server) mediaSession(w http.ResponseWriter, r *http.Request) {
	device := PrincipalFrom(r.Context()).DeviceID
	exp := strconv.FormatInt(time.Now().Add(mediaFor).Unix(), 10)
	http.SetCookie(w, &http.Cookie{
		Name: mediaCookie, Value: device + "." + exp + "." + s.mediaMAC(device, exp), Path: "/api/v1/files",
		MaxAge: int(mediaFor.Seconds()), HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
	w.WriteHeader(http.StatusNoContent)
}

// deviceSet remembers for a moment which devices are paired, so a page of
// thumbnails does not ask the catalog once per picture. While the catalog
// is slow to answer, the set it last gave stays in use.
type deviceSet struct {
	kept[map[string]bool]
}

func (d *deviceSet) paired(ctx context.Context, cat *catalog.Catalog, id string) (bool, error) {
	have, _, err := d.get(ctx, 5*time.Second, keptWait, func(ctx context.Context) (map[string]bool, error) {
		devs, err := cat.ListDevices(ctx)
		if err != nil {
			return nil, err
		}
		have := map[string]bool{}
		for _, dev := range devs {
			have[dev.ID] = true
		}
		return have, nil
	})
	return have[id], err
}

// mediaAuth lets a request through with a device token or the media cookie.
func (s *Server) mediaAuth(next http.HandlerFunc) http.Handler {
	withToken := s.auth(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(mediaCookie)
		if r.Header.Get("Authorization") != "" || err != nil {
			withToken.ServeHTTP(w, r)
			return
		}
		parts := strings.Split(c.Value, ".")
		if len(parts) != 3 {
			withToken.ServeHTTP(w, r)
			return
		}
		device, exp, mac := parts[0], parts[1], parts[2]
		until, err := strconv.ParseInt(exp, 10, 64)
		if err != nil || time.Now().Unix() >= until || !hmac.Equal([]byte(mac), []byte(s.mediaMAC(device, exp))) {
			withToken.ServeHTTP(w, r) // answers 401
			return
		}
		if device != "" {
			paired, err := s.devices.paired(r.Context(), s.Engine.Catalog, device)
			if err != nil {
				s.busy(w, r, err)
				return
			}
			if !paired {
				withToken.ServeHTTP(w, r) // answers 401
				return
			}
		}
		next(w, r)
	})
}
