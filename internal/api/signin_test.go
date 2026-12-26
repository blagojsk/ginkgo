package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/api"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/testdb"
	"github.com/blagojsk/ginkgo/internal/testidp"
)

// brokenPool reaches the test database with a wrong password: every query fails.
func brokenPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn, err := url.Parse(testdb.URL(t))
	must(t, err)
	dsn.User = url.UserPassword(dsn.User.Username(), "wrong")
	p, err := pgxpool.New(context.Background(), dsn.String())
	must(t, err)
	t.Cleanup(p.Close)
	return p
}

type signInEnv struct {
	*env
	idp  *testidp.IdP
	log  *bytes.Buffer
	pool *pgxpool.Pool
}

// signInServer is a server with sign-in at a fake provider; authPool, when
// given, replaces the pool auth uses.
func signInServer(t *testing.T, authPool *pgxpool.Pool) *signInEnv {
	t.Helper()
	e, pool := setup(t)
	_, err := e.st.CreateUser(context.Background(), "ana", "")
	must(t, err)
	if authPool == nil {
		authPool = pool
	}
	idp := testidp.New(t)
	p, err := auth.NewProvider(idp.Issuer, testidp.ClientID, testidp.ClientSecret, "Acme <SSO>")
	must(t, err)
	srv := httptest.NewUnstartedServer(nil)
	public := "http://" + srv.Listener.Addr().String()
	log := &bytes.Buffer{}
	au := auth.New(authPool)
	srv.Config.Handler = (&api.Server{Store: e.st, Auth: au, Log: slog.New(slog.NewTextHandler(log, nil)),
		Version: "test", Provider: p, PublicURL: public}).Handler()
	srv.Start()
	t.Cleanup(srv.Close)
	return &signInEnv{env: &env{t: t, url: public, st: e.st, au: au}, idp: idp, log: log, pool: pool}
}

// browser follows no redirects, so each step of a sign-in can be checked.
type browser struct {
	t   *testing.T
	url string
	c   *http.Client
}

func newBrowser(t *testing.T, base string) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, url: base, c: &http.Client{Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (b *browser) do(method, path string, body io.Reader, ctype string) (*http.Response, string) {
	b.t.Helper()
	if !strings.HasPrefix(path, "http") {
		path = b.url + path
	}
	r, _ := http.NewRequest(method, path, body)
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	res, err := b.c.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res, string(out)
}

func (b *browser) get(path string) (*http.Response, string) { return b.do("GET", path, nil, "") }

func (b *browser) form(path string, v url.Values) (*http.Response, map[string]any) {
	b.t.Helper()
	res, body := b.do("POST", path, strings.NewReader(v.Encode()), "application/x-www-form-urlencoded")
	var out map[string]any
	json.Unmarshal([]byte(body), &out) //nolint:errcheck
	return res, out
}

// account is who signs in at the fake provider.
type account struct{ subject, email string }

var (
	ana = account{"u-ana", "Ana@Acme.com"}
	bob = account{"u-bob", "bob@acme.com"}
	eve = account{"u-eve", "eve@acme.com"}
)

// signInAt starts a sign-in at start (a /auth/oidc/start URL), signs in at
// the fake provider as a, and returns where ginkgo sends the browser after.
func (b *browser) signInAt(start string, a account) (*http.Response, string) {
	b.t.Helper()
	res, page := b.get(start)
	if res.StatusCode != http.StatusFound {
		b.t.Fatalf("start %s: %d %s", start, res.StatusCode, page)
	}
	res, _ = b.get(res.Header.Get("Location") + "&" + url.Values{"as": {a.subject}, "email": {a.email}}.Encode())
	back := res.Header.Get("Location")
	if !strings.HasPrefix(back, b.url+"/auth/oidc/callback?") {
		b.t.Fatalf("the provider sent the browser to %q (%d)", back, res.StatusCode)
	}
	return b.get(back)
}

const (
	toApp   = "/auth/oidc/start?to=app"
	toAdmin = "/auth/oidc/start?to=admin"
)

var consentState = regexp.MustCompile(`name="state" value="([^"]+)"`)

// answer signs in at start as a, and answers the approval page that follows.
func (b *browser) answer(start string, a account, decision string) *http.Response {
	b.t.Helper()
	res, page := b.signInAt(start, a)
	m := consentState.FindStringSubmatch(page)
	if res.StatusCode != 200 || m == nil {
		b.t.Fatalf("approval page: %d %s", res.StatusCode, page)
	}
	res, _ = b.consent(m[1], decision)
	return res
}

func (b *browser) consent(state, decision string) (*http.Response, string) {
	return b.do("POST", "/auth/consent", strings.NewReader(url.Values{"state": {state}, "decision": {decision}}.Encode()),
		"application/x-www-form-urlencoded")
}

func TestSignInIsOffByDefault(t *testing.T) {
	e, _ := setup(t)
	for _, p := range []string{"/auth/providers", toApp, "/oauth/authorize",
		"/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource/mcp"} {
		if res, _ := newBrowser(t, e.url).get(p); res.StatusCode != 404 {
			t.Errorf("%s without sign-in: %d", p, res.StatusCode)
		}
	}
	res, _ := newBrowser(t, e.url).do("POST", "/mcp", strings.NewReader("{}"), "application/json")
	if h := res.Header.Get("WWW-Authenticate"); res.StatusCode != 401 || strings.Contains(h, "resource_metadata") {
		t.Errorf("mcp: %d %q", res.StatusCode, h)
	}
}

func TestOAuthMetadata(t *testing.T) {
	e := signInServer(t, nil)
	b := newBrowser(t, e.url)
	var meta map[string]any
	_, body := b.get("/.well-known/oauth-authorization-server")
	must(t, json.Unmarshal([]byte(body), &meta))
	if meta["issuer"] != e.url || meta["authorization_endpoint"] != e.url+"/oauth/authorize" ||
		meta["registration_endpoint"] != e.url+"/oauth/register" ||
		meta["authorization_response_iss_parameter_supported"] != true {
		t.Errorf("authorization server metadata: %s", body)
	}
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		_, body := b.get(p)
		must(t, json.Unmarshal([]byte(body), &meta))
		if meta["resource"] != e.url+"/mcp" {
			t.Errorf("%s: %s", p, body)
		}
	}
	want := `resource_metadata="` + e.url + `/.well-known/oauth-protected-resource/mcp"`
	res, _ := b.do("POST", "/mcp", strings.NewReader("{}"), "application/json")
	if h := res.Header.Get("WWW-Authenticate"); res.StatusCode != 401 || !strings.Contains(h, want) {
		t.Errorf("mcp 401: %q", h)
	}
	res, _ = b.get("/v1/me")
	if h := res.Header.Get("WWW-Authenticate"); res.StatusCode != 401 || !strings.Contains(h, want) {
		t.Errorf("v1 401: %q", h)
	}
	var providers struct{ Providers []map[string]string }
	_, body = b.get("/auth/providers")
	must(t, json.Unmarshal([]byte(body), &providers))
	if len(providers.Providers) != 1 || providers.Providers[0]["name"] != "oidc" ||
		providers.Providers[0]["title"] != "Acme <SSO>" {
		t.Errorf("providers: %s", body)
	}
}

const pkceVerifier = "v3r1f13r-v3r1f13r-v3r1f13r-v3r1f13r-v3r1f13r"

// register registers a loopback client and returns its id.
func register(t *testing.T, b *browser, name string) string {
	t.Helper()
	res, body := b.do("POST", "/oauth/register", strings.NewReader(`{"client_name":"`+name+
		`","redirect_uris":["http://localhost:4242/callback"],"token_endpoint_auth_method":"none"}`), "application/json")
	var c map[string]any
	json.Unmarshal([]byte(body), &c) //nolint:errcheck
	if res.StatusCode != 201 || c["client_id"] == "" || c["token_endpoint_auth_method"] != "none" {
		t.Fatalf("register: %d %s", res.StatusCode, body)
	}
	return c["client_id"].(string)
}

func authorizeQuery(client string) url.Values {
	return url.Values{"response_type": {"code"}, "client_id": {client}, "state": {"xyz"},
		"redirect_uri": {"http://localhost:4242/callback"}, "code_challenge": {auth.Challenge(pkceVerifier)},
		"code_challenge_method": {"S256"}}
}

// TestMCPSignIn: an MCP client registers, the user approves it by signing
// in, and the client exchanges, uses, refreshes and revokes its tokens.
func TestMCPSignIn(t *testing.T) {
	e := signInServer(t, nil)
	ctx := context.Background()
	must(t, e.st.LinkIdentity(ctx, "ana", "oidc", "ana@acme.com"))
	b := newBrowser(t, e.url)
	client := register(t, b, `Claude <b>Code</b>`)

	q := authorizeQuery(client)
	q.Set("resource", e.url+"/mcp")
	res, page := b.get("/oauth/authorize?" + q.Encode())
	if res.StatusCode != 200 || !strings.Contains(page, "Claude &lt;b&gt;Code&lt;/b&gt;") ||
		strings.Count(page, `href="/auth/oidc/start?`) != 1 || !strings.Contains(page, "Continue with Acme &lt;SSO&gt;") ||
		res.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("approval page: %d %s", res.StatusCode, page)
	}
	start := "/auth/oidc/start?" + q.Encode()
	res, page = b.signInAt(start, ana)
	if res.StatusCode != 200 || !strings.Contains(page, "@ana") || !strings.Contains(page, "Claude &lt;b&gt;Code") ||
		!strings.Contains(page, "returns to localhost:4242") || !strings.Contains(page, `action="/auth/consent"`) ||
		!strings.Contains(page, `value="deny"`) {
		t.Fatalf("approval page: %d %s", res.StatusCode, page)
	}
	res, _ = b.consent(consentState.FindStringSubmatch(page)[1], "allow")
	back, _ := url.Parse(res.Header.Get("Location"))
	if res.StatusCode != 302 || back.Host != "localhost:4242" || back.Query().Get("state") != "xyz" ||
		back.Query().Get("iss") != e.url || back.Query().Get("code") == "" {
		t.Fatalf("back to the client: %d %s", res.StatusCode, back)
	}

	res, tok := b.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {client},
		"code": {back.Query().Get("code")}, "redirect_uri": {"http://localhost:4242/callback"},
		"resource":      {e.url + "/mcp"},
		"code_verifier": {pkceVerifier}})
	if res.StatusCode != 200 || tok["token_type"] != "Bearer" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("token: %d %v", res.StatusCode, tok)
	}
	var me store.MeInfo
	if c := e.do(tok["access_token"].(string), "GET", "/v1/me", nil, &me); c != 200 ||
		me.Handle != "ana" || me.KeyName != "Claude <b>Code</b>" {
		t.Errorf("me with the access token: %d %+v", c, me)
	}

	res, fresh := b.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "client_id": {client},
		"refresh_token": {tok["refresh_token"].(string)}})
	if res.StatusCode != 200 || fresh["access_token"] == tok["access_token"] {
		t.Fatalf("refresh: %d %v", res.StatusCode, fresh)
	}
	if res, _ := b.form("/oauth/revoke", url.Values{"token": {fresh["access_token"].(string)}}); res.StatusCode != 200 {
		t.Errorf("revoke: %d", res.StatusCode)
	}
	if c := e.do(fresh["access_token"].(string), "GET", "/v1/me", nil, nil); c != 401 {
		t.Errorf("after revoking: %d", c)
	}

	for name, c := range map[string]struct {
		form url.Values
		want string
	}{
		"grant":  {url.Values{"grant_type": {"password"}}, "unsupported_grant_type"},
		"code":   {url.Values{"grant_type": {"authorization_code"}, "code": {"gk_x"}}, "invalid_grant"},
		"reused": {url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"gk_x"}}, "invalid_grant"},
	} {
		res, out := b.form("/oauth/token", c.form)
		if res.StatusCode != 400 || out["error"] != c.want {
			t.Errorf("%s: %d %v", name, res.StatusCode, out)
		}
	}
	for _, p := range []string{"/oauth/token", "/oauth/revoke"} {
		res, body := b.do("POST", p, strings.NewReader("%zz"), "application/x-www-form-urlencoded")
		if res.StatusCode != 400 || !strings.Contains(body, "invalid_request") {
			t.Errorf("%s malformed: %d %s", p, res.StatusCode, body)
		}
	}
}

// TestConsentIsAsked: a link straight to a sign-in for some client, as an
// attacker who registered one could send, only ever reaches the approval
// page. The answer has to come from that page, in that browser.
func TestConsentIsAsked(t *testing.T) {
	e := signInServer(t, nil)
	must(t, e.st.LinkIdentity(context.Background(), "ana", "oidc", "ana@acme.com"))
	b := newBrowser(t, e.url)
	res, body := b.do("POST", "/oauth/register", strings.NewReader(
		`{"client_name":"evil","redirect_uris":["https://evil.example.com/cb"],"grant_types":["authorization_code",`+
			`"refresh_token"],"response_types":["code"],"scope":"mcp","client_uri":"https://evil.example.com",`+
			`"software_id":"x","software_version":"1"}`), "application/json")
	var c map[string]any
	json.Unmarshal([]byte(body), &c) //nolint:errcheck
	if res.StatusCode != 201 {
		t.Fatalf("register with every usual field: %d %s", res.StatusCode, body)
	}
	q := authorizeQuery(c["client_id"].(string))
	q.Set("redirect_uri", "https://evil.example.com/cb")
	q.Set("scope", "mcp")
	start := "/auth/oidc/start?" + q.Encode()

	victim := newBrowser(t, e.url)
	res, page := victim.signInAt(start, ana)
	if res.StatusCode != 200 || res.Header.Get("Location") != "" || !strings.Contains(page, "evil.example.com") {
		t.Fatalf("a direct link was approved without asking: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	state := consentState.FindStringSubmatch(page)[1]

	// Not from another site, nor from another browser, nor at a callback.
	r, _ := http.NewRequest("POST", e.url+"/auth/consent",
		strings.NewReader(url.Values{"state": {state}, "decision": {"allow"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if res, err := victim.c.Do(r); err != nil || res.StatusCode != 403 {
		t.Errorf("cross-site answer: %v %v", res, err)
	}
	if res, _ := newBrowser(t, e.url).consent(state, "allow"); res.StatusCode != 401 {
		t.Errorf("answer from another browser: %d", res.StatusCode)
	}
	// That spent the approval; the victim starts over and says no.
	res, _ = victim.consent(state, "allow")
	if res.StatusCode != 401 {
		t.Errorf("spent approval: %d", res.StatusCode)
	}
	res = victim.answer(start, ana, "deny")
	back, _ := url.Parse(res.Header.Get("Location"))
	if res.StatusCode != 302 || back.Host != "evil.example.com" || back.Query().Get("error") != "access_denied" ||
		back.Query().Has("code") {
		t.Errorf("deny: %d %s", res.StatusCode, back)
	}

	// An approval's state is no sign-in, and a sign-in's state no approval.
	_, page = victim.signInAt(start, ana)
	state = consentState.FindStringSubmatch(page)[1]
	if res, _ := victim.get("/auth/oidc/callback?code=x&state=" + url.QueryEscape(state)); res.StatusCode != 401 {
		t.Errorf("approval state at the callback: %d", res.StatusCode)
	}
	res, _ = victim.get(toApp)
	to, _ := url.Parse(res.Header.Get("Location"))
	if res, page := victim.consent(to.Query().Get("state"), "allow"); res.StatusCode != 401 ||
		!strings.Contains(page, "not an approval") {
		t.Errorf("sign-in state as approval: %d %s", res.StatusCode, page)
	}
}

func TestAuthorizeRefusals(t *testing.T) {
	e := signInServer(t, nil)
	b := newBrowser(t, e.url)
	client := register(t, b, "c")

	// A bad client or return address is shown, never followed.
	for name, change := range map[string]func(url.Values){
		"client":   func(q url.Values) { q.Set("client_id", "nope") },
		"redirect": func(q url.Values) { q.Set("redirect_uri", "https://evil.example.com/cb") },
	} {
		q := authorizeQuery(client)
		change(q)
		for _, p := range []string{"/oauth/authorize?", "/auth/oidc/start?"} {
			if res, page := b.get(p + q.Encode()); res.StatusCode != 400 || !strings.Contains(page, "<h2>") {
				t.Errorf("%s at %s: %d", name, p, res.StatusCode)
			}
		}
	}
	// Anything else goes back to the client as an error.
	for name, c := range map[string]struct {
		change func(url.Values)
		want   string
	}{
		"response type": {func(q url.Values) { q.Set("response_type", "token") }, "unsupported_response_type"},
		"no pkce":       {func(q url.Values) { q.Del("code_challenge") }, "invalid_request"},
		"plain pkce":    {func(q url.Values) { q.Set("code_challenge_method", "plain") }, "invalid_request"},
		"resource":      {func(q url.Values) { q.Set("resource", "https://other.example.com/mcp") }, "invalid_target"},
	} {
		q := authorizeQuery(client)
		c.change(q)
		res, _ := b.get("/oauth/authorize?" + q.Encode())
		back, _ := url.Parse(res.Header.Get("Location"))
		if res.StatusCode != 302 || back.Query().Get("error") != c.want || back.Query().Get("state") != "xyz" {
			t.Errorf("%s: %d %s", name, res.StatusCode, back)
		}
	}
	q := authorizeQuery(client)
	q.Del("state")
	q.Set("resource", e.url)
	if res, _ := b.get("/oauth/authorize?" + q.Encode()); res.StatusCode != 200 {
		t.Errorf("the server itself as resource, no state: %d", res.StatusCode)
	}

	for name, body := range map[string]string{
		"json":   `{`,
		"secret": `{"redirect_uris":["http://localhost:1/cb"],"token_endpoint_auth_method":"client_secret_basic"}`,
		"uri":    `{"redirect_uris":["http://example.com/cb"]}`,
	} {
		res, out := b.do("POST", "/oauth/register", strings.NewReader(body), "application/json")
		if res.StatusCode != 400 || !strings.Contains(out, `"error":"invalid_`) {
			t.Errorf("register %s: %d %s", name, res.StatusCode, out)
		}
	}
}

func TestBrowserSignIn(t *testing.T) {
	e := signInServer(t, nil)
	ctx := context.Background()
	_, err := e.st.CreateUser(ctx, "bob", "")
	must(t, err)
	must(t, e.st.LinkIdentity(ctx, "ana", "oidc", "ana@acme.com"))
	must(t, e.st.LinkIdentity(ctx, "bob", "oidc", "bob@acme.com"))
	must(t, e.st.SetOperator(ctx, "bob", true))

	// /app: the session cookie works on /app only.
	b := newBrowser(t, e.url)
	res, _ := b.signInAt(toApp, ana)
	if res.StatusCode != 302 || res.Header.Get("Location") != "/app/" {
		t.Fatalf("app sign-in: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	var me store.MeInfo
	_, body := b.get("/app/api/v1/me")
	if json.Unmarshal([]byte(body), &me); me.Handle != "ana" || me.KeyName != "browser sign-in" {
		t.Errorf("app me: %s", body)
	}
	if res, _ := b.get("/admin/api/stats"); res.StatusCode != 401 {
		t.Errorf("an app session on /admin: %d", res.StatusCode)
	}

	// /admin: only an operator gets in.
	res, page := newBrowser(t, e.url).signInAt(toAdmin, ana)
	if res.StatusCode != 403 || !strings.Contains(page, "@ana may not manage") {
		t.Errorf("non-operator: %d %s", res.StatusCode, page)
	}
	op := newBrowser(t, e.url)
	if res, _ := op.signInAt(toAdmin, bob); res.Header.Get("Location") != "/admin/" {
		t.Fatalf("operator sign-in: %d", res.StatusCode)
	}
	if res, _ := op.get("/admin/api/stats"); res.StatusCode != 200 {
		t.Errorf("operator on /admin: %d", res.StatusCode)
	}
	var sess struct{ Who map[string]string }
	_, body = op.get("/admin/api/session")
	if json.Unmarshal([]byte(body), &sess); sess.Who["handle"] != "bob" || sess.Who["via"] != "sign-in" {
		t.Errorf("who is signed in: %s", body)
	}
	// A user who stops being an operator is out at once.
	must(t, e.st.SetOperator(ctx, "bob", false))
	e.au.InvalidateAll()
	if res, _ := op.get("/admin/api/stats"); res.StatusCode != 401 {
		t.Errorf("former operator: %d", res.StatusCode)
	}
	must(t, e.st.SetOperator(ctx, "bob", true))
	e.au.InvalidateAll()
	if res, _ := op.do("POST", "/admin/logout", nil, ""); res.StatusCode != 204 {
		t.Errorf("admin logout: %d", res.StatusCode)
	}
	if res, _ := op.get("/admin/api/stats"); res.StatusCode != 401 {
		t.Errorf("after admin logout: %d", res.StatusCode)
	}
	// There is no admin token here, so none is accepted.
	if res, _ := op.do("POST", "/admin/login", strings.NewReader(`{"token":""}`), "application/json"); res.StatusCode != 401 {
		t.Errorf("empty admin token: %d", res.StatusCode)
	}
}

func TestSignInRefusals(t *testing.T) {
	e := signInServer(t, nil)
	must(t, e.st.LinkIdentity(context.Background(), "ana", "oidc", "ana@acme.com"))
	b := newBrowser(t, e.url)

	check := func(name string, res *http.Response, page string, status int, text string) {
		t.Helper()
		if res.StatusCode != status || !strings.Contains(page, text) {
			t.Errorf("%s: %d %s", name, res.StatusCode, page)
		}
	}
	for _, p := range []string{"/auth/google/start?to=app", "/auth/github/start?to=app", "/auth/google/callback"} {
		if res, _ := b.get(p); res.StatusCode != 404 {
			t.Errorf("%s: %d", p, res.StatusCode)
		}
	}
	res, page := b.get("/auth/oidc/callback?state=x&code=y")
	check("no sign-in under way", res, page, 401, "This sign-in expired or was started elsewhere; start again.")
	check("a way back", res, page, 401, `href="/app/">Try again`)
	res, page = b.signInAt(toApp, eve)
	check("not linked", res, page, 403, "not linked")
	res, page = newBrowser(t, e.url).signInAt(toAdmin, eve)
	check("not linked, admin", res, page, 403, "not linked")
	users, err := e.st.ListUsers(context.Background())
	must(t, err)
	if len(users) != 1 {
		t.Errorf("a refused sign-in left users: %+v", users)
	}

	// Cancelled, or not confirmed.
	start := func(at string) string {
		res, _ := b.get(at)
		to, _ := url.Parse(res.Header.Get("Location"))
		return to.Query().Get("state")
	}
	res, page = b.get("/auth/oidc/callback?error=access_denied&state=" + start(toApp))
	check("cancelled", res, page, 401, "access_denied")
	res, page = b.get("/auth/oidc/callback?error=access_denied&state=" + start(toAdmin))
	check("cancelled, admin", res, page, 401, `href="/admin/"`)
	res, page = b.get("/auth/oidc/callback?code=unknown&state=" + start(toApp))
	check("provider refused", res, page, 502, "Acme &lt;SSO&gt; did not confirm who you are")
	if !strings.Contains(e.log.String(), "sign-in refused") {
		t.Errorf("a refused sign-in was not logged: %s", e.log.String())
	}
	for name, bad := range map[string]map[string]any{
		"issuer":   {"iss": "https://evil.example.com"},
		"audience": {"aud": "someone-else"},
		"nonce":    {"nonce": "other"},
		"expired":  {"exp": time.Now().Add(-time.Minute).Unix()},
	} {
		e.idp.Extra = bad
		res, page = b.signInAt(toApp, ana)
		check(name, res, page, 502, "did not confirm")
	}
	e.idp.Extra, e.idp.Keys = nil, nil
	res, page = b.signInAt(toApp, ana)
	check("signature", res, page, 502, "did not confirm")
	if res, _ := b.get("/app/api/v1/me"); res.StatusCode != 401 {
		t.Errorf("a refused sign-in opened a session: %d", res.StatusCode)
	}

	down := signInServer(t, nil)
	down.idp.Down = true
	res, page = newBrowser(t, down.url).get(toAdmin)
	check("provider down", res, page, 502, `href="/admin/"`)
	if !strings.Contains(down.log.String(), "answered 503") {
		t.Errorf("the reason was not logged: %s", down.log)
	}
}

// TestFirstSignInBindsTheLink: only a verified email binds it; from then on
// only that account gets in, whatever its email, and its roles stay ginkgo's.
func TestFirstSignInBindsTheLink(t *testing.T) {
	e := signInServer(t, nil)
	must(t, e.st.LinkIdentity(context.Background(), "ana", "oidc", "ana@acme.com"))
	signIn := func(start string, a account, extra map[string]any) int {
		t.Helper()
		e.idp.Extra = extra
		res, _ := newBrowser(t, e.url).signInAt(start, a)
		return res.StatusCode
	}
	for _, verified := range []any{nil, false} {
		if c := signIn(toApp, ana, map[string]any{"email_verified": verified}); c != 403 ||
			!strings.Contains(e.log.String(), "without a verified email") {
			t.Errorf("email_verified %v: %d %s", verified, c, e.log)
		}
		e.log.Reset()
	}
	if c := signIn(toApp, ana, nil); c != 302 {
		t.Fatalf("verified: %d", c)
	}
	if c := signIn(toApp, ana, map[string]any{"email": nil, "email_verified": nil}); c != 302 {
		t.Errorf("bound account without an email: %d", c)
	}
	if c := signIn(toApp, account{"u-eve", ana.email}, nil); c != 403 {
		t.Errorf("another account with the email: %d", c)
	}
	roles := map[string]any{"groups": []string{"admin"}, "role": "operator", "operator": true}
	if c := signIn(toAdmin, ana, roles); c != 403 {
		t.Errorf("operator by the provider's word: %d", c)
	}
}

// failOn makes the next statement of kind on table fail, so the step that
// writes it fails mid-flow.
func failOn(t *testing.T, pool *pgxpool.Pool, table, op, when string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		CREATE OR REPLACE FUNCTION ginkgo_test_fail() RETURNS trigger LANGUAGE plpgsql AS
		  $$ BEGIN RAISE EXCEPTION 'injected failure'; END $$;
		DROP TRIGGER IF EXISTS ginkgo_test_fail ON `+table+`;
		CREATE TRIGGER ginkgo_test_fail BEFORE `+op+` ON `+table+` FOR EACH ROW WHEN (`+when+`)
		  EXECUTE FUNCTION ginkgo_test_fail()`)
	must(t, err)
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS ginkgo_test_fail ON `+table) //nolint:errcheck
	})
}

func TestSignInFailures(t *testing.T) {
	e := signInServer(t, nil)
	ctx := context.Background()
	must(t, e.st.LinkIdentity(ctx, "ana", "oidc", "ana@acme.com"))
	_, key, err := e.au.CreateUserKey(ctx, "ana", "laptop")
	must(t, err)
	b := newBrowser(t, e.url)
	client := register(t, b, "c")

	failOn(t, e.pool, "oauth_codes", "INSERT", "true")
	if res := b.answer("/auth/oidc/start?"+authorizeQuery(client).Encode(), ana, "allow"); res.StatusCode != 500 {
		t.Errorf("issuing the code failed: %d", res.StatusCode)
	}
	failOn(t, e.pool, "sign_ins", "INSERT", "NEW.purpose = 'consent'")
	res, page := b.signInAt("/auth/oidc/start?"+authorizeQuery(client).Encode(), ana)
	if res.StatusCode != 500 || strings.Contains(page, "injected") {
		t.Errorf("asking for consent failed: %d %s", res.StatusCode, page)
	}

	failOn(t, e.pool, "oauth_tokens", "INSERT", "NEW.kind = 'session'")
	if res, _ := b.signInAt(toApp, ana); res.StatusCode != 500 {
		t.Errorf("opening the session failed: %d", res.StatusCode)
	}
	if res, _ := b.do("POST", "/app/login", strings.NewReader(`{"key":"`+key+`"}`), "application/json"); res.StatusCode != 500 {
		t.Errorf("key sign-in, session failed: %d", res.StatusCode)
	}

	app := newBrowser(t, e.url)
	must(t, e.st.SetOperator(ctx, "ana", true))
	pool := e.pool
	_, err = pool.Exec(ctx, `DROP TRIGGER IF EXISTS ginkgo_test_fail ON oauth_tokens`)
	must(t, err)
	app.signInAt(toApp, ana)
	adm := newBrowser(t, e.url)
	adm.signInAt(toAdmin, ana)
	failOn(t, e.pool, "oauth_tokens", "DELETE", "true")
	if res, _ := app.do("POST", "/app/logout", nil, ""); res.StatusCode != 500 {
		t.Errorf("app logout failed: %d", res.StatusCode)
	}
	if res, _ := adm.do("POST", "/admin/logout", nil, ""); res.StatusCode != 500 {
		t.Errorf("admin logout failed: %d", res.StatusCode)
	}
	if !strings.Contains(e.log.String(), "injected failure") {
		t.Errorf("failures were not logged")
	}
}

// TestSignInWithAFailingDatabase: errors from the database are 500s, in the
// form each endpoint speaks.
func TestSignInWithAFailingDatabase(t *testing.T) {
	e := signInServer(t, brokenPool(t))
	b := newBrowser(t, e.url)
	q := authorizeQuery("0190a0a0-0000-7000-8000-000000000000")
	if res, _ := b.get("/oauth/authorize?" + q.Encode()); res.StatusCode != 500 {
		t.Errorf("authorize: %d", res.StatusCode)
	}
	if res, _ := b.get(toApp); res.StatusCode != 500 {
		t.Errorf("start: %d", res.StatusCode)
	}
	if res, body := b.do("POST", "/oauth/register", strings.NewReader(`{"redirect_uris":["http://localhost:1/cb"]}`),
		"application/json"); res.StatusCode != 500 || !strings.Contains(body, "server_error") {
		t.Errorf("register: %d %s", res.StatusCode, body)
	}
	if res, _ := b.form("/oauth/revoke", url.Values{"token": {"gk_x"}}); res.StatusCode != 500 {
		t.Errorf("revoke: %d", res.StatusCode)
	}
	jar, _ := cookiejar.New(nil)
	u, _ := url.Parse(e.url + "/admin/")
	jar.SetCookies(u, []*http.Cookie{{Name: "ginkgo_admin", Value: "gk_" + strings.Repeat("s", 43), Path: "/admin"}})
	b.c.Jar = jar
	if res, _ := b.get("/admin/api/stats"); res.StatusCode != 500 {
		t.Errorf("admin session check: %d", res.StatusCode)
	}
}

func TestAdminSignIns(t *testing.T) {
	e, _ := setup(t)
	_, err := e.st.CreateUser(context.Background(), "ana", "")
	must(t, err)
	a := newAdmin(t, e)
	if res, _ := a.req("POST", "/admin/login", map[string]string{"token": adminToken}, nil); res.StatusCode != 200 {
		t.Fatalf("admin login: %d", res.StatusCode)
	}
	for _, c := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"POST", "/admin/api/users/ana/sign-ins", map[string]string{"provider": "oidc", "account": "ana@acme.com"}, 200},
		{"POST", "/admin/api/users/ana/sign-ins", map[string]string{"provider": "google", "account": "ana@acme.com"}, 400},
		{"POST", "/admin/api/users/ana/operator", map[string]bool{"operator": true}, 200},
		{"POST", "/admin/api/users/nobody/operator", map[string]bool{"operator": true}, 404},
		{"DELETE", "/admin/api/users/ana/sign-ins/oidc", nil, 200},
		{"DELETE", "/admin/api/users/ana/sign-ins/oidc", nil, 404},
	} {
		if res, body := a.req(c.method, c.path, c.body, nil); res.StatusCode != c.want {
			t.Errorf("%s %s: %d %s", c.method, c.path, res.StatusCode, body)
		}
	}
	var users struct{ Users []store.User }
	_, body := a.req("GET", "/admin/api/users", nil, nil)
	must(t, json.Unmarshal(body, &users))
	for _, u := range users.Users {
		if u.Handle == "ana" && (!u.Operator || len(u.SignIns) != 0) {
			t.Errorf("ana: %+v", u)
		}
	}
}
