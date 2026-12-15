package auth_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/blagojsk/ginkgo/internal/auth"
)

// idToken builds an unsigned ID token: ginkgo reads it from the token
// endpoint over TLS and checks the claims, not the signature.
func idToken(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

func googleClaims() map[string]any {
	return map[string]any{"iss": "https://accounts.google.com", "aud": "gid", "exp": time.Now().Add(time.Hour).Unix(),
		"nonce": "n0nce", "sub": "1234", "email": "Ana@Acme.com", "email_verified": true}
}

// fakeProvider answers the token endpoint with tokenBody and the user API
// with userBody, and records the token request's form.
func fakeProvider(t *testing.T, p *auth.Provider, tokenStatus int, tokenBody any, userStatus int, userBody any) *url.Values {
	t.Helper()
	form := &url.Values{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			r.ParseForm() //nolint:errcheck
			*form = r.PostForm
			w.WriteHeader(tokenStatus)
			json.NewEncoder(w).Encode(tokenBody) //nolint:errcheck
		case "/user":
			if r.Header.Get("Authorization") != "Bearer gho_x" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(userStatus)
			json.NewEncoder(w).Encode(userBody) //nolint:errcheck
		}
	}))
	t.Cleanup(srv.Close)
	p.TokenURL, p.UserURL = srv.URL+"/token", srv.URL+"/user"
	return form
}

func TestGoogle(t *testing.T) {
	ctx := context.Background()
	p := auth.Google("gid", "gsecret")
	form := fakeProvider(t, p, 200, map[string]any{"id_token": idToken(googleClaims())}, 0, nil)
	id, err := p.Exchange(ctx, "c0de", "v", "https://memory.example.com/auth/google/callback", "n0nce")
	if err != nil || *id != (auth.Identity{Provider: "google", Subject: "1234", Hint: "ana@acme.com"}) {
		t.Fatalf("identity %+v, %v", id, err)
	}
	if form.Get("code") != "c0de" || form.Get("code_verifier") != "v" || form.Get("client_secret") != "gsecret" ||
		form.Get("grant_type") != "authorization_code" {
		t.Errorf("token request: %v", form)
	}

	u, _ := url.Parse(p.AuthCodeURL("https://memory.example.com/cb", "st", "v", "n0nce"))
	q := u.Query()
	if u.Host != "accounts.google.com" || q.Get("scope") != "openid email" || q.Get("nonce") != "n0nce" ||
		q.Get("code_challenge") != auth.Challenge("v") || q.Get("state") != "st" {
		t.Errorf("auth URL: %s", u)
	}

	p.Now = time.Now // the rest run on an injected clock
	unverified := googleClaims()
	unverified["email_verified"] = false
	fakeProvider(t, p, 200, map[string]any{"id_token": idToken(unverified)}, 0, nil)
	if id, err := p.Exchange(ctx, "c", "v", "r", "n0nce"); err != nil || id.Hint != "" {
		t.Errorf("an unverified email was trusted: %+v, %v", id, err)
	}

	bad := func(change func(map[string]any)) any {
		c := googleClaims()
		change(c)
		return map[string]any{"id_token": idToken(c)}
	}
	for name, body := range map[string]any{
		"error":    map[string]any{"error": "invalid_grant"},
		"no token": map[string]any{},
		"base64":   map[string]any{"id_token": "a.!!!.c"},
		"json":     map[string]any{"id_token": "a." + base64.RawURLEncoding.EncodeToString([]byte("[")) + ".c"},
		"issuer":   bad(func(c map[string]any) { c["iss"] = "https://evil.example.com" }),
		"audience": bad(func(c map[string]any) { c["aud"] = "someone-else" }),
		"expired":  bad(func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() }),
		"nonce":    bad(func(c map[string]any) { c["nonce"] = "other" }),
		"subject":  bad(func(c map[string]any) { c["sub"] = "" }),
	} {
		fakeProvider(t, p, 200, body, 0, nil)
		if _, err := p.Exchange(ctx, "c", "v", "r", "n0nce"); !errors.Is(err, auth.ErrProvider) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	fakeProvider(t, p, 400, map[string]any{"error": "invalid_grant"}, 0, nil)
	if _, err := p.Exchange(ctx, "c", "v", "r", "n0nce"); !errors.Is(err, auth.ErrProvider) {
		t.Errorf("a 400 answer: %v", err)
	}
}

func TestGitHub(t *testing.T) {
	ctx := context.Background()
	p := auth.GitHub("ghid", "ghsecret")
	p.HTTP = &http.Client{Timeout: 5 * time.Second}
	fakeProvider(t, p, 200, map[string]any{"access_token": "gho_x"}, 200, map[string]any{"id": 42, "login": "Ana-GH"})
	id, err := p.Exchange(ctx, "c", "v", "r", "")
	if err != nil || *id != (auth.Identity{Provider: "github", Subject: "42", Hint: "ana-gh"}) {
		t.Fatalf("identity %+v, %v", id, err)
	}
	u, _ := url.Parse(p.AuthCodeURL("https://memory.example.com/cb", "st", "v", "n"))
	if u.Host != "github.com" || u.Query().Has("scope") || u.Query().Has("nonce") {
		t.Errorf("auth URL: %s", u)
	}

	for name, f := range map[string]func(){
		"no access token": func() { fakeProvider(t, p, 200, map[string]any{}, 200, nil) },
		"user API refuses": func() {
			fakeProvider(t, p, 200, map[string]any{"access_token": "gho_other"}, 200, nil)
		},
		"user without id": func() {
			fakeProvider(t, p, 200, map[string]any{"access_token": "gho_x"}, 200, map[string]any{"login": "ana"})
		},
		"not JSON": func() { fakeProvider(t, p, 200, "a string", 200, nil) },
	} {
		f()
		if _, err := p.Exchange(ctx, "c", "v", "r", ""); !errors.Is(err, auth.ErrProvider) {
			t.Errorf("%s: got %v", name, err)
		}
	}

	// Transport failures are reported, not dressed up as refusals.
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	p.TokenURL = down.URL
	if _, err := p.Exchange(ctx, "c", "v", "r", ""); err == nil || errors.Is(err, auth.ErrProvider) {
		t.Errorf("provider down: %v", err)
	}
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("{")) //nolint:errcheck // the body ends early
	}))
	defer cut.Close()
	p.TokenURL = cut.URL
	p.HTTP = nil // the default client
	if _, err := p.Exchange(ctx, "c", "v", "r", ""); err == nil || !strings.HasPrefix(err.Error(), "github: ") {
		t.Errorf("body cut short: %v", err)
	}
}
