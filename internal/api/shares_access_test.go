package api

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/cfaccess"
	"github.com/LeoHChen/homebackup/internal/config"
	"github.com/LeoHChen/homebackup/internal/engine"
	"github.com/LeoHChen/homebackup/internal/sources/device"
	"github.com/LeoHChen/homebackup/internal/store"
)

// A share limited to e-mail addresses opens only for a visitor whose
// address Cloudflare Access has verified, and a forged header is not enough.
func TestShareLimitedToEmails(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	enc := base64.RawURLEncoding.EncodeToString
	certs := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kid": "k1", "kty": "RSA", "n": enc(key.N.Bytes()), "e": enc(big.NewInt(int64(key.E)).Bytes())}}})
	}))
	defer certs.Close()
	token := func(email string, signer *rsa.PrivateKey) string {
		h := enc([]byte(`{"alg":"RS256","kid":"k1"}`))
		c, _ := json.Marshal(map[string]any{"aud": []string{"aud-share"}, "email": email, "exp": time.Now().Add(time.Hour).Unix(), "iss": "https://team.cloudflareaccess.com"})
		signed := h + "." + enc(c)
		sum := sha256.Sum256([]byte(signed))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, signer, crypto.SHA256, sum[:])
		return signed + "." + enc(sig)
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Open(filepath.Join(st.StateDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cat.Close() })
	eng := engine.New(st, cat, config.Default().Retention, nil)
	eng.Register(device.New("iphone"), "device-upload", 0)
	s := &Server{Version: "test", Engine: eng, Status: func() Status { return Status{} }, Tokens: StaticTokens{"admin"},
		Sharing: &Sharing{PublicURL: "https://photos.example.com/", Access: &cfaccess.Verifier{
			TeamDomain: "team.cloudflareaccess.com", Audiences: []string{"aud-share"},
			HTTP: &http.Client{Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, network, certs.Listener.Addr().String())
				}}}}}}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	e := &devEnv{ts: ts, eng: eng}

	_, body := e.upload(t, "admin", map[string]any{"source": "iphone", "itemId": "a", "path": "a.jpg"}, []byte("a"))
	f := decode[FileJSON](t, body)
	resp, body := e.req(t, "POST", "/api/v1/shares", "admin", jsonBody(map[string]any{"fileIds": []string{f.ID}, "emails": []string{"Ann@Example.com"}}), nil)
	sh := decode[ShareJSON](t, body)
	if resp.StatusCode != 201 || sh.URL != "https://photos.example.com/s/"+sh.ID || len(sh.Emails) != 1 || sh.Emails[0] != "ann@example.com" {
		t.Fatalf("create = %d %s", resp.StatusCode, body)
	}
	info := func(hdr map[string]string) (int, string) {
		resp, body := e.req(t, "GET", "/s/"+sh.ID+"/api/info", "", nil, hdr)
		return resp.StatusCode, string(body)
	}
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	for name, tc := range map[string]struct {
		hdr  map[string]string
		code int
		has  string
	}{
		"no login":             {nil, 403, "email_required"},
		"invited":              {map[string]string{"Cf-Access-Jwt-Assertion": token("ann@example.com", key)}, 200, `"viewer":"ann@example.com"`},
		"someone else":         {map[string]string{"Cf-Access-Jwt-Assertion": token("bob@example.com", key)}, 403, "not_invited"},
		"forged token":         {map[string]string{"Cf-Access-Jwt-Assertion": token("ann@example.com", other)}, 403, "email_required"},
		"just claims a header": {map[string]string{"Cf-Access-Authenticated-User-Email": "ann@example.com"}, 403, "email_required"},
	} {
		if code, body := info(tc.hdr); code != tc.code || !strings.Contains(body, tc.has) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if code, body := info(nil); !strings.Contains(body, "https://photos.example.com/s/"+sh.ID) {
		t.Errorf("the refusal should say where to sign in: %d %s", code, body)
	}
	// The thumbnail and content of an invite-only share are closed the same way.
	if resp, _ := e.req(t, "GET", "/s/"+sh.ID+"/api/items/"+f.ID+"/thumbnail", "", nil, nil); resp.StatusCode != 403 {
		t.Errorf("thumbnail without login = %d", resp.StatusCode)
	}
	// The owner's log names who looked.
	_, body = e.req(t, "GET", "/api/v1/shares/"+sh.ID, "admin", nil, nil)
	if !strings.Contains(string(body), `"email":"ann@example.com"`) {
		t.Errorf("views = %s", body)
	}
}
