package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/cfaccess"
	"github.com/LeoHChen/homebackup/internal/thumbs"
)

// Sharing is what shared albums need besides the catalog.
type Sharing struct {
	// PublicURL is the address people outside the home network use, e.g.
	// "https://photos.example.com". Links are built from it when set.
	PublicURL string
	// Access verifies the Cloudflare Access login on a request. It is what
	// makes "only these e-mail addresses" possible. Optional.
	Access *cfaccess.Verifier
	// Key signs the cookie a viewer gets after entering the PIN. It should
	// survive restarts so viewers are not asked again.
	Key []byte
}

// ShareJSON is the owner's view of a share.
type ShareJSON struct {
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	URL           string     `json:"url"`
	Created       time.Time  `json:"created"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`
	RevokedAt     *time.Time `json:"revokedAt,omitempty"`
	Open          bool       `json:"open"`
	HasPIN        bool       `json:"hasPin"`
	Emails        []string   `json:"emails"`
	AllowDownload bool       `json:"allowDownload"`
	Items         int        `json:"items"`
	Views         int64      `json:"views"`
	LastView      *time.Time `json:"lastView,omitempty"`
}

func (s *Server) shareRoutes(mux *http.ServeMux) {
	if s.Sharing == nil {
		s.Sharing = &Sharing{}
	}
	if len(s.Sharing.Key) == 0 {
		s.Sharing.Key = make([]byte, 32)
		if _, err := rand.Read(s.Sharing.Key); err != nil {
			panic(err)
		}
	}
	h := func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, s.auth(fn)) }
	h("POST /api/v1/shares", s.createShare)
	h("GET /api/v1/shares", s.listShares)
	h("GET /api/v1/shares/{id}", s.getShare)
	h("DELETE /api/v1/shares/{id}", s.revokeShare)
	// What a viewer's browser calls. No device token: the link is the key,
	// plus whatever the share asks for. Everything is under /s/ so that one
	// path can be opened to guests in a reverse proxy.
	mux.HandleFunc("GET /s/{id}/api/info", s.shareInfo)
	mux.HandleFunc("POST /s/{id}/api/unlock", s.shareUnlock)
	mux.HandleFunc("GET /s/{id}/api/items/{file}/thumbnail", s.shareThumbnail)
	mux.HandleFunc("GET /s/{id}/api/items/{file}/content", s.shareContent)
}

func (s *Server) shareURL(r *http.Request, id string) string {
	if u := strings.TrimRight(s.Sharing.PublicURL, "/"); u != "" {
		return u + "/s/" + id
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/s/" + id
}

func (s *Server) shareJSON(r *http.Request, sh catalog.Share) ShareJSON {
	emails := sh.Emails
	if emails == nil {
		emails = []string{}
	}
	return ShareJSON{
		ID: sh.ID, Title: sh.Title, URL: s.shareURL(r, sh.ID), Created: sh.CreatedAt, ExpiresAt: sh.ExpiresAt, RevokedAt: sh.RevokedAt,
		Open: sh.Open(time.Now()), HasPIN: sh.HasPIN, Emails: emails, AllowDownload: sh.AllowDownload,
		Items: sh.Items, Views: sh.Views, LastView: sh.LastView,
	}
}

const (
	maxShareItems  = 2000
	maxShareEmails = 50
	maxShareHours  = 24 * 365
)

func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title          string   `json:"title"`
		FileIDs        []string `json:"fileIds"`
		ExpiresInHours float64  `json:"expiresInHours"`
		PIN            string   `json:"pin"`
		Emails         []string `json:"emails"`
		AllowDownload  bool     `json:"allowDownload"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	bad := func(msg string) { writeError(w, http.StatusBadRequest, "bad_request", msg) }
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" {
		req.Title = "Shared photos"
	}
	switch {
	case len(req.Title) > 200:
		bad("the title is too long")
		return
	case len(req.FileIDs) == 0 || len(req.FileIDs) > maxShareItems:
		bad("choose between 1 and " + strconv.Itoa(maxShareItems) + " files to share")
		return
	case req.PIN != "" && (len(req.PIN) < 4 || len(req.PIN) > 32):
		bad("a PIN has 4 to 32 characters")
		return
	case req.ExpiresInHours < 0 || req.ExpiresInHours > maxShareHours:
		bad("the expiry must be within a year")
		return
	case len(req.Emails) > maxShareEmails:
		bad("at most " + strconv.Itoa(maxShareEmails) + " e-mail addresses")
		return
	}
	for _, e := range req.Emails {
		if a, err := mail.ParseAddress(strings.TrimSpace(e)); err != nil || a.Address != strings.TrimSpace(e) {
			bad("not an e-mail address: " + e)
			return
		}
	}
	if len(req.Emails) > 0 && s.Sharing.Access == nil {
		// Without a verified login anyone could claim an address.
		bad("limiting a share to e-mail addresses needs Cloudflare Access in front of this server (see \"Share albums\" in the README)")
		return
	}
	ids := make([]int64, 0, len(req.FileIDs))
	for _, raw := range req.FileIDs {
		id, err := strconv.ParseInt(raw, 10, 64)
		f, ferr := s.Engine.Catalog.GetFile(r.Context(), id)
		if err != nil || ferr != nil || f.IsDir || f.DeletedAt != nil {
			bad("file " + raw + " does not exist (anymore)")
			return
		}
		ids = append(ids, id)
	}
	now := time.Now()
	sh := catalog.Share{Title: req.Title, CreatedBy: PrincipalFrom(r.Context()).DeviceID, Emails: req.Emails, AllowDownload: req.AllowDownload}
	if req.ExpiresInHours > 0 {
		t := now.Add(time.Duration(req.ExpiresInHours * float64(time.Hour)))
		sh.ExpiresAt = &t
	}
	got, err := s.Engine.Catalog.CreateShare(r.Context(), sh, req.PIN, ids, now)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if s.Log != nil {
		s.Log.Info("share created", "id", got.ID, "items", got.Items, "pin", got.HasPIN, "emails", len(got.Emails), "expires", got.ExpiresAt != nil)
	}
	writeJSON(w, http.StatusCreated, s.shareJSON(r, got))
}

func (s *Server) listShares(w http.ResponseWriter, r *http.Request) {
	shares, err := s.Engine.Catalog.ListShares(r.Context())
	if err != nil {
		s.internalError(w, err)
		return
	}
	out := make([]ShareJSON, 0, len(shares))
	for _, sh := range shares {
		out = append(out, s.shareJSON(r, sh))
	}
	writeJSON(w, http.StatusOK, map[string]any{"shares": out, "emailLimit": s.Sharing.Access != nil})
}

func (s *Server) getShare(w http.ResponseWriter, r *http.Request) {
	sh, err := s.Engine.Catalog.GetShare(r.Context(), r.PathValue("id"))
	if errors.Is(err, catalog.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "no such share")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	files, err := s.Engine.Catalog.ShareFiles(r.Context(), sh.ID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	views, err := s.Engine.Catalog.ShareViews(r.Context(), sh.ID, 100)
	if err != nil {
		s.internalError(w, err)
		return
	}
	items := make([]FileJSON, 0, len(files))
	for _, f := range files {
		items = append(items, fileJSON(f))
	}
	vs := make([]map[string]any, 0, len(views))
	for _, v := range views {
		vs = append(vs, map[string]any{"at": v.At, "email": v.Email, "addr": v.Addr})
	}
	writeJSON(w, http.StatusOK, map[string]any{"share": s.shareJSON(r, sh), "items": items, "views": vs})
}

func (s *Server) revokeShare(w http.ResponseWriter, r *http.Request) {
	err := s.Engine.Catalog.RevokeShare(r.Context(), r.PathValue("id"), time.Now())
	if errors.Is(err, catalog.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "no such share")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- the viewer's side ----

func guestHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
}

// shareVisitor decides who is asking and whether the share is theirs to
// see, apart from the PIN. It writes the refusal itself.
func (s *Server) shareVisitor(w http.ResponseWriter, r *http.Request) (sh catalog.Share, email string, ok bool) {
	guestHeaders(w)
	sh, err := s.Engine.Catalog.GetShare(r.Context(), r.PathValue("id"))
	if errors.Is(err, catalog.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "This link does not exist. Check that you copied all of it.")
		return sh, "", false
	}
	if err != nil {
		s.internalError(w, err)
		return sh, "", false
	}
	if !sh.Open(time.Now()) {
		writeError(w, http.StatusGone, "closed", "This link has expired or was turned off by its owner.")
		return sh, "", false
	}
	if s.Sharing.Access != nil {
		// Known whenever the visitor came through Cloudflare Access, also
		// for shares open to anyone: the owner sees who looked.
		email, err = s.Sharing.Access.Email(r.Context(), r)
		if err != nil && !errors.Is(err, cfaccess.ErrNoLogin) && s.Log != nil {
			s.Log.Warn("share: Access login refused", "share", sh.ID, "err", err)
		}
	}
	if len(sh.Emails) > 0 {
		switch {
		case email == "":
			msg := "This album is for invited people only. Open the link you were sent and sign in with your e-mail address."
			if u := strings.TrimRight(s.Sharing.PublicURL, "/"); u != "" {
				msg = "This album is for invited people only. Open " + u + "/s/" + sh.ID + " and sign in with your e-mail address."
			}
			writeError(w, http.StatusForbidden, "email_required", msg)
			return sh, "", false
		case !sh.AllowsEmail(email):
			writeError(w, http.StatusForbidden, "not_invited", "You are signed in as "+email+", and this album was shared with other addresses. Ask its owner to add yours.")
			return sh, email, false
		}
	}
	return sh, email, true
}

// shareGuest is shareVisitor plus the PIN.
func (s *Server) shareGuest(w http.ResponseWriter, r *http.Request) (catalog.Share, string, bool) {
	sh, email, ok := s.shareVisitor(w, r)
	if !ok {
		return sh, email, false
	}
	if sh.HasPIN && !s.unlocked(r, sh) {
		writeError(w, http.StatusUnauthorized, "pin_required", "This album needs a PIN.")
		return sh, email, false
	}
	return sh, email, true
}

// The PIN cookie: "<expiry>.<mac>", where the MAC covers the share, the
// PIN it was unlocked with, and the expiry. It lasts unlockFor.
const unlockFor = 12 * time.Hour

func (s *Server) unlockMAC(sh catalog.Share, exp string) string {
	m := hmac.New(sha256.New, s.Sharing.Key)
	m.Write([]byte(sh.ID + "\x00" + sh.PINVersion() + "\x00" + exp))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Server) unlocked(r *http.Request, sh catalog.Share) bool {
	c, err := r.Cookie("hbs_" + sh.ID)
	if err != nil {
		return false
	}
	exp, mac, ok := strings.Cut(c.Value, ".")
	until, err := strconv.ParseInt(exp, 10, 64)
	return ok && err == nil && time.Now().Unix() < until && hmac.Equal([]byte(mac), []byte(s.unlockMAC(sh, exp)))
}

func (s *Server) shareUnlock(w http.ResponseWriter, r *http.Request) {
	sh, _, ok := s.shareVisitor(w, r)
	if !ok {
		return
	}
	var req struct {
		PIN string `json:"pin"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	good, err := s.Engine.Catalog.CheckSharePIN(r.Context(), sh.ID, strings.TrimSpace(req.PIN), time.Now())
	switch {
	case errors.Is(err, catalog.ErrShareLocked):
		w.Header().Set("Retry-After", "900")
		writeError(w, http.StatusTooManyRequests, "locked", "Too many wrong PINs. Try again in 15 minutes.")
		return
	case err != nil:
		s.internalError(w, err)
		return
	case !good:
		writeError(w, http.StatusUnauthorized, "wrong_pin", "That PIN is not right.")
		return
	}
	exp := strconv.FormatInt(time.Now().Add(unlockFor).Unix(), 10)
	http.SetCookie(w, &http.Cookie{
		Name: "hbs_" + sh.ID, Value: exp + "." + s.unlockMAC(sh, exp), Path: "/s/" + sh.ID,
		MaxAge: int(unlockFor.Seconds()), HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
	w.WriteHeader(http.StatusNoContent)
}

func visitorAddr(r *http.Request) string {
	if ip := r.Header.Get("Cf-Connecting-Ip"); ip != "" {
		return ip // set by Cloudflare; only informational
	}
	host := r.RemoteAddr
	if i := strings.LastIndex(host, ":"); i > 0 {
		host = host[:i]
	}
	return strings.Trim(host, "[]")
}

// shareInfo serves the album to a viewer and counts the view.
func (s *Server) shareInfo(w http.ResponseWriter, r *http.Request) {
	sh, email, ok := s.shareGuest(w, r)
	if !ok {
		return
	}
	files, err := s.Engine.Catalog.ShareFiles(r.Context(), sh.ID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	type item struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Media   string `json:"media,omitempty"`
		Size    int64  `json:"size"`
		Caption string `json:"caption,omitempty"`
	}
	items := make([]item, 0, len(files))
	photos := s.photoSearch()
	for _, f := range files {
		it := item{ID: strconv.FormatInt(f.ID, 10), Name: f.Name(), Media: thumbs.Kind(f.Name()), Size: f.Size}
		if photos != nil && f.SHA256 != "" {
			if e, found, err := photos.Service.Index.Get(r.Context(), f.SHA256); err == nil && found {
				it.Caption = e.Caption
			}
		}
		items = append(items, it)
	}
	if err := s.Engine.Catalog.RecordShareView(r.Context(), sh.ID, email, visitorAddr(r), time.Now()); err != nil && s.Log != nil {
		s.Log.Warn("share: cannot record the view", "err", err)
	}
	out := map[string]any{"title": sh.Title, "items": items, "allowDownload": sh.AllowDownload}
	if sh.ExpiresAt != nil {
		out["expiresAt"] = sh.ExpiresAt
	}
	if email != "" {
		out["viewer"] = email
	}
	writeJSON(w, http.StatusOK, out)
}

// shareItem resolves a file of the share for a guest.
func (s *Server) shareItem(w http.ResponseWriter, r *http.Request) (catalog.Share, catalog.File, string, bool) {
	sh, _, ok := s.shareGuest(w, r)
	if !ok {
		return sh, catalog.File{}, "", false
	}
	id, err := strconv.ParseInt(r.PathValue("file"), 10, 64)
	f, ferr := s.Engine.Catalog.ShareFile(r.Context(), sh.ID, id)
	if err != nil || errors.Is(ferr, catalog.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "That picture is not part of this album.")
		return sh, f, "", false
	}
	if ferr != nil {
		s.internalError(w, ferr)
		return sh, f, "", false
	}
	p, err := s.Engine.Store.DataPath(f.Source, f.Path)
	if err != nil {
		s.internalError(w, err)
		return sh, f, "", false
	}
	return sh, f, p, true
}

func (s *Server) shareThumbnail(w http.ResponseWriter, r *http.Request) {
	_, f, src, ok := s.shareItem(w, r)
	if !ok {
		return
	}
	size := thumbs.Small
	if r.URL.Query().Get("size") == "large" {
		size = thumbs.Large
	}
	if s.Thumbs == nil {
		writeError(w, http.StatusNotFound, "not_found", "no preview")
		return
	}
	p, err := s.Thumbs.Get(r.Context(), src, f.Name(), f.SHA256, size)
	if err != nil {
		if r.Context().Err() == nil {
			writeError(w, http.StatusUnsupportedMediaType, "unsupported", "no preview for this file")
		}
		return
	}
	fh, err := os.Open(p)
	if err != nil {
		s.internalError(w, err)
		return
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		s.internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, "", fi.ModTime(), fh)
}

// shareContent serves the file itself: always for a video (that is how it
// plays), and for a picture only when the owner allowed downloads.
func (s *Server) shareContent(w http.ResponseWriter, r *http.Request) {
	sh, f, src, ok := s.shareItem(w, r)
	if !ok {
		return
	}
	video := thumbs.Kind(f.Name()) == "video"
	if !sh.AllowDownload && !video {
		writeError(w, http.StatusForbidden, "no_download", "The owner of this album did not allow downloads.")
		return
	}
	fh, err := os.Open(src)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "That file is gone.")
		return
	}
	defer fh.Close()
	if sh.AllowDownload && r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", contentDisposition(f.Name()))
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, f.Name(), f.Modified, fh)
}
