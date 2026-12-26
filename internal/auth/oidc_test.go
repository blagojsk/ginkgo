package auth_test

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/testidp"
)

func oidc(t *testing.T, idp *testidp.IdP, trustEmail bool) *auth.Provider {
	t.Helper()
	p, err := auth.NewProvider(idp.Issuer, testidp.ClientID, testidp.ClientSecret, "Acme SSO")
	if err != nil {
		t.Fatal(err)
	}
	p.TrustEmail = trustEmail
	return p
}

func exchange(p *auth.Provider, idp *testidp.IdP, token string) (*auth.Identity, error) {
	return p.Exchange(context.Background(), idp.Code(token), "v", "https://memory.example.com/auth/oidc/callback", "n0nce")
}

func TestOIDC(t *testing.T) {
	idp := testidp.New(t)
	p := oidc(t, idp, false)
	good := idp.Token(idp.Claims("n0nce", "u-1", "Ana@Acme.com", nil))
	id, err := exchange(p, idp, good)
	if err != nil || *id != (auth.Identity{Subject: idp.Issuer + " u-1", Email: "ana@acme.com"}) {
		t.Fatalf("identity %+v, %v", id, err)
	}
	// The document names no method, so the secret goes in the header, encoded, and only there.
	if idp.User != url.QueryEscape(testidp.ClientID) || idp.Pass != url.QueryEscape(testidp.ClientSecret) ||
		idp.Form.Has("client_secret") || idp.Form.Get("code_verifier") != "v" {
		t.Errorf("token request: %q %q %v", idp.User, idp.Pass, idp.Form)
	}

	authURL := func() *url.URL {
		t.Helper()
		raw, err := p.AuthCodeURL(context.Background(), "https://memory.example.com/cb", "st", "v", "n0nce")
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(raw)
		return u
	}
	u := authURL()
	q := u.Query()
	if !strings.HasPrefix(u.String(), idp.Issuer+"/authorize?") || q.Get("scope") != "openid email" ||
		q.Get("nonce") != "n0nce" || q.Get("code_challenge") != auth.Challenge("v") ||
		q.Get("code_challenge_method") != "S256" || q.Get("client_id") != testidp.ClientID {
		t.Errorf("auth URL: %s", u)
	}
	if n := idp.Hits["/.well-known/openid-configuration"]; n != 1 {
		t.Errorf("discovery read %d times", n)
	}

	// An hour later it is read again, with what changed.
	p.Now = func() time.Time { return time.Now().Add(61 * time.Minute) }
	idp.Discovery["authorization_endpoint"] = idp.Issuer + "/authorize?tenant=acme"
	idp.Discovery["token_endpoint_auth_methods_supported"] = []string{"client_secret_basic", "client_secret_post"}
	if q := authURL().Query(); q.Get("tenant") != "acme" || q.Get("state") != "st" {
		t.Errorf("an endpoint with a query: %v", q)
	}
	p.Now = time.Now
	if _, err := exchange(p, idp, good); err != nil || idp.User != "" ||
		idp.Form.Get("client_secret") != testidp.ClientSecret || idp.Form.Get("client_id") != testidp.ClientID {
		t.Errorf("secret in the form: %v %q %v", err, idp.User, idp.Form)
	}
}

// TestOIDCEmail: an email counts only when the provider says it is verified,
// or says nothing and the operator vouches for it.
func TestOIDCEmail(t *testing.T) {
	idp := testidp.New(t)
	for _, c := range []struct {
		verified any
		trust    bool
		want     string
	}{
		{true, false, "ana@acme.com"}, {false, false, ""}, {nil, false, ""},
		{true, true, "ana@acme.com"}, {false, true, ""}, {nil, true, "ana@acme.com"},
	} {
		token := idp.Token(idp.Claims("n0nce", "u-1", "ana@acme.com", map[string]any{"email_verified": c.verified}))
		id, err := exchange(oidc(t, idp, c.trust), idp, token)
		if err != nil || id.Email != c.want || id.Subject != idp.Issuer+" u-1" {
			t.Errorf("email_verified %v, trusted %v: %+v, %v", c.verified, c.trust, id, err)
		}
	}
}

func TestOIDCRefusals(t *testing.T) {
	idp := testidp.New(t)
	p := oidc(t, idp, false)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	claims := idp.Claims("n0nce", "u-1", "ana@acme.com", nil)
	good := idp.Token(claims)
	parts := strings.Split(good, ".")
	b64 := base64.RawURLEncoding.EncodeToString
	with := func(k string, v any) string {
		return idp.Token(idp.Claims("n0nce", "u-1", "ana@acme.com", map[string]any{k: v}))
	}
	// Signed with HMAC, using the public key as the secret: the classic algorithm swap.
	hs := b64([]byte(`{"alg":"HS256","kid":"k1"}`)) + "." + parts[1]
	mac := hmac.New(sha256.New, idp.Key.N.Bytes())
	mac.Write([]byte(hs))

	for name, token := range map[string]string{
		"no token":         "",
		"issuer":           with("iss", "https://evil.example.com"),
		"audience":         with("aud", "someone-else"),
		"audiences":        with("aud", []string{"a", "b"}),
		"audience type":    with("aud", 7),
		"other party":      with("aud", []string{testidp.ClientID, "b"}),
		"nonce":            with("nonce", "other"),
		"no nonce":         with("nonce", nil),
		"expired":          with("exp", time.Now().Add(-time.Minute).Unix()),
		"no expiry":        with("exp", nil),
		"no subject":       with("sub", nil),
		"long subject":     with("sub", strings.Repeat("s", 256)),
		"another key":      testidp.Sign(other, map[string]any{"alg": "RS256", "kid": "k1"}, claims),
		"unknown key id":   testidp.Sign(idp.Key, map[string]any{"alg": "RS256", "kid": "k9"}, claims),
		"alg none":         b64([]byte(`{"alg":"none"}`)) + "." + parts[1] + ".",
		"alg HS256":        hs + "." + b64(mac.Sum(nil)),
		"critical header":  testidp.Sign(idp.Key, map[string]any{"alg": "RS256", "kid": "k1", "crit": []string{"x"}}, claims),
		"changed claims":   parts[0] + "." + strings.Split(with("sub", "u-2"), ".")[1] + "." + parts[2],
		"no signature":     parts[0] + "." + parts[1] + ".",
		"claims json":      with("exp", "soon"),
		"header base64":    "!." + parts[1] + "." + parts[2],
		"header json":      b64([]byte("[")) + "." + parts[1] + "." + parts[2],
		"signature base64": parts[0] + "." + parts[1] + ".!",
	} {
		if id, err := exchange(p, idp, token); !errors.Is(err, auth.ErrProvider) {
			t.Errorf("%s: %+v, %v", name, id, err)
		}
	}

	if _, err := p.Exchange(context.Background(), "unknown", "v", "r", "n0nce"); !errors.Is(err, auth.ErrProvider) {
		t.Errorf("a code the provider refuses: %v", err)
	}

	// Several audiences are fine when the token was issued to ginkgo.
	many := idp.Token(idp.Claims("n0nce", "u-1", "a@acme.com",
		map[string]any{"aud": []string{"b", testidp.ClientID}, "azp": testidp.ClientID}))
	if _, err := exchange(p, idp, many); err != nil {
		t.Errorf("issued to ginkgo, with several audiences: %v", err)
	}

	// Keys that can't be the signer are passed over; a rotated key is found at once.
	jwk := func(kid string, change map[string]any) map[string]any {
		k := testidp.JWK(idp.Key, kid)
		for n, v := range change {
			k[n] = v
		}
		return k
	}
	junk := []map[string]any{jwk("", map[string]any{"kty": "EC"}), jwk("", map[string]any{"use": "enc"}),
		jwk("", map[string]any{"n": "!"}), jwk("", map[string]any{"e": "!"}), jwk("", map[string]any{"e": "AQABAQAB"}),
		jwk("", map[string]any{"n": "", "e": ""})}
	noKid := testidp.Sign(idp.Key, map[string]any{"alg": "RS256"}, claims)
	idp.Keys = junk
	if _, err := exchange(p, idp, noKid); !errors.Is(err, auth.ErrProvider) {
		t.Errorf("no usable key: %v", err)
	}
	idp.Keys = append(junk, testidp.JWK(other, "k0"), testidp.JWK(idp.Key, "k1"))
	for name, token := range map[string]string{"no key id": noKid, "key id": good} {
		if _, err := exchange(p, idp, token); err != nil {
			t.Errorf("%s, among other keys: %v", name, err)
		}
	}
	down := httptest.NewServer(http.NotFoundHandler())
	idp.Discovery["jwks_uri"] = down.URL
	if _, err := exchange(oidc(t, idp, false), idp, good); !errors.Is(err, auth.ErrProvider) {
		t.Errorf("keys not served: %v", err)
	}
	down.Close()
}

func authorize(p *auth.Provider) (string, error) {
	return p.AuthCodeURL(context.Background(), "https://memory.example.com/cb", "st", "v", "n")
}

func TestOIDCDiscovery(t *testing.T) {
	for _, issuer := range []string{"http://id.example.com", "id.example.com", "https://id.example.com/?x=1",
		"https://id.example.com/" + strings.Repeat("x", 500)} {
		if _, err := auth.NewProvider(issuer, "id", "secret", "x"); err == nil {
			t.Errorf("issuer %q was accepted", issuer)
		}
	}

	// An issuer that ends in a slash keeps it, but the document's path has one.
	idp := testidp.New(t)
	idp.Issuer += "/"
	idp.Discovery["issuer"] = idp.Issuer
	if _, err := authorize(oidc(t, idp, false)); err != nil {
		t.Errorf("issuer ending in a slash: %v", err)
	}

	for name, change := range map[string]func(*testidp.IdP){
		"down":           func(i *testidp.IdP) { i.Down = true },
		"another issuer": func(i *testidp.IdP) { i.Discovery["issuer"] = "https://evil.example.com" },
		"plain http":     func(i *testidp.IdP) { i.Discovery["token_endpoint"] = "http://id.example.com/token" },
		"no keys":        func(i *testidp.IdP) { delete(i.Discovery, "jwks_uri") },
	} {
		idp := testidp.New(t)
		doc := idp.Discovery["jwks_uri"]
		change(idp)
		p := oidc(t, idp, false)
		if _, err := authorize(p); !errors.Is(err, auth.ErrProvider) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := p.Exchange(context.Background(), "c", "v", "r", "n"); !errors.Is(err, auth.ErrProvider) {
			t.Errorf("%s, exchange: %v", name, err)
		}
		// A failure isn't remembered: the next sign-in asks again.
		idp.Down = false
		idp.Discovery["issuer"], idp.Discovery["jwks_uri"] = idp.Issuer, doc
		idp.Discovery["token_endpoint"] = idp.Issuer + "/token"
		if _, err := authorize(p); err != nil {
			t.Errorf("%s, once fixed: %v", name, err)
		}
	}

	// A redirect is not followed, wherever it leads.
	target := testidp.New(t)
	moved := httptest.NewServer(http.RedirectHandler(target.Issuer+"/.well-known/openid-configuration",
		http.StatusTemporaryRedirect))
	defer moved.Close()
	p, err := auth.NewProvider(moved.URL, "id", "secret", "x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authorize(p); !errors.Is(err, auth.ErrProvider) || len(target.Hits) != 0 {
		t.Errorf("redirected discovery: %v, %v", err, target.Hits)
	}
}

// TestOIDCTransport: a provider that can't be reached or cuts its answer
// short is reported as that, not as a refusal.
func TestOIDCTransport(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("{")) //nolint:errcheck // the body ends early
	}))
	defer cut.Close()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("<html>")) //nolint:errcheck
	}))
	defer page.Close()
	for issuer, refused := range map[string]bool{gone.URL: false, cut.URL: false, page.URL: true} {
		p, err := auth.NewProvider(issuer, "id", "secret", "x")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := authorize(p); err == nil || errors.Is(err, auth.ErrProvider) != refused {
			t.Errorf("%s: %v", issuer, err)
		}
	}
}
