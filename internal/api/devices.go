package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
)

// A token the catalog has confirmed is accepted from memory. The catalog is
// asked again, in the background, once tokenRecheck has passed, and that
// is also when it is told that the device was seen; if it cannot answer,
// the token stays good until tokenTrust has passed since it last did.
const (
	tokenRecheck = time.Minute
	tokenTrust   = 24 * time.Hour
)

// DeviceTokens authenticates paired devices against the catalog.
//
// Every request to the API starts here, so it must not wait for the disk:
// the catalog can take minutes to answer while its disk is busy with
// something else. A token is looked up in the catalog the first time it is
// seen and remembered after that. Revoking a device through this server
// takes effect at once (Forget); a device taken out of the catalog by
// another program is noticed at the next recheck.
type DeviceTokens struct {
	Catalog *catalog.Catalog
	// Log is told when a recheck fails. Optional.
	Log *slog.Logger

	mu    sync.Mutex
	gen   int // goes up with every Forget
	known map[[sha256.Size]byte]*knownToken
	clock func() time.Time // for tests; nil means time.Now
}

func (d *DeviceTokens) now() time.Time {
	if d.clock != nil {
		return d.clock()
	}
	return time.Now()
}

type knownToken struct {
	device  string
	checked time.Time // when the catalog last confirmed the token
	asked   time.Time // when the catalog was last asked to
	busy    bool      // the catalog is being asked or told right now
}

// Authenticate implements Authenticator.
func (d *DeviceTokens) Authenticate(ctx context.Context, token string) (Principal, error) {
	key := sha256.Sum256([]byte(token))
	now := d.now()
	d.mu.Lock()
	gen := d.gen
	if k := d.known[key]; k != nil && now.Sub(k.checked) < tokenTrust {
		if now.Sub(k.asked) >= tokenRecheck && !k.busy {
			k.asked, k.busy = now, true
			go d.recheck(key, token, gen)
		}
		p := Principal{DeviceID: k.device}
		d.mu.Unlock()
		return p, nil
	}
	d.mu.Unlock()

	dev, err := d.Catalog.DeviceByToken(ctx, token)
	if errors.Is(err, catalog.ErrNotFound) {
		d.mu.Lock()
		delete(d.known, key)
		d.mu.Unlock()
		return Principal{}, ErrUnknownToken
	}
	if err != nil {
		return Principal{}, err
	}
	d.mu.Lock()
	if d.gen == gen { // no device was revoked meanwhile
		if d.known == nil {
			d.known = map[[sha256.Size]byte]*knownToken{}
		}
		d.known[key] = &knownToken{device: dev.ID, checked: now, asked: now, busy: true}
		go d.seen(key, dev.ID, gen)
	}
	d.mu.Unlock()
	return Principal{DeviceID: dev.ID}, nil
}

// recheck asks the catalog whether a remembered token is still good.
func (d *DeviceTokens) recheck(key [sha256.Size]byte, token string, gen int) {
	ctx, cancel := context.WithTimeout(context.Background(), keptLoadLimit)
	defer cancel()
	dev, err := d.Catalog.DeviceByToken(ctx, token)
	d.mu.Lock()
	if d.gen != gen {
		d.mu.Unlock()
		return // forgotten meanwhile
	}
	k := d.known[key]
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		delete(d.known, key)
	case err != nil:
		if d.Log != nil {
			d.Log.Warn("could not recheck a device token; it stays accepted for now", "err", err)
		}
	case k != nil:
		k.checked = d.now()
	}
	if err != nil || k == nil {
		if k != nil {
			k.busy = false
		}
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	d.seen(key, dev.ID, gen)
}

// seen tells the catalog that a device was there. Nobody waits for it: it
// is a write, and a write can take minutes while the disk is busy.
func (d *DeviceTokens) seen(key [sha256.Size]byte, device string, gen int) {
	ctx, cancel := context.WithTimeout(context.Background(), keptLoadLimit)
	defer cancel()
	err := d.Catalog.SeenDevice(ctx, device, d.now())
	if err != nil && d.Log != nil {
		d.Log.Warn("could not record that a device was seen", "device", device, "err", err)
	}
	d.mu.Lock()
	if k := d.known[key]; k != nil && d.gen == gen {
		k.busy = false
	}
	d.mu.Unlock()
}

// Forget drops every remembered token, so that each is looked up in the
// catalog again. The server calls it when a device is revoked.
func (d *DeviceTokens) Forget() {
	d.mu.Lock()
	d.known = nil
	d.gen++
	d.mu.Unlock()
}

// DeviceJSON is the API representation of a paired device.
type DeviceJSON struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Platform string     `json:"platform"`
	Created  time.Time  `json:"created"`
	LastSeen *time.Time `json:"lastSeen,omitempty"`
}

var platforms = map[string]bool{"ios": true, "macos": true, "cli": true, "web": true}

// pairCodeTTL is how long a pairing code stays valid.
const pairCodeTTL = 10 * time.Minute

// pairLimiter slows down guessing across all clients: at most one attempt
// per second on average, bursting to 5.
type pairLimiter struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func (l *pairLimiter) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last.IsZero() {
		l.tokens = 5
	} else {
		l.tokens = min(5, l.tokens+now.Sub(l.last).Seconds())
	}
	l.last = now
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}

func (s *Server) deviceRoutes(mux *http.ServeMux) {
	lim := &pairLimiter{}
	mux.HandleFunc("POST /api/v1/pair", func(w http.ResponseWriter, r *http.Request) { s.pair(w, r, lim) })
	mux.Handle("POST /api/v1/pair/codes", s.auth(http.HandlerFunc(s.newPairCode)))
	mux.Handle("GET /api/v1/devices", s.auth(http.HandlerFunc(s.listDevices)))
	mux.Handle("DELETE /api/v1/devices/{id}", s.auth(http.HandlerFunc(s.deleteDevice)))
}

func (s *Server) pair(w http.ResponseWriter, r *http.Request, lim *pairLimiter) {
	if !lim.allow(time.Now()) {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many pairing attempts")
		return
	}
	var req struct {
		Code       string `json:"code"`
		DeviceName string `json:"deviceName"`
		Platform   string `json:"platform"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	req.DeviceName = strings.TrimSpace(req.DeviceName)
	if req.DeviceName == "" || len(req.DeviceName) > 100 || !platforms[req.Platform] {
		writeError(w, http.StatusBadRequest, "bad_request", "deviceName (1-100 chars) and platform (ios, macos, web, cli) are required")
		return
	}
	dev, token, err := s.Engine.Catalog.Pair(r.Context(), strings.ReplaceAll(req.Code, " ", ""), req.DeviceName, req.Platform, time.Now())
	if errors.Is(err, catalog.ErrBadCode) {
		writeError(w, http.StatusUnauthorized, "bad_code", "invalid or expired pairing code")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	s.lastDevices.drop()
	s.devices.drop()
	if s.Log != nil {
		s.Log.Info("device paired", "id", dev.ID, "name", dev.Name, "platform", dev.Platform)
	}
	resp := map[string]string{"deviceId": dev.ID, "token": token}
	if s.CertFingerprint != "" {
		resp["certFingerprint"] = s.CertFingerprint
	}
	writeJSON(w, http.StatusOK, resp)
}

// newPairCode lets an already paired device (or the dashboard) issue a
// pairing code for a new device, so nobody needs a terminal on the server.
func (s *Server) newPairCode(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	code, err := s.Engine.Catalog.NewPairingCode(r.Context(), now, pairCodeTTL)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if s.Log != nil {
		s.Log.Info("pairing code issued", "by", PrincipalFrom(r.Context()).DeviceID)
	}
	resp := map[string]any{
		"code":      code,
		"expiresAt": now.Add(pairCodeTTL).UTC(),
		"validFor":  int(pairCodeTTL.Seconds()),
	}
	if s.CertFingerprint != "" {
		resp["certFingerprint"] = s.CertFingerprint
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	ds, _, err := s.lastDevices.get(r.Context(), 0, keptWait, s.Engine.Catalog.ListDevices)
	if err != nil {
		s.busy(w, r, err)
		return
	}
	out := make([]DeviceJSON, 0, len(ds))
	for _, d := range ds {
		out = append(out, DeviceJSON{ID: d.ID, Name: d.Name, Platform: d.Platform, Created: d.CreatedAt, LastSeen: d.LastSeen})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteDevice(w http.ResponseWriter, r *http.Request) {
	err := s.Engine.Catalog.DeleteDevice(r.Context(), r.PathValue("id"))
	if errors.Is(err, catalog.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "device not found")
		return
	}
	if err != nil {
		s.internalError(w, err)
		return
	}
	// Its token and its media cookie stop working now, not at the next
	// look into the catalog.
	if f, ok := s.Tokens.(interface{ Forget() }); ok {
		f.Forget()
	}
	s.devices.drop()
	s.lastDevices.drop()
	if s.Log != nil {
		s.Log.Info("device revoked", "id", r.PathValue("id"), "by", PrincipalFrom(r.Context()).DeviceID)
	}
	w.WriteHeader(http.StatusNoContent)
}
