// Package cfaccess checks the login that Cloudflare Access attaches to a
// request. When the server is published through a Cloudflare Tunnel behind
// Access, every request carries a signed token naming the e-mail address
// the visitor proved to own. Verifying it here means the address can be
// trusted even though the server also answers on the home network, where
// anyone could forge a plain header.
package cfaccess

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ErrNoLogin means the request carries no Access token.
var ErrNoLogin = errors.New("no Cloudflare Access login on this request")

// Verifier checks Access tokens of one team.
type Verifier struct {
	// TeamDomain is the team's login host, e.g. "example.cloudflareaccess.com".
	TeamDomain string
	// Audiences are the AUD tags of the Access applications in front of
	// this server. A token for any other application is refused.
	Audiences []string
	HTTP      *http.Client
	Now       func() time.Time

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// Email returns the verified e-mail address of the visitor.
func (v *Verifier) Email(ctx context.Context, r *http.Request) (string, error) {
	token := r.Header.Get("Cf-Access-Jwt-Assertion")
	if token == "" {
		if c, err := r.Cookie("CF_Authorization"); err == nil {
			token = c.Value
		}
	}
	if token == "" {
		return "", ErrNoLogin
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("malformed Access token")
	}
	var head struct{ Alg, Kid string }
	var claims struct {
		Aud   audience `json:"aud"`
		Email string   `json:"email"`
		Exp   int64    `json:"exp"`
		Nbf   int64    `json:"nbf"`
		Iss   string   `json:"iss"`
	}
	if err := decodePart(parts[0], &head); err != nil {
		return "", err
	}
	if err := decodePart(parts[1], &claims); err != nil {
		return "", err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", errors.New("malformed Access token")
	}
	if head.Alg != "RS256" {
		return "", fmt.Errorf("Access token signed with %q, want RS256", head.Alg)
	}
	key, err := v.key(ctx, head.Kid)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig); err != nil {
		return "", errors.New("Access token signature does not verify")
	}
	now := v.now().Unix()
	const leeway = 60
	switch {
	case claims.Exp == 0 || now > claims.Exp+leeway:
		return "", errors.New("Access login expired")
	case claims.Nbf != 0 && now < claims.Nbf-leeway:
		return "", errors.New("Access token not valid yet")
	case claims.Iss != "https://"+v.TeamDomain:
		return "", errors.New("Access token is from another team")
	case !claims.Aud.overlaps(v.Audiences):
		return "", errors.New("Access token is for another application")
	case claims.Email == "":
		return "", errors.New("Access token names no e-mail address")
	}
	return strings.ToLower(claims.Email), nil
}

// audience is a JWT "aud": one string or a list.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*a = many
	return nil
}

func (a audience) overlaps(want []string) bool {
	for _, x := range a {
		for _, w := range want {
			if x == w && x != "" {
				return true
			}
		}
	}
	return false
}

func decodePart(s string, into any) error {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, into) != nil {
		return errors.New("malformed Access token")
	}
	return nil
}

// keysTTL is how long the team's signing keys are kept. Cloudflare rotates
// them every few weeks and publishes the next one in advance.
const keysTTL = time.Hour

// key returns the team's signing key with the given ID, fetching the
// current keys when they are stale or the ID is new.
func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if k := v.keys[kid]; k != nil && v.now().Sub(v.fetched) < keysTTL {
		return k, nil
	}
	// An unknown key ID may be a new key; look again, but not on every request.
	if v.keys != nil && v.now().Sub(v.fetched) < time.Minute {
		if k := v.keys[kid]; k != nil {
			return k, nil
		}
		return nil, errors.New("Access token signed with an unknown key")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+v.TeamDomain+"/cdn-cgi/access/certs", nil)
	if err != nil {
		return nil, err
	}
	hc := v.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot fetch the Access signing keys: %w", err)
	}
	defer resp.Body.Close()
	var set struct {
		Keys []struct{ Kid, Kty, N, E string } `json:"keys"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&set) != nil {
		return nil, fmt.Errorf("cannot read the Access signing keys (%s)", resp.Status)
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if k.Kty != "RSA" || err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 {
			continue
		}
		exp := 0
		for _, b := range e {
			exp = exp<<8 | int(b)
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exp}
	}
	v.keys, v.fetched = keys, v.now()
	if k := keys[kid]; k != nil {
		return k, nil
	}
	return nil, errors.New("Access token signed with an unknown key")
}
