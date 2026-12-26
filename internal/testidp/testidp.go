// Package testidp is a fake OpenID Connect provider for tests: discovery, a
// login page that lets anyone be anyone, and really signed ID tokens. Its
// issuer has a path, as many real ones do.
package testidp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

// The client the provider knows; both hold characters that need encoding.
const (
	ClientID     = "ginkgo client"
	ClientSecret = "s3cret/+%"
)

// IdP is the provider. Change its fields between requests, not during one.
type IdP struct {
	Issuer    string
	Discovery map[string]any // the discovery document
	Keys      []map[string]any
	Key       *rsa.PrivateKey
	Down      bool // every endpoint answers 503
	// Extra changes the claims of whoever signs in at the login page; nil removes one.
	Extra map[string]any

	Form       url.Values // the last token request
	User, Pass string     // its Basic credentials
	Hits       map[string]int

	tokens map[string]string // code → ID token
}

// New starts a provider that stops when the test ends.
func New(t testing.TB) *IdP {
	t.Helper()
	key, _ := rsa.GenerateKey(rand.Reader, 2048) // only a broken random source fails
	p := &IdP{Key: key, Hits: map[string]int{}, tokens: map[string]string{}}
	p.Keys = []map[string]any{JWK(key, "k1")}
	srv := httptest.NewServer(http.StripPrefix("/realms/acme", http.HandlerFunc(p.serve)))
	t.Cleanup(srv.Close)
	p.Issuer = srv.URL + "/realms/acme"
	p.Discovery = map[string]any{"issuer": p.Issuer, "authorization_endpoint": p.Issuer + "/authorize",
		"token_endpoint": p.Issuer + "/token", "jwks_uri": p.Issuer + "/keys"}
	return p
}

func (p *IdP) serve(w http.ResponseWriter, r *http.Request) {
	p.Hits[r.URL.Path]++
	if p.Down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var answer any
	q := r.URL.Query()
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		answer = p.Discovery
	case "/keys":
		answer = map[string]any{"keys": p.Keys}
	case "/authorize": // as and email, added by the test, say who signs in
		code := p.Code(p.Token(p.Claims(q.Get("nonce"), q.Get("as"), q.Get("email"), p.Extra)))
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {code}, "state": {q.Get("state")}}.Encode(),
			http.StatusFound)
		return
	case "/token":
		r.ParseForm() //nolint:errcheck
		p.Form = r.PostForm
		p.User, p.Pass, _ = r.BasicAuth()
		token, ok := p.tokens[r.PostForm.Get("code")]
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
		}
		answer = map[string]string{"access_token": "x", "id_token": token}
	}
	json.NewEncoder(w).Encode(answer) //nolint:errcheck
}

// Claims are a good ID token's claims for this subject and email, changed by
// extra; a nil value removes the claim.
func (p *IdP) Claims(nonce, subject, email string, extra map[string]any) map[string]any {
	c := map[string]any{"iss": p.Issuer, "aud": ClientID, "exp": time.Now().Add(time.Hour).Unix(), "nonce": nonce,
		"sub": subject, "email": email, "email_verified": true}
	maps.Copy(c, extra)
	maps.DeleteFunc(c, func(_ string, v any) bool { return v == nil })
	return c
}

// Code is a code the token endpoint trades for idToken.
func (p *IdP) Code(idToken string) string {
	code := "code-" + strconv.Itoa(len(p.tokens))
	p.tokens[code] = idToken
	return code
}

// Sign makes an ID token signed by key, under this header.
func Sign(key *rsa.PrivateKey, header, claims map[string]any) string {
	h, _ := json.Marshal(header)
	c, _ := json.Marshal(claims)
	signed := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	sum := sha256.Sum256([]byte(signed))
	sig, _ := rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// Token is a good ID token with these claims.
func (p *IdP) Token(claims map[string]any) string {
	return Sign(p.Key, map[string]any{"alg": "RS256", "kid": "k1", "typ": "JWT"}, claims)
}

// JWK is key's public half as the provider publishes it.
func JWK(key *rsa.PrivateKey, kid string) map[string]any {
	return map[string]any{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": kid,
		"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": "AQAB"}
}
