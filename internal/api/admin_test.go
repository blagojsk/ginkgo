package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/blagojsk/ginkgo/internal/api"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
)

type admin struct {
	t   *testing.T
	url string
	c   *http.Client
}

func (a *admin) req(method, path string, body any, hdr map[string]string) (*http.Response, []byte) {
	a.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	r, _ := http.NewRequest(method, a.url+path, rd)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	res, err := a.c.Do(r)
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, b
}

func newAdmin(t *testing.T, e *env) *admin {
	jar, _ := cookiejar.New(nil)
	return &admin{t: t, url: e.url, c: &http.Client{Jar: jar}}
}

func TestAdminDisabledWithoutToken(t *testing.T) {
	_, pool := setup(t)
	srv := httptest.NewServer((&api.Server{Store: store.New(pool), Auth: auth.New(pool),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	defer srv.Close()
	for _, p := range []string{"/admin/", "/admin/api/stats"} {
		res, _ := http.Get(srv.URL + p)
		if res.StatusCode != 404 {
			t.Errorf("GET %s without admin token: %d", p, res.StatusCode)
		}
	}
	res, _ := http.Post(srv.URL+"/admin/login", "application/json", strings.NewReader(`{"token":""}`))
	if res.StatusCode != 404 {
		t.Errorf("login without admin token: %d", res.StatusCode)
	}
}

func TestAdmin(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	xss := e.remember(w.ana, store.NewMemory{Layer: "workspace", Workspace: "acme/payments",
		Content: "<img src=x onerror=alert(1)>", Tags: []string{"x"}})

	a := newAdmin(t, e)
	if res, _ := a.req("GET", "/admin/api/stats", nil, nil); res.StatusCode != 401 {
		t.Errorf("stats without session: %d", res.StatusCode)
	}
	if res, _ := a.req("POST", "/admin/login", map[string]string{"token": "wrong"}, nil); res.StatusCode != 401 {
		t.Errorf("wrong token: %d", res.StatusCode)
	}
	if res, _ := a.req("GET", "/admin/api/stats", nil, map[string]string{"Authorization": "Bearer " + w.ana}); res.StatusCode != 401 {
		t.Errorf("user key on admin api: %d", res.StatusCode)
	}
	res, body := a.req("GET", "/admin/", nil, nil)
	if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Security-Policy"), "script-src 'self'") || !bytes.Contains(body, []byte("app.js")) {
		t.Errorf("ui: %d csp=%q", res.StatusCode, res.Header.Get("Content-Security-Policy"))
	}

	res, _ = a.req("POST", "/admin/login", map[string]string{"token": adminToken}, nil)
	if res.StatusCode != 200 {
		t.Fatalf("login: %d", res.StatusCode)
	}
	if ck := res.Header.Get("Set-Cookie"); !strings.Contains(ck, "HttpOnly") || !strings.Contains(ck, "SameSite=Strict") || strings.Contains(ck, adminToken) {
		t.Errorf("cookie: %s", ck)
	}

	// B1: the operator browses shared layers only...
	var l list
	_, body = a.req("GET", "/admin/api/memories?limit=100", nil, nil)
	json.Unmarshal(body, &l) //nolint:errcheck
	for _, m := range l.Memories {
		if m.Layer != "org" && m.Layer != "workspace" {
			t.Errorf("operator saw a %s memory: %q", m.Layer, m.Content)
		}
	}
	if len(l.Memories) != 4 { // org, payments, web, xss
		t.Errorf("operator shared list: %d", len(l.Memories))
	}
	for _, id := range []string{w.anaUser.ID, w.anaPay.ID, w.bobUser.ID, w.anaNotes.ID} {
		if res, _ := a.req("GET", "/admin/api/memories/"+id, nil, nil); res.StatusCode != 404 {
			t.Errorf("operator GET personal memory: %d", res.StatusCode)
		}
		if res, _ := a.req("DELETE", "/admin/api/memories/"+id, nil, nil); res.StatusCode != 404 {
			t.Errorf("operator DELETE personal memory: %d", res.StatusCode)
		}
	}
	if res, _ := a.req("GET", "/admin/api/memories?layer=user", nil, nil); res.StatusCode != 400 {
		t.Errorf("operator layer=user: %d", res.StatusCode)
	}
	// ...but sees counts for every layer.
	var st store.Stats
	_, body = a.req("GET", "/admin/api/stats", nil, nil)
	json.Unmarshal(body, &st) //nolint:errcheck
	if st.Layers.Org != 1 || st.Layers.Workspace != 3 || st.Layers.User != 3 || st.Layers.UserWorkspace != 2 || len(st.Daily) != 30 || st.Users != 4 {
		t.Errorf("stats: %+v", st)
	}
	var g store.Graph
	_, body = a.req("GET", "/admin/api/graph", nil, nil)
	json.Unmarshal(body, &g) //nolint:errcheck
	if len(g.Memories) != 4 {
		t.Errorf("graph: %d memories", len(g.Memories))
	}

	// CSRF: cross-site writes are rejected even with a valid session.
	if res, _ := a.req("DELETE", "/admin/api/memories/"+xss.ID, nil, map[string]string{"Sec-Fetch-Site": "cross-site"}); res.StatusCode != 403 {
		t.Errorf("cross-site delete: %d", res.StatusCode)
	}
	// The admin cookie grants nothing on the agent API.
	if res, _ := a.req("GET", "/v1/me", nil, nil); res.StatusCode != 401 {
		t.Errorf("admin cookie on /v1: %d", res.StatusCode)
	}

	// Directory management through the UI API.
	for _, step := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"POST", "/admin/api/users", map[string]string{"handle": "dan"}, 201},
		{"POST", "/admin/api/users", map[string]string{"handle": "dan"}, 409},
		{"POST", "/admin/api/users", map[string]string{"handle": "Bad Name"}, 400},
		{"POST", "/admin/api/orgs/acme/members", map[string]string{"user": "dan", "role": "member"}, 200},
		{"POST", "/admin/api/orgs/acme/workspaces", map[string]string{"slug": "infra"}, 201},
		{"POST", "/admin/api/workspaces/acme/infra/members", map[string]string{"user": "dan", "role": "writer"}, 200},
		{"POST", "/admin/api/workspaces/acme/infra/members", map[string]string{"user": "eve"}, 400}, // not in the org
	} {
		if res, body := a.req(step.method, step.path, step.body, nil); res.StatusCode != step.want {
			t.Errorf("%s %s: got %d want %d (%s)", step.method, step.path, res.StatusCode, step.want, body)
		}
	}
	var created struct {
		Key    auth.Key
		Secret string
	}
	res, body = a.req("POST", "/admin/api/keys", map[string]string{"owner": "@dan", "name": "laptop"}, nil)
	json.Unmarshal(body, &created) //nolint:errcheck
	if res.StatusCode != 201 || !strings.HasPrefix(created.Secret, "gk_") {
		t.Fatalf("create key: %d %s", res.StatusCode, body)
	}
	if c := e.do(created.Secret, "POST", "/v1/memories", store.NewMemory{Layer: "workspace", Workspace: "acme/infra", Content: "infra note"}, nil); c != 201 {
		t.Errorf("dan writes infra: %d", c)
	}
	// Revoke takes effect immediately (cache evicted), not after the TTL.
	if res, _ := a.req("POST", "/admin/api/keys/"+created.Key.ID+"/revoke", nil, nil); res.StatusCode != 200 {
		t.Errorf("revoke: %d", res.StatusCode)
	}
	if c := e.do(created.Secret, "GET", "/v1/me", nil, nil); c != 401 {
		t.Errorf("revoked key still works: %d", c)
	}

	if res, _ := a.req("DELETE", "/admin/api/memories/"+xss.ID, nil, nil); res.StatusCode != 204 {
		t.Errorf("admin delete shared: %d", res.StatusCode)
	}
	a.req("POST", "/admin/logout", nil, nil)
	if res, _ := a.req("GET", "/admin/api/stats", nil, nil); res.StatusCode != 401 {
		t.Errorf("after logout: %d", res.StatusCode)
	}
}
