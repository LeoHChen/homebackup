package cfaccess

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func sign(t *testing.T, key *rsa.PrivateKey, kid, alg string, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(map[string]string{"alg": alg, "kid": kid, "typ": "JWT"})
	c, _ := json.Marshal(claims)
	signed := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + b64(sig)
}

func TestEmail(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	fetches := 0
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cdn-cgi/access/certs" {
			http.NotFound(w, r)
			return
		}
		fetches++
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kid": "k1", "kty": "RSA", "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())},
		}})
	}))
	defer ts.Close()
	// The verifier asks https://<team domain>; send that to the test server.
	hc := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, ts.Listener.Addr().String())
		},
	}}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	v := &Verifier{TeamDomain: "team.cloudflareaccess.com", Audiences: []string{"aud-share", "aud-main"}, HTTP: hc, Now: func() time.Time { return now }}
	good := map[string]any{"aud": []string{"aud-share"}, "email": "Ann@Example.com", "exp": now.Add(time.Hour).Unix(), "iss": "https://team.cloudflareaccess.com"}
	with := func(k string, val any) map[string]any {
		m := map[string]any{}
		for a, b := range good {
			m[a] = b
		}
		m[k] = val
		return m
	}
	req := func(token string) *http.Request {
		r := httptest.NewRequest("GET", "/s/x", nil)
		if token != "" {
			r.Header.Set("Cf-Access-Jwt-Assertion", token)
		}
		return r
	}
	ctx := context.Background()
	if email, err := v.Email(ctx, req(sign(t, key, "k1", "RS256", good))); err != nil || email != "ann@example.com" {
		t.Fatalf("valid token: %q, %v", email, err)
	}
	// The cookie form, with a single-string audience.
	r := httptest.NewRequest("GET", "/s/x", nil)
	r.AddCookie(&http.Cookie{Name: "CF_Authorization", Value: sign(t, key, "k1", "RS256", with("aud", "aud-main"))})
	if email, err := v.Email(ctx, r); err != nil || email != "ann@example.com" {
		t.Fatalf("cookie token: %q, %v", email, err)
	}
	if _, err := v.Email(ctx, req("")); !errors.Is(err, ErrNoLogin) {
		t.Errorf("no token: %v", err)
	}
	tampered := sign(t, key, "k1", "RS256", good)
	parts := strings.Split(tampered, ".")
	evil, _ := json.Marshal(with("email", "mallory@example.com"))
	for name, token := range map[string]string{
		"forged signature":    sign(t, other, "k1", "RS256", good),
		"changed claims":      parts[0] + "." + b64(evil) + "." + parts[2],
		"expired":             sign(t, key, "k1", "RS256", with("exp", now.Add(-time.Hour).Unix())),
		"other application":   sign(t, key, "k1", "RS256", with("aud", []string{"aud-elsewhere"})),
		"other team":          sign(t, key, "k1", "RS256", with("iss", "https://evil.cloudflareaccess.com")),
		"no email":            sign(t, key, "k1", "RS256", with("email", "")),
		"unsigned (alg none)": b64([]byte(`{"alg":"none","kid":"k1"}`)) + "." + parts[1] + ".",
		"unknown key":         sign(t, key, "k9", "RS256", good),
		"not a token":         "abc",
	} {
		if email, err := v.Email(ctx, req(token)); err == nil {
			t.Errorf("%s: accepted as %q", name, email)
		}
	}
	// Keys are cached: all of the above cost one fetch, plus none for the unknown key so soon after.
	if fetches != 1 {
		t.Errorf("fetched the keys %d times, want 1", fetches)
	}
}
