package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
)

type fakeTokens struct{ err error }

func (f fakeTokens) Authenticate(context.Context, string) (Principal, error) {
	return Principal{}, f.err
}

// A catalog that cannot answer must not look like a token that is wrong:
// the dashboard and the apps drop their token on a 401 and ask to be
// paired again.
func TestACatalogThatCannotAnswerIsNotAnUnknownToken(t *testing.T) {
	get := func(a Authenticator) *http.Response {
		s := &Server{Version: "test", Tokens: a, Status: func() Status { return Status{} }}
		ts := httptest.NewServer(s.Handler())
		defer ts.Close()
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/status", nil)
		req.Header.Set("Authorization", "Bearer some-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	if resp := get(fakeTokens{ErrUnknownToken}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unknown token: status %d, want 401", resp.StatusCode)
	}
	resp := get(fakeTokens{errors.New("database is busy")})
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("catalog cannot answer: status %d, Retry-After %q; want 503 and a Retry-After", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	var body struct{ Error Error }
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Error.Code != "busy" {
		t.Fatalf("error code %q (%v), want busy", body.Error.Code, err)
	}
	// One of several that cannot tell does not make the token unknown, and
	// one that accepts it is enough.
	if resp := get(Authenticators{fakeTokens{errors.New("busy")}, fakeTokens{ErrUnknownToken}}); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("one cannot tell, one says unknown: status %d, want 503", resp.StatusCode)
	}
	if resp := get(Authenticators{fakeTokens{errors.New("busy")}, fakeTokens{nil}}); resp.StatusCode != http.StatusOK {
		t.Fatalf("one cannot tell, one accepts: status %d, want 200", resp.StatusCode)
	}
}

func TestDeviceTokensAreRememberedAndRevokedAtOnce(t *testing.T) {
	e := newDevEnv(t)
	_, tokA := e.pairDevice(t, "phone")
	idB, tokB := e.pairDevice(t, "laptop")
	for _, tok := range []string{tokA, tokB} {
		if resp, _ := e.req(t, "GET", "/api/v1/devices", tok, nil, nil); resp.StatusCode != 200 {
			t.Fatalf("paired device: status %d", resp.StatusCode)
		}
	}
	// Revoking a device ends its token with the next request, although the
	// token was accepted from memory a moment ago.
	if resp, b := e.req(t, "DELETE", "/api/v1/devices/"+idB, tokA, nil, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.req(t, "GET", "/api/v1/devices", tokB, nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked device: status %d, want 401", resp.StatusCode)
	}
	resp, b := e.req(t, "GET", "/api/v1/devices", tokA, nil, nil)
	if devs := decode[[]DeviceJSON](t, b); resp.StatusCode != 200 || len(devs) != 1 {
		t.Fatalf("after revoking one of two: %d, %d devices", resp.StatusCode, len(devs))
	}
	var st Status
	resp, b = e.req(t, "GET", "/api/v1/status", tokA, nil, nil)
	if err := json.Unmarshal(b, &st); err != nil || resp.StatusCode != 200 || time.Since(st.AsOf) > time.Minute {
		t.Fatalf("status: %d, asOf %v (%v)", resp.StatusCode, st.AsOf, err)
	}

	// The catalog stops answering (here: it is closed; in life: its disk is
	// busy). A device that was seen before goes on working, with what the
	// server last knew.
	e.eng.Catalog.Close()
	if resp, _ := e.req(t, "GET", "/api/v1/status", tokA, nil, nil); resp.StatusCode != 200 {
		t.Fatalf("known device, catalog gone: status %d, want 200", resp.StatusCode)
	}
	resp, b = e.req(t, "GET", "/api/v1/devices", tokA, nil, nil)
	if devs := decode[[]DeviceJSON](t, b); resp.StatusCode != 200 || len(devs) != 1 {
		t.Fatalf("devices, catalog gone: %d, %d devices; want the last list", resp.StatusCode, len(devs))
	}
	if resp, _ := e.req(t, "GET", "/api/v1/sources", tokA, nil, nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("sources were never read: status %d, want 503", resp.StatusCode)
	}
	// A token never seen cannot be checked: that is "busy", not "wrong".
	if resp, _ := e.req(t, "GET", "/api/v1/status", "0000", nil, nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unseen token, catalog gone: status %d, want 503", resp.StatusCode)
	}
	if resp, _ := e.req(t, "GET", "/api/v1/status", tokB, nil, nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("revoked token, catalog gone: status %d, want 503 (and never 200)", resp.StatusCode)
	}
}

func TestDeviceTokensAreRecheckedInTheCatalog(t *testing.T) {
	cat, err := catalog.Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer cat.Close()
	ctx := context.Background()
	start := time.Now()
	code, _ := cat.NewPairingCode(ctx, start, time.Minute)
	dev, token, err := cat.Pair(ctx, code, "phone", "ios", start)
	if err != nil {
		t.Fatal(err)
	}
	var later atomic.Int64 // how far the test's clock is ahead
	d := &DeviceTokens{Catalog: cat, clock: func() time.Time { return start.Add(time.Duration(later.Load())) }}
	if p, err := d.Authenticate(ctx, token); err != nil || p.DeviceID != dev.ID {
		t.Fatalf("first: %+v, %v", p, err)
	}

	// Another program takes the device out of the catalog. Within the
	// minute the token is still accepted; after it the catalog is asked
	// again and the token ends.
	if err := cat.DeleteDevice(ctx, dev.ID); err != nil {
		t.Fatal(err)
	}
	later.Store(int64(30 * time.Second))
	if _, err := d.Authenticate(ctx, token); err != nil {
		t.Fatalf("within the minute: %v", err)
	}
	later.Store(int64(2 * time.Minute))
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := d.Authenticate(ctx, token)
		if errors.Is(err, ErrUnknownToken) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a device removed from the catalog is still accepted: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDeviceTokensAreNotTrustedForever(t *testing.T) {
	cat, err := catalog.Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	start := time.Now()
	code, _ := cat.NewPairingCode(ctx, start, time.Minute)
	_, token, err := cat.Pair(ctx, code, "phone", "ios", start)
	if err != nil {
		t.Fatal(err)
	}
	var later atomic.Int64 // how far the test's clock is ahead
	d := &DeviceTokens{Catalog: cat, clock: func() time.Time { return start.Add(time.Duration(later.Load())) }}
	if _, err := d.Authenticate(ctx, token); err != nil {
		t.Fatal(err)
	}
	cat.Close() // the catalog never answers again
	later.Store(int64(tokenTrust - time.Hour))
	if _, err := d.Authenticate(ctx, token); err != nil {
		t.Fatalf("within the trusted time: %v", err)
	}
	later.Store(int64(tokenTrust + time.Hour))
	if _, err := d.Authenticate(ctx, token); err == nil || errors.Is(err, ErrUnknownToken) {
		t.Fatalf("past the trusted time: err = %v; want an error that is not \"unknown token\"", err)
	}
}
