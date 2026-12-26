package api_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/blagojsk/ginkgo/internal/api"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/testidp"
)

// oidcServer is a server whose only sign-in is a fake OpenID Connect provider.
func oidcServer(t *testing.T) (*signInEnv, *testidp.IdP) {
	t.Helper()
	e, pool := setup(t)
	_, err := e.st.CreateUser(context.Background(), "ana", "")
	must(t, err)
	idp := testidp.New(t)
	p, err := auth.OIDC(idp.Issuer, testidp.ClientID, testidp.ClientSecret, "Acme <SSO>", false)
	must(t, err)
	srv := httptest.NewUnstartedServer(nil)
	public := "http://" + srv.Listener.Addr().String()
	log := &bytes.Buffer{}
	srv.Config.Handler = (&api.Server{Store: e.st, Auth: e.au, Log: slog.New(slog.NewTextHandler(log, nil)),
		Version: "test", Providers: []*auth.Provider{p}, PublicURL: public}).Handler()
	srv.Start()
	t.Cleanup(srv.Close)
	return &signInEnv{env: &env{t: t, url: public, st: e.st, au: e.au}, log: log, pool: pool}, idp
}

// oidcSignIn goes through a sign-in from start; the provider answers with
// ana's claims, changed by extra.
func (b *browser) oidcSignIn(idp *testidp.IdP, start, subject string, extra map[string]any) (*http.Response, string) {
	b.t.Helper()
	res, page := b.get(start)
	to, _ := url.Parse(res.Header.Get("Location"))
	q := to.Query()
	if res.StatusCode != http.StatusFound || !strings.HasPrefix(to.String(), idp.Issuer+"/authorize?") ||
		q.Get("redirect_uri") != b.url+"/auth/oidc/callback" || q.Get("scope") != "openid email" {
		b.t.Fatalf("start %s: %d %s %s", start, res.StatusCode, to, page)
	}
	code := idp.Code(idp.Token(idp.Claims(q.Get("nonce"), subject, "Ana@Acme.com", extra)))
	return b.get("/auth/oidc/callback?" + url.Values{"state": {q.Get("state")}, "code": {code}}.Encode())
}

func TestOIDCBrowserSignIn(t *testing.T) {
	e, idp := oidcServer(t)
	ctx := context.Background()
	const app, admin = "/auth/oidc/start?to=app", "/auth/oidc/start?to=admin"

	// Nobody registers by signing in: with no link, no user and no session.
	b := newBrowser(t, e.url)
	res, page := b.oidcSignIn(idp, app, "u-ana", nil)
	if res.StatusCode != 403 || !strings.Contains(page, "not linked") {
		t.Fatalf("not linked: %d %s", res.StatusCode, page)
	}
	users, err := e.st.ListUsers(ctx)
	must(t, err)
	if len(users) != 1 {
		t.Errorf("users after a refused sign-in: %+v", users)
	}

	// A link is bound only by an email the provider calls verified.
	must(t, e.st.LinkIdentity(ctx, "ana", "oidc", "ana@acme.com"))
	for _, verified := range []any{nil, false} {
		res, page = b.oidcSignIn(idp, app, "u-ana", map[string]any{"email_verified": verified})
		if res.StatusCode != 403 || !strings.Contains(e.log.String(), "without a verified email") {
			t.Errorf("email_verified %v: %d %s", verified, res.StatusCode, page)
		}
	}
	res, _ = b.oidcSignIn(idp, app, "u-ana", nil)
	if res.StatusCode != 302 || res.Header.Get("Location") != "/app/" {
		t.Fatalf("app sign-in: %d", res.StatusCode)
	}
	if res, body := b.get("/app/api/v1/me"); res.StatusCode != 200 || !strings.Contains(body, `"ana"`) {
		t.Errorf("me: %d %s", res.StatusCode, body)
	}

	// Bound: that account needs no email any more, and no other account gets in with it.
	if res, _ := newBrowser(t, e.url).oidcSignIn(idp, app, "u-ana", map[string]any{"email": nil,
		"email_verified": nil}); res.StatusCode != 302 {
		t.Errorf("bound account without an email: %d", res.StatusCode)
	}
	if res, _ := newBrowser(t, e.url).oidcSignIn(idp, app, "u-eve", nil); res.StatusCode != 403 {
		t.Errorf("another account with the email: %d", res.StatusCode)
	}

	// Roles stay in ginkgo, whatever the provider claims.
	roles := map[string]any{"groups": []string{"admin"}, "role": "operator", "operator": true}
	if res, _ := newBrowser(t, e.url).oidcSignIn(idp, admin, "u-ana", roles); res.StatusCode != 403 {
		t.Errorf("operator by claim: %d", res.StatusCode)
	}
	must(t, e.st.SetOperator(ctx, "ana", true))
	op := newBrowser(t, e.url)
	if res, _ := op.oidcSignIn(idp, admin, "u-ana", nil); res.Header.Get("Location") != "/admin/" {
		t.Errorf("operator: %d", res.StatusCode)
	}
	if res, _ := op.get("/admin/api/stats"); res.StatusCode != 200 {
		t.Errorf("operator on /admin: %d", res.StatusCode)
	}
}

func TestOIDCRefusedSignIns(t *testing.T) {
	e, idp := oidcServer(t)
	must(t, e.st.LinkIdentity(context.Background(), "ana", "oidc", "ana@acme.com"))
	b := newBrowser(t, e.url)
	for name, bad := range map[string]map[string]any{
		"issuer":   {"iss": "https://evil.example.com"},
		"audience": {"aud": "someone-else"},
		"nonce":    {"nonce": "other"},
		"expired":  {"exp": time.Now().Add(-time.Minute).Unix()},
	} {
		res, page := b.oidcSignIn(idp, "/auth/oidc/start?to=app", "u-ana", bad)
		if res.StatusCode != 502 || !strings.Contains(page, "Acme &lt;SSO&gt; did not confirm who you are") {
			t.Errorf("%s: %d %s", name, res.StatusCode, page)
		}
	}
	idp.Keys = nil
	if res, _ := b.oidcSignIn(idp, "/auth/oidc/start?to=app", "u-ana", nil); res.StatusCode != 502 {
		t.Errorf("signature: %d", res.StatusCode)
	}
	if res, _ := b.get("/app/api/v1/me"); res.StatusCode != 401 {
		t.Errorf("a refused sign-in opened a session: %d", res.StatusCode)
	}

	down, idp := oidcServer(t)
	idp.Down = true
	res, page := newBrowser(t, down.url).get("/auth/oidc/start?to=admin")
	if res.StatusCode != 502 || !strings.Contains(page, `href="/admin/"`) ||
		!strings.Contains(down.log.String(), "answered 503") {
		t.Errorf("provider down: %d %s\n%s", res.StatusCode, page, down.log)
	}
}

// TestOIDCMCPSignIn: an MCP client gets its tokens through ginkgo's own
// OAuth server, with the provider only saying who the user is.
func TestOIDCMCPSignIn(t *testing.T) {
	e, idp := oidcServer(t)
	must(t, e.st.LinkIdentity(context.Background(), "ana", "oidc", "ana@acme.com"))
	b := newBrowser(t, e.url)
	client := register(t, b, "Claude Code")
	q := authorizeQuery(client)
	res, page := b.get("/oauth/authorize?" + q.Encode())
	if res.StatusCode != 200 || !strings.Contains(page, "Continue with Acme &lt;SSO&gt;") ||
		!strings.Contains(page, `href="/auth/oidc/start?`) {
		t.Fatalf("authorize: %d %s", res.StatusCode, page)
	}
	res, page = b.oidcSignIn(idp, "/auth/oidc/start?"+q.Encode(), "u-ana", nil)
	m := consentState.FindStringSubmatch(page)
	if res.StatusCode != 200 || m == nil || !strings.Contains(page, "@ana") {
		t.Fatalf("approval page: %d %s", res.StatusCode, page)
	}
	res, _ = b.consent(m[1], "allow")
	back, _ := url.Parse(res.Header.Get("Location"))
	res, tok := b.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {client},
		"code": {back.Query().Get("code")}, "redirect_uri": {"http://localhost:4242/callback"},
		"code_verifier": {pkceVerifier}})
	if res.StatusCode != 200 {
		t.Fatalf("token: %d %v", res.StatusCode, tok)
	}
	var me store.MeInfo
	if c := e.do(tok["access_token"].(string), "GET", "/v1/me", nil, &me); c != 200 || me.Handle != "ana" ||
		me.KeyName != "Claude Code" {
		t.Errorf("me with the access token: %d %+v", c, me)
	}
}
