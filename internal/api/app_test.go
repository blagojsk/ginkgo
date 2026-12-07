package api_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/blagojsk/ginkgo/internal/api"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
)

// cookieOf is the value of the one session cookie a's jar holds for path.
func cookieOf(t *testing.T, a *admin, path string) string {
	t.Helper()
	u, err := url.Parse(a.url + path)
	must(t, err)
	cs := a.c.Jar.Cookies(u)
	if len(cs) != 1 {
		t.Fatalf("cookies for %s: %v", path, cs)
	}
	return cs[0].Value
}

// signIn opens a /app session for key in a fresh cookie jar.
func signIn(t *testing.T, e *env, key string) *admin {
	t.Helper()
	u := newAdmin(t, e)
	if res, body := u.req("POST", "/app/login", map[string]string{"key": key}, nil); res.StatusCode != 200 {
		t.Fatalf("login: %d %s", res.StatusCode, body)
	}
	return u
}

func (a *admin) memories(path string) (int, []store.Memory) {
	a.t.Helper()
	res, body := a.req("GET", path, nil, nil)
	var l list
	json.Unmarshal(body, &l) //nolint:errcheck
	return res.StatusCode, l.Memories
}

// TestAppSession: a user key is swapped for an HttpOnly, SameSite=Strict session cookie that holds neither the
// key nor its hash, and the session ends on sign-out and on revocation of the key.
func TestAppSession(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	u := newAdmin(t, e)

	if res, _ := u.req("GET", "/app/api/v1/me", nil, nil); res.StatusCode != 401 {
		t.Errorf("no session: %d", res.StatusCode)
	}
	for _, c := range []struct {
		body string
		want int
	}{
		{`{"key":"gk_wrong"}`, 401},
		{`{"key":"` + w.acme + `"}`, 403}, // an org key has no personal layer to show
		{`{"key":`, 400},
	} {
		req, _ := http.NewRequest("POST", e.url+"/app/login", strings.NewReader(c.body))
		res, err := u.c.Do(req)
		must(t, err)
		res.Body.Close()
		if res.StatusCode != c.want || len(res.Cookies()) != 0 {
			t.Errorf("login %s: %d, cookies %v", c.body, res.StatusCode, res.Cookies())
		}
	}

	_, key, err := e.au.CreateUserKey(context.Background(), "ana", "browser")
	must(t, err)
	res, _ := u.req("POST", "/app/login", map[string]string{"key": key}, nil)
	ck := res.Header.Get("Set-Cookie")
	h := auth.Hash(key)
	if res.StatusCode != 200 || !strings.Contains(ck, "ginkgo_user=") || !strings.Contains(ck, "HttpOnly") ||
		!strings.Contains(ck, "SameSite=Strict") || !strings.Contains(ck, "Path=/app") ||
		strings.Contains(ck, key) || strings.Contains(ck, string(h[:])) {
		t.Fatalf("login: %d %s", res.StatusCode, ck)
	}
	var me store.MeInfo
	res, body := u.req("GET", "/app/api/v1/me", nil, nil)
	json.Unmarshal(body, &me) //nolint:errcheck
	if res.StatusCode != 200 || me.Principal == nil || me.Handle != "ana" || me.Workspaces["~/notes"] != "writer" {
		t.Errorf("me: %d %s", res.StatusCode, body)
	}

	// The session is only as good as the key: revoking it ends the session at once.
	var keys []auth.Key
	keys, err = e.au.ListKeys(context.Background())
	must(t, err)
	for _, k := range keys {
		if k.Owner == "@ana" && k.Name == "browser" {
			must(t, e.au.RevokeKey(context.Background(), k.ID))
		}
	}
	if res, _ := u.req("GET", "/app/api/v1/me", nil, nil); res.StatusCode != 401 {
		t.Errorf("after the key was revoked: %d", res.StatusCode)
	}

	u = signIn(t, e, w.ana)
	if res, _ := u.req("POST", "/app/logout", nil, nil); res.StatusCode != 204 {
		t.Errorf("logout: %d", res.StatusCode)
	}
	if res, _ := u.req("GET", "/app/api/v1/me", nil, nil); res.StatusCode != 401 {
		t.Errorf("after logout: %d", res.StatusCode)
	}
}

// TestAppScope: a user's session reads exactly what their key reads, personal layers included, and never another
// user's memories or a workspace they aren't in. It cannot write.
func TestAppScope(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	ana := signIn(t, e, w.ana)

	code, ms := ana.memories("/app/api/v1/memories?all=true&limit=100")
	got := contents(ms)
	want := contents([]store.Memory{w.org, w.anaUser, w.payWS, w.anaPay, w.anaNotes})
	if code != 200 || strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("ana, everything: %d %q", code, got)
	}
	_, ms = ana.memories("/app/api/v1/memories?all=true&layer=user&layer=user@workspace")
	if strings.Join(contents(ms), "|") != strings.Join(contents([]store.Memory{w.anaUser, w.anaPay, w.anaNotes}), "|") {
		t.Errorf("ana, personal layers: %q", contents(ms))
	}
	// In a workspace context the keyed override applies, as for an agent there.
	if _, ms = ana.memories("/app/api/v1/memories?workspace=acme/payments&key=code-style.indent"); len(ms) != 1 ||
		ms[0].ID != w.anaPay.ID || ms[0].Shadows != 3 {
		t.Errorf("ana in payments: %+v", ms)
	}
	if code, _ := ana.memories("/app/api/v1/memories?workspace=acme/web"); code != 403 {
		t.Errorf("ana in a workspace she isn't in: %d", code)
	}
	for _, m := range []store.Memory{w.anaUser, w.anaPay, w.anaNotes} {
		if res, _ := ana.req("GET", "/app/api/v1/memories/"+m.ID, nil, nil); res.StatusCode != 200 {
			t.Errorf("ana GET her %s memory: %d", m.Layer, res.StatusCode)
		}
	}
	for _, m := range []store.Memory{w.bobUser, w.eveUser, w.webWS} {
		if res, _ := ana.req("GET", "/app/api/v1/memories/"+m.ID, nil, nil); res.StatusCode != 404 {
			t.Errorf("ana GET %q: %d", m.Content, res.StatusCode)
		}
	}

	bob := signIn(t, e, w.bob)
	_, ms = bob.memories("/app/api/v1/memories?all=true&limit=100")
	for _, m := range ms {
		if m.ID == w.anaUser.ID || m.ID == w.anaPay.ID || m.ID == w.anaNotes.ID || m.ID == w.eveUser.ID {
			t.Errorf("bob saw %q", m.Content)
		}
	}

	// Read-only: the writes of /v1 are not mounted here.
	for _, c := range []struct{ method, path string }{
		{"POST", "/app/api/v1/memories"}, {"PATCH", "/app/api/v1/memories/" + w.anaUser.ID},
		{"DELETE", "/app/api/v1/memories/" + w.anaUser.ID}, {"POST", "/app/api/v1/search"},
		{"POST", "/app/api/v1/memories/" + w.anaUser.ID + "/promote"},
	} {
		if res, _ := ana.req(c.method, c.path, map[string]string{"layer": "user", "content": "x"}, nil); res.StatusCode != 405 &&
			res.StatusCode != 404 {
			t.Errorf("%s %s: %d", c.method, c.path, res.StatusCode)
		}
	}
	if c := e.do(w.ana, "GET", "/v1/memories/"+w.anaUser.ID, nil, nil); c != 200 {
		t.Errorf("ana's memory after the refused writes: %d", c)
	}
}

// TestAppIsolation: the user cookie works only on /app/api, the admin cookie never there, and cross-site
// sign-in and sign-out are refused.
func TestAppIsolation(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	ana := signIn(t, e, w.ana)
	op := newAdmin(t, e)
	if res, _ := op.req("POST", "/admin/login", map[string]string{"token": adminToken}, nil); res.StatusCode != 200 {
		t.Fatalf("admin login: %d", res.StatusCode)
	}
	userID, adminID := cookieOf(t, ana, "/app/"), cookieOf(t, op, "/admin/")

	// Whichever name it is sent under, a session works only where it was opened.
	anon := newAdmin(t, e)
	for _, c := range []struct{ path, id string }{
		{"/v1/me", userID}, {"/mcp", userID}, {"/admin/api/stats", userID}, {"/app/api/v1/me", adminID},
	} {
		for _, name := range []string{"ginkgo_user", "ginkgo_admin"} {
			if res, _ := anon.req("GET", c.path, nil, map[string]string{"Cookie": name + "=" + c.id}); res.StatusCode != 401 &&
				res.StatusCode != 405 {
				t.Errorf("%s=%s… on %s: %d", name, c.id[:6], c.path, res.StatusCode)
			}
		}
	}
	if res, _ := anon.req("GET", "/app/api/v1/me", nil, map[string]string{"Cookie": "ginkgo_user=" + userID}); res.StatusCode != 200 {
		t.Errorf("the user session itself: %d", res.StatusCode)
	}

	cross := map[string]string{"Sec-Fetch-Site": "cross-site"}
	if res, _ := ana.req("POST", "/app/login", map[string]string{"key": w.bob}, cross); res.StatusCode != 403 ||
		len(res.Cookies()) != 0 {
		t.Errorf("cross-site login: %d", res.StatusCode)
	}
	if res, _ := ana.req("POST", "/app/logout", nil, cross); res.StatusCode != 403 {
		t.Errorf("cross-site logout: %d", res.StatusCode)
	}
	var me store.MeInfo
	_, body := ana.req("GET", "/app/api/v1/me", nil, nil)
	json.Unmarshal(body, &me) //nolint:errcheck
	if me.Principal == nil || me.Handle != "ana" {
		t.Errorf("after the cross-site attempts: %s", body)
	}
}

// TestAppPage: the page is served with the strict CSP, even with /admin disabled, and serves only its own files
// and the shared ones; the bare origin leads to it.
func TestAppPage(t *testing.T) {
	_, pool := setup(t)
	srv := httptest.NewServer((&api.Server{Store: store.New(pool), Auth: auth.New(pool),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	defer srv.Close()
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	for _, c := range []struct{ path, want string }{{"/", "/app/"}, {"/app", "/app/"}} {
		res, err := noFollow.Get(srv.URL + c.path)
		must(t, err)
		res.Body.Close()
		if res.StatusCode/100 != 3 || res.Header.Get("Location") != c.want {
			t.Errorf("GET %s: %d -> %s", c.path, res.StatusCode, res.Header.Get("Location"))
		}
	}
	for _, c := range []struct {
		path string
		want int
		has  string
	}{
		{"/app/", 200, `src="me.js"`},
		{"/app/me.js", 200, "/app/api/v1"},
		{"/app/lib.js", 200, "function h("},
		{"/app/app.css", 200, "--l-uws"},
		{"/app/leaf.svg", 200, "<svg"},
		{"/app/app.js", 404, ""}, // the operator UI's script is not served here
		{"/app/nope", 404, ""},
	} {
		res, err := http.Get(srv.URL + c.path)
		must(t, err)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		csp := res.Header.Get("Content-Security-Policy")
		if res.StatusCode != c.want || !strings.Contains(string(body), c.has) ||
			!strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") ||
			res.Header.Get("X-Frame-Options") != "DENY" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("GET %s: %d csp=%q", c.path, res.StatusCode, csp)
		}
	}
	if res, _ := http.Get(srv.URL + "/admin/"); res.StatusCode != 404 {
		t.Errorf("/admin without a token: %d", res.StatusCode)
	}
}
