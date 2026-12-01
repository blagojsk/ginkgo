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
	e, pool := setup(t)
	aliceKey := newAgent(t, pool, "team", "alice")
	bobKey := newAgent(t, pool, "team", "bob")
	e.do(aliceKey, "POST", "/v1/memories", store.NewMemory{Content: "alice secret", Tags: []string{"x"}}, nil)
	e.do(bobKey, "POST", "/v1/memories", store.NewMemory{Content: "bob secret"}, nil)
	var pub store.Memory
	e.do(aliceKey, "POST", "/v1/memories", store.NewMemory{Content: "<img src=x onerror=alert(1)>", Visibility: "public", Tags: []string{"x", "y"}}, &pub)

	a := newAdmin(t, e)

	// Not signed in / wrong token / agent key.
	if res, _ := a.req("GET", "/admin/api/stats", nil, nil); res.StatusCode != 401 {
		t.Errorf("stats without session: %d", res.StatusCode)
	}
	if res, _ := a.req("POST", "/admin/login", map[string]string{"token": "wrong"}, nil); res.StatusCode != 401 {
		t.Errorf("wrong token: %d", res.StatusCode)
	}
	if res, _ := a.req("GET", "/admin/api/stats", nil, map[string]string{"Authorization": "Bearer " + aliceKey}); res.StatusCode != 401 {
		t.Errorf("agent key on admin api: %d", res.StatusCode)
	}

	// UI is served with a strict CSP.
	res, body := a.req("GET", "/admin/", nil, nil)
	if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Security-Policy"), "script-src 'self'") || !bytes.Contains(body, []byte("app.js")) {
		t.Errorf("ui: %d csp=%q", res.StatusCode, res.Header.Get("Content-Security-Policy"))
	}

	// Sign in.
	res, _ = a.req("POST", "/admin/login", map[string]string{"token": adminToken}, nil)
	if res.StatusCode != 200 {
		t.Fatalf("login: %d", res.StatusCode)
	}
	if ck := res.Header.Get("Set-Cookie"); !strings.Contains(ck, "HttpOnly") || !strings.Contains(ck, "SameSite=Strict") || strings.Contains(ck, adminToken) {
		t.Errorf("cookie: %s", ck)
	}

	// Admin sees both agents' private memories and the public one.
	var list struct{ Memories []store.AdminMemory }
	_, body = a.req("GET", "/admin/api/memories", nil, nil)
	json.Unmarshal(body, &list) //nolint:errcheck
	if len(list.Memories) != 3 {
		t.Errorf("admin list: %d memories", len(list.Memories))
	}
	_, body = a.req("GET", "/admin/api/memories?visibility=private", nil, nil)
	json.Unmarshal(body, &list) //nolint:errcheck
	if len(list.Memories) != 2 {
		t.Errorf("admin private list: %d", len(list.Memories))
	}

	var st store.Stats
	_, body = a.req("GET", "/admin/api/stats", nil, nil)
	json.Unmarshal(body, &st) //nolint:errcheck
	if st.Memories != 3 || st.Private != 2 || st.Public != 1 || st.AgentsActive != 2 || len(st.Daily) != 30 || st.TopTags[0].Tag != "x" {
		t.Errorf("stats: %+v", st)
	}

	var g store.Graph
	_, body = a.req("GET", "/admin/api/graph", nil, nil)
	json.Unmarshal(body, &g) //nolint:errcheck
	if len(g.Memories) != 3 || len(g.Tags) != 2 {
		t.Errorf("graph: %d memories %d tags", len(g.Memories), len(g.Tags))
	}

	// Cross-site state change is rejected even with a valid session.
	if res, _ := a.req("DELETE", "/admin/api/memories/"+pub.ID, nil, map[string]string{"Sec-Fetch-Site": "cross-site"}); res.StatusCode != 403 {
		t.Errorf("cross-site delete: %d", res.StatusCode)
	}

	// Admin edit: tags only; content stays.
	res, body = a.req("PATCH", "/admin/api/memories/"+pub.ID, map[string]any{"tags": []string{"z"}}, nil)
	var m store.Memory
	json.Unmarshal(body, &m) //nolint:errcheck
	if res.StatusCode != 200 || m.Content != pub.Content || len(m.Tags) != 1 || m.Tags[0] != "z" {
		t.Errorf("admin patch: %d %+v", res.StatusCode, m)
	}

	// The admin cookie grants nothing on the agent API.
	if res, _ := a.req("GET", "/v1/me", nil, nil); res.StatusCode != 401 {
		t.Errorf("admin cookie on /v1: %d", res.StatusCode)
	}

	// Create an agent through the UI API; its key works on /v1.
	var created struct {
		Agent store.Agent
		Key   string
	}
	res, body = a.req("POST", "/admin/api/agents", map[string]string{"space": "team", "name": "carol"}, nil)
	json.Unmarshal(body, &created) //nolint:errcheck
	if res.StatusCode != 201 || !strings.HasPrefix(created.Key, "gk_") {
		t.Fatalf("create agent: %d %s", res.StatusCode, body)
	}
	if res, _ := a.req("POST", "/admin/api/agents", map[string]string{"space": "team", "name": "carol"}, nil); res.StatusCode != 409 {
		t.Errorf("duplicate agent: %d", res.StatusCode)
	}
	if c := e.do(created.Key, "GET", "/v1/me", nil, nil); c != 200 {
		t.Errorf("new key: %d", c)
	}
	// Revoke takes effect immediately (cache evicted), not after the TTL.
	if res, _ := a.req("POST", "/admin/api/agents/"+created.Agent.ID+"/revoke", nil, nil); res.StatusCode != 200 {
		t.Errorf("revoke: %d", res.StatusCode)
	}
	if c := e.do(created.Key, "GET", "/v1/me", nil, nil); c != 401 {
		t.Errorf("revoked key still works: %d", c)
	}

	// Delete, then sign out.
	if res, _ := a.req("DELETE", "/admin/api/memories/"+pub.ID, nil, nil); res.StatusCode != 204 {
		t.Errorf("admin delete: %d", res.StatusCode)
	}
	a.req("POST", "/admin/logout", nil, nil)
	if res, _ := a.req("GET", "/admin/api/stats", nil, nil); res.StatusCode != 401 {
		t.Errorf("after logout: %d", res.StatusCode)
	}
}
