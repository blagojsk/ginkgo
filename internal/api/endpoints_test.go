package api_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/blagojsk/ginkgo/internal/api"
	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

// TestAdminEndpoints covers the operator API routes the UI uses.
func TestAdminEndpoints(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	a := newAdmin(t, e)
	if res, _ := a.req("POST", "/admin/login", "not an object", nil); res.StatusCode != 400 {
		t.Errorf("login with a malformed body: %d", res.StatusCode)
	}
	a.req("POST", "/admin/login", map[string]string{"token": adminToken}, nil)
	call := func(method, path string, body any, status int) map[string]any {
		t.Helper()
		res, b := a.req(method, path, body, nil)
		var out map[string]any
		if res.StatusCode != status || json.Unmarshal(b, &out) != nil {
			t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, b)
		}
		return out
	}
	count := func(out map[string]any, field string) int { l, _ := out[field].([]any); return len(l) }

	if out := call("GET", "/admin/api/session", nil, 200); out["ok"] != true || out["version"] != "test" {
		t.Errorf("session: %v", out)
	}
	call("POST", "/admin/api/orgs", map[string]string{"slug": "globex", "name": "Globex"}, 201)
	if out := call("GET", "/admin/api/orgs", nil, 200); count(out, "orgs") != 2 {
		t.Errorf("orgs: %v", out)
	}
	call("POST", "/admin/api/orgs", map[string]any{"slug": "x", "extra": 1}, 400)
	call("DELETE", "/admin/api/workspaces/acme/payments/members/bob", nil, 200)
	call("DELETE", "/admin/api/orgs/acme/members/cat", nil, 200)
	if out := call("GET", "/admin/api/orgs/acme", nil, 200); count(out, "people") != 2 {
		t.Errorf("acme after removals: %v", out)
	}
	if out := call("GET", "/admin/api/users", nil, 200); count(out, "users") != 4 {
		t.Errorf("users: %v", out)
	}
	if out := call("POST", "/admin/api/keys", map[string]string{"owner": "globex", "name": "ci"}, 201); !strings.HasPrefix(
		out["secret"].(string), "gk_") || out["key"].(map[string]any)["kind"] != "org" {
		t.Errorf("org key: %v", out)
	}
	if out := call("GET", "/admin/api/keys", nil, 200); count(out, "keys") != 7 {
		t.Errorf("keys: %v", out)
	}
	if out := call("PATCH", "/admin/api/memories/"+w.org.ID, map[string]string{"content": "acme rule: tabs"},
		200); out["content"] != "acme rule: tabs" {
		t.Errorf("update: %v", out)
	}
	call("PATCH", "/admin/api/memories/"+w.org.ID, map[string]any{"bogus": 1}, 400)

	if res, b := a.req("GET", "/admin/app.js", nil, nil); res.StatusCode != 200 || !bytes.Contains(b, []byte("textContent")) {
		t.Errorf("app.js: %d", res.StatusCode)
	}
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if res, err := noFollow.Get(e.url + "/admin"); err != nil || res.StatusCode != 301 ||
		res.Header.Get("Location") != "/admin/" {
		t.Errorf("/admin: %v %v", res, err)
	}
}

// TestBadRequests: malformed bodies and failed deletes get coded errors.
func TestBadRequests(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	for _, c := range []struct{ method, path string }{
		{"PATCH", "/v1/memories/" + w.anaUser.ID},
		{"POST", "/v1/memories/" + w.anaUser.ID + "/promote"},
	} {
		status, _, b := e.raw(w.ana, c.method, c.path, `{"layer":`, nil)
		if status != 400 || b.Error.Code != apperr.Invalid {
			t.Errorf("%s %s: %d %+v", c.method, c.path, status, b.Error)
		}
	}
	if status, _, b := e.raw(w.bob, "DELETE", "/v1/memories/"+w.anaUser.ID, "", nil); status != 404 ||
		b.Error.Code != apperr.NotFound {
		t.Errorf("bob deleting ana's memory: %d %+v", status, b.Error)
	}
}

// TestMCPTools: update_memory and metadata, and tokens MCP refuses.
func TestMCPTools(t *testing.T) {
	e, pool := setup(t)
	w := build(t, e)
	cs := mcpSession(t, e, w.ana, "acme/payments")
	m, isErr := call(t, cs, "remember", map[string]any{"content": "x", "layer": "user", "metadata": map[string]any{"a": 1}})
	if isErr || m["metadata"].(map[string]any)["a"] != float64(1) {
		t.Fatalf("remember with metadata: %v", m)
	}
	out, isErr := call(t, cs, "update_memory", map[string]any{"id": m["id"], "content": "y", "metadata": map[string]any{
		"b": 2}})
	if isErr || out["content"] != "y" || out["metadata"].(map[string]any)["b"] != float64(2) {
		t.Errorf("update_memory: %v", out)
	}
	if out, isErr := call(t, cs, "update_memory", map[string]any{"id": m["id"], "tags": []string{"t"}}); isErr ||
		out["content"] != "y" {
		t.Errorf("update_memory without metadata: %v", out)
	}

	post := func(url, key string) int {
		req, _ := http.NewRequest("POST", url+"/mcp", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		testdb.Must(t, err)
		res.Body.Close()
		return res.StatusCode
	}
	if c := post(e.url, "gk_"+strings.Repeat("x", 43)); c != 401 {
		t.Errorf("unknown key: %d", c)
	}
	// A database failure while verifying is logged, and the request refused.
	broken := testdb.Open(t)
	broken.Close()
	var logged bytes.Buffer
	srv := httptest.NewServer((&api.Server{Store: store.New(pool), Auth: auth.New(broken),
		Log: slog.New(slog.NewTextHandler(&logged, nil))}).Handler())
	t.Cleanup(srv.Close)
	if c := post(srv.URL, w.ana); c < 400 || !strings.Contains(logged.String(), "verify token") {
		t.Errorf("verify failing: %d %s", c, logged.String())
	}
}
