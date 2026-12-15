package api_test

// Integration tests. They need a disposable PostgreSQL 18 database:
//
//	GINKGO_TEST_DATABASE_URL=postgres://postgres:ginkgo@localhost:55432/ginkgo?sslmode=disable go test ./...
//
// `make test` starts one in Docker. Without the variable the tests are skipped.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/blagojsk/ginkgo/internal/api"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/db"
	"github.com/blagojsk/ginkgo/internal/store"
)

const adminToken = "test-admin-token-0123456789-abcdefghij"

type env struct {
	t     *testing.T
	url   string
	st    *store.Store
	au    *auth.Auth
	extra map[string]string // headers on every request
}

func setup(t *testing.T) (*env, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("GINKGO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("GINKGO_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn, 8)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS memories, api_keys, scopes, workspace_members, workspaces,
		org_members, users, orgs, agents, spaces, schema_migrations,
		user_identities, oauth_clients, oauth_tokens, oauth_codes, sign_ins CASCADE;
		CREATE EXTENSION IF NOT EXISTS pg_trgm`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	st, au := store.New(pool), auth.New(pool)
	srv := httptest.NewServer((&api.Server{
		Store: st, Auth: au, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Version: "test", AdminToken: adminToken,
	}).Handler())
	t.Cleanup(srv.Close)
	return &env{t: t, url: srv.URL, st: st, au: au}, pool
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (e *env) userKey(handle string) string {
	_, key, err := e.au.CreateUserKey(context.Background(), handle, "test")
	must(e.t, err)
	return key
}

func (e *env) orgKey(owner string) string {
	_, key, err := e.au.CreateOrgKey(context.Background(), owner, "test")
	must(e.t, err)
	return key
}

func (e *env) do(key, method, path string, body any, out any) int {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.url+path, rd)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range e.extra {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	if out != nil && res.StatusCode < 300 && res.StatusCode != 204 {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			e.t.Fatal(err)
		}
	}
	return res.StatusCode
}

type list struct {
	Memories []store.Memory `json:"memories"`
}

func (e *env) remember(key string, m store.NewMemory) store.Memory {
	e.t.Helper()
	var out store.Memory
	if c := e.do(key, "POST", "/v1/memories", m, &out); c != 201 {
		e.t.Fatalf("remember %q in %s: %d", m.Content, m.Layer, c)
	}
	return out
}

func (e *env) search(key string, q store.Query) []store.Memory {
	e.t.Helper()
	var l list
	if c := e.do(key, "POST", "/v1/search", q, &l); c != 200 {
		e.t.Fatalf("search %+v: %d", q, c)
	}
	return l.Memories
}

func contents(ms []store.Memory) []string {
	out := []string{}
	for _, m := range ms {
		out = append(out, m.Content)
	}
	sort.Strings(out)
	return out
}

// world: org acme with ana (owner), bob (member), cat (member);
// workspaces acme/payments (ana writer, bob writer, cat reader) and
// acme/web (bob only); eve belongs to no org.
type world struct {
	ana, bob, cat, eve, acme, payKey                               string
	org, anaUser, payWS, anaPay, bobUser, webWS, eveUser, anaNotes store.Memory
}

func build(t *testing.T, e *env) *world {
	ctx := context.Background()
	_, err := e.st.CreateOrg(ctx, "acme", "Acme")
	must(t, err)
	for _, h := range []string{"ana", "bob", "cat", "eve"} {
		_, err := e.st.CreateUser(ctx, h, "")
		must(t, err)
	}
	must(t, e.st.SetOrgMember(ctx, "acme", "ana", "owner"))
	must(t, e.st.SetOrgMember(ctx, "acme", "bob", "member"))
	must(t, e.st.SetOrgMember(ctx, "acme", "cat", "member"))
	for _, ws := range []string{"acme/payments", "acme/web"} {
		_, err := e.st.CreateWorkspace(ctx, ws, "")
		must(t, err)
	}
	must(t, e.st.SetWorkspaceMember(ctx, "acme/payments", "ana", "writer"))
	must(t, e.st.SetWorkspaceMember(ctx, "acme/payments", "bob", "writer"))
	must(t, e.st.SetWorkspaceMember(ctx, "acme/payments", "cat", "reader"))
	must(t, e.st.SetWorkspaceMember(ctx, "acme/web", "bob", "writer"))

	w := &world{ana: e.userKey("ana"), bob: e.userKey("bob"), cat: e.userKey("cat"), eve: e.userKey("eve"),
		acme: e.orgKey("acme"), payKey: e.orgKey("acme/payments")}
	w.org = e.remember(w.ana, store.NewMemory{Layer: "org", Workspace: "acme/payments", Content: "acme rule: indent with tabs", Key: "code-style.indent", Tags: []string{"style"}})
	w.anaUser = e.remember(w.ana, store.NewMemory{Layer: "user", Content: "ana likes 8-wide indent", Key: "code-style.indent"})
	w.payWS = e.remember(w.ana, store.NewMemory{Layer: "workspace", Workspace: "acme/payments", Content: "payments: indent with 4 spaces", Key: "code-style.indent"})
	w.anaPay = e.remember(w.ana, store.NewMemory{Layer: "user@workspace", Workspace: "acme/payments", Content: "ana in payments: indent with 2 spaces", Key: "code-style.indent"})
	w.bobUser = e.remember(w.bob, store.NewMemory{Layer: "user", Content: "bob private note about indent"})
	w.webWS = e.remember(w.bob, store.NewMemory{Layer: "workspace", Workspace: "acme/web", Content: "web workspace secret indent"})
	w.eveUser = e.remember(w.eve, store.NewMemory{Layer: "user", Content: "eve note about indent"})
	w.anaNotes = e.remember(w.ana, store.NewMemory{Layer: "user@workspace", Workspace: "~/notes", Content: "ana personal workspace indent note"})
	return w
}

// TestIsolation: lookups go up, never down; nobody reads another user's layers.
func TestIsolation(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	all := map[string]store.Memory{"org": w.org, "anaUser": w.anaUser, "payWS": w.payWS, "anaPay": w.anaPay,
		"bobUser": w.bobUser, "webWS": w.webWS, "eveUser": w.eveUser, "anaNotes": w.anaNotes}
	canRead := map[string][]string{
		"ana":    {"org", "anaUser", "payWS", "anaPay", "anaNotes"},
		"bob":    {"org", "payWS", "bobUser", "webWS"},
		"cat":    {"org", "payWS"},
		"eve":    {"eveUser"},
		"acme":   {"org"},          // org key: org layer only, never down into workspaces or users
		"payKey": {"org", "payWS"}, // workspace-pinned key: its workspace + up
	}
	keys := map[string]string{"ana": w.ana, "bob": w.bob, "cat": w.cat, "eve": w.eve, "acme": w.acme, "payKey": w.payKey}
	for who, key := range keys {
		for name, m := range all {
			want := 404
			if slices.Contains(canRead[who], name) {
				want = 200
			}
			if c := e.do(key, "GET", "/v1/memories/"+m.ID, nil, nil); c != want {
				t.Errorf("%s GET %s: got %d want %d", who, name, c, want)
			}
		}
	}

	// A bare workspace name is an error, not a silent personal workspace.
	if c := e.do(w.bob, "POST", "/v1/search", store.Query{Workspace: "payments"}, nil); c != 400 {
		t.Errorf("bare workspace name: %d", c)
	}
	// Reading an unknown personal workspace finds nothing and creates nothing.
	if got := e.search(w.bob, store.Query{Workspace: "~/scratch", Layers: []string{"user@workspace"}}); len(got) != 0 {
		t.Errorf("unknown personal workspace: %v", got)
	}
	var me store.MeInfo
	e.do(w.bob, "GET", "/v1/me", nil, &me)
	if _, ok := me.Workspaces["~/scratch"]; ok {
		t.Error("a read created a personal workspace")
	}

	// Context rules.
	if c := e.do(w.ana, "POST", "/v1/search", store.Query{Workspace: "acme/web"}, nil); c != 403 {
		t.Errorf("ana using acme/web as context: %d", c)
	}
	if c := e.do(w.acme, "POST", "/v1/search", store.Query{Workspace: "acme/payments"}, nil); c != 403 {
		t.Errorf("unpinned org key using a workspace context: %d", c)
	}
	// Without a workspace a user sees org + own global layers only.
	got := contents(e.search(w.ana, store.Query{Text: "indent", IncludeShadowed: true}))
	if want := []string{"acme rule: indent with tabs", "ana likes 8-wide indent"}; !slices.Equal(got, want) {
		t.Errorf("ana without workspace: %v", got)
	}
	// all=true: everything ana can reach.
	got = contents(e.search(w.ana, store.Query{All: true, IncludeShadowed: true}))
	if len(got) != 5 {
		t.Errorf("ana all: %v", got)
	}
	// Eve never sees acme.
	if got := contents(e.search(w.eve, store.Query{Text: "indent", All: true})); !slices.Equal(got, []string{"eve note about indent"}) {
		t.Errorf("eve: %v", got)
	}
}

// TestPrecedence: org < user < workspace < user@workspace, applied by key.
func TestPrecedence(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)

	res := e.search(w.ana, store.Query{Text: "indent", Workspace: "acme/payments"})
	if len(res) != 1 || res[0].ID != w.anaPay.ID || res[0].Shadows != 3 || res[0].Precedence != 4 || res[0].Layer != "user@workspace" {
		t.Fatalf("ana in payments: %+v", res)
	}
	// include_shadowed shows the chain, each pointing at the winner.
	res = e.search(w.ana, store.Query{Text: "indent", Workspace: "acme/payments", IncludeShadowed: true})
	if len(res) != 4 {
		t.Fatalf("shadow chain: %d", len(res))
	}
	for _, m := range res[1:] {
		if m.OverriddenBy != w.anaPay.ID {
			t.Errorf("%s not marked overridden: %+v", m.Layer, m)
		}
	}
	// Bob in payments: the workspace rule beats the org rule; ana's layers are invisible.
	res = e.search(w.bob, store.Query{Text: "indent", Workspace: "acme/payments", Key: "code-style.indent"})
	if len(res) != 1 || res[0].ID != w.payWS.ID || res[0].Shadows != 1 {
		t.Errorf("bob in payments: %+v", res)
	}
	// Ana outside workspaces: her user layer beats org.
	res = e.search(w.ana, store.Query{Key: "code-style.indent"})
	if len(res) != 1 || res[0].ID != w.anaUser.ID {
		t.Errorf("ana global: %+v", res)
	}
	// A1: workspace beats user-global. Remove ana's workspace override.
	if c := e.do(w.ana, "DELETE", "/v1/memories/"+w.anaPay.ID, nil, nil); c != 204 {
		t.Fatalf("delete override: %d", c)
	}
	res = e.search(w.ana, store.Query{Text: "indent", Workspace: "acme/payments", Key: "code-style.indent"})
	if len(res) != 1 || res[0].ID != w.payWS.ID {
		t.Errorf("A1 workspace over user: %+v", res)
	}
	// A matching memory that is overridden is replaced by its override even
	// when the override doesn't match the query text.
	res = e.search(w.ana, store.Query{Text: "tabs", Workspace: "acme/payments"})
	if len(res) != 1 || res[0].ID != w.payWS.ID {
		t.Errorf("override replaces a matching shadowed memory: %+v", res)
	}
	// An explicit layer filter shows that layer as stored.
	res = e.search(w.ana, store.Query{Workspace: "acme/payments", Layers: []string{"org"}})
	if len(res) != 1 || res[0].ID != w.org.ID {
		t.Errorf("layer filter: %+v", res)
	}
	// all=true spans unrelated contexts, so no overrides apply: bob sees both
	// the org rule and the payments rule.
	res = e.search(w.bob, store.Query{All: true, Key: "code-style.indent"})
	if len(res) != 2 {
		t.Errorf("bob all=true: %+v", res)
	}
	// Equal precedence never shadows: two orgs with the same key both show.
	ctx := context.Background()
	_, err := e.st.CreateOrg(ctx, "lumen", "")
	must(t, err)
	must(t, e.st.SetOrgMember(ctx, "lumen", "ana", "member"))
	e.remember(e.orgKey("lumen"), store.NewMemory{Layer: "org", Content: "lumen deploys on Mondays", Key: "deploy.window"})
	e.remember(w.acme, store.NewMemory{Layer: "org", Content: "acme deploys on Tuesdays", Key: "deploy.window"})
	res = e.search(w.ana, store.Query{Key: "deploy.window"})
	if got := contents(res); !slices.Equal(got, []string{"acme deploys on Tuesdays", "lumen deploys on Mondays"}) {
		t.Errorf("equal precedence: %v", got)
	}
	// Remembering an existing key in the same layer replaces it in place.
	again := e.remember(w.ana, store.NewMemory{Layer: "user", Content: "ana now likes 3-wide indent", Key: "code-style.indent"})
	if again.ID != w.anaUser.ID || again.Content != "ana now likes 3-wide indent" {
		t.Errorf("key upsert: %+v", again)
	}
}

func TestWriteRules(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	cases := []struct {
		who, key string
		m        store.NewMemory
		want     int
	}{
		{"bob org (member, not admin)", w.bob, store.NewMemory{Layer: "org", Org: "acme", Content: "x"}, 403},
		{"cat workspace (reader)", w.cat, store.NewMemory{Layer: "workspace", Workspace: "acme/payments", Content: "x"}, 403},
		{"cat user@workspace (reader may keep own notes)", w.cat, store.NewMemory{Layer: "user@workspace", Workspace: "acme/payments", Content: "x"}, 201},
		{"workspace layer without workspace", w.bob, store.NewMemory{Layer: "workspace", Content: "x"}, 400},
		{"no layer", w.bob, store.NewMemory{Content: "x"}, 400},
		{"personal workspace has no shared layer", w.ana, store.NewMemory{Layer: "workspace", Workspace: "~/notes", Content: "x"}, 400},
		{"org key personal layer", w.acme, store.NewMemory{Layer: "user", Content: "x"}, 403},
		{"org key org layer", w.acme, store.NewMemory{Layer: "org", Content: "x"}, 201},
		{"pinned key org layer", w.payKey, store.NewMemory{Layer: "org", Content: "x"}, 403},
		{"pinned key its workspace", w.payKey, store.NewMemory{Layer: "workspace", Workspace: "acme/payments", Content: "x"}, 201},
		{"eve into acme workspace", w.eve, store.NewMemory{Layer: "user@workspace", Workspace: "acme/payments", Content: "x"}, 403},
	}
	for _, c := range cases {
		if got := e.do(c.key, "POST", "/v1/memories", c.m, nil); got != c.want {
			t.Errorf("%s: got %d want %d", c.who, got, c.want)
		}
	}

	// Update/delete follow write rights; other people's memories look absent.
	txt := "changed"
	for _, c := range []struct {
		who, key, id string
		want         int
	}{
		{"bob edits ana's user memory", w.bob, w.anaUser.ID, 404},
		{"bob edits payments workspace", w.bob, w.payWS.ID, 200},
		{"cat (reader) edits payments workspace", w.cat, w.payWS.ID, 403}, // readable, not writable
		{"bob edits org (not admin)", w.bob, w.org.ID, 403},
		{"ana edits org (owner)", w.ana, w.org.ID, 200},
	} {
		if got := e.do(c.key, "PATCH", "/v1/memories/"+c.id, store.Patch{Content: &txt}, nil); got != c.want {
			t.Errorf("%s: got %d want %d", c.who, got, c.want)
		}
	}
	// Content-only patch leaves key and tags alone.
	var m store.Memory
	e.do(w.ana, "GET", "/v1/memories/"+w.org.ID, nil, &m)
	if m.Content != "changed" || m.Key == nil || *m.Key != "code-style.indent" || !slices.Equal(m.Tags, []string{"style"}) {
		t.Errorf("partial patch: %+v", m)
	}
	// Removing ana from the org cuts her off from its layers at once.
	must(t, e.st.RemoveOrgMember(context.Background(), "acme", "ana"))
	for name, id := range map[string]string{"org": w.org.ID, "payWS": w.payWS.ID, "anaPay": w.anaPay.ID} {
		if c := e.do(w.ana, "GET", "/v1/memories/"+id, nil, nil); c != 404 {
			t.Errorf("ana after leaving acme, %s: %d", name, c)
		}
	}
	if c := e.do(w.ana, "GET", "/v1/memories/"+w.anaNotes.ID, nil, nil); c != 200 {
		t.Errorf("ana personal workspace after leaving acme: %d", c)
	}
}

func TestPromoteAndHeader(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	e.extra = map[string]string{"X-Ginkgo-Workspace": "acme/payments"}
	note := e.remember(w.bob, store.NewMemory{Layer: "user@workspace", Content: "refunds retry after 5s"})
	if note.Scope != "@bob in acme/payments" {
		t.Errorf("header context: %+v", note)
	}
	var promoted store.Memory
	if c := e.do(w.bob, "POST", "/v1/memories/"+note.ID+"/promote", map[string]string{"layer": "workspace"}, &promoted); c != 201 || promoted.Layer != "workspace" {
		t.Fatalf("promote: %d %+v", c, promoted)
	}
	// ana sees the promoted copy, not bob's note.
	res := e.search(w.ana, store.Query{Text: "refunds retry"})
	if len(res) != 1 || res[0].ID != promoted.ID {
		t.Errorf("ana after promote: %+v", res)
	}
	if c := e.do(w.cat, "POST", "/v1/memories/"+note.ID+"/promote", map[string]string{"layer": "workspace"}, nil); c != 404 {
		t.Errorf("cat promoting bob's note: %d", c)
	}
}

type bearer struct {
	key string
	ws  string
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.key)
	if b.ws != "" {
		r.Header.Set("X-Ginkgo-Workspace", b.ws)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func mcpSession(t *testing.T, e *env, key, ws string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: e.url + "/mcp", HTTPClient: &http.Client{Transport: bearer{key, ws}}, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, tool string, args any) (map[string]any, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	var out map[string]any
	if !res.IsError {
		b, _ := json.Marshal(res.StructuredContent)
		json.Unmarshal(b, &out) //nolint:errcheck
	}
	return out, res.IsError
}

func ids(out map[string]any) []string {
	r := []string{}
	ms, _ := out["memories"].([]any)
	for _, m := range ms {
		r = append(r, m.(map[string]any)["id"].(string))
	}
	return r
}

func TestMCP(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	ana := mcpSession(t, e, w.ana, "acme/payments") // workspace from the header, as in an MCP config
	bob := mcpSession(t, e, w.bob, "")
	eve := mcpSession(t, e, w.eve, "")

	tools, err := ana.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) != 7 {
		t.Fatalf("list tools: %v %d", err, len(tools.Tools))
	}
	out, _ := call(t, ana, "recall", map[string]any{"query": "indent"})
	if got := ids(out); !slices.Equal(got, []string{w.anaPay.ID}) {
		t.Errorf("ana recall via header context: %v", got)
	}
	out, _ = call(t, bob, "recall", map[string]any{"query": "indent", "workspace": "acme/payments"})
	if got := ids(out); slices.Contains(got, w.anaPay.ID) || slices.Contains(got, w.anaUser.ID) || !slices.Contains(got, w.payWS.ID) {
		t.Errorf("bob recall: %v", got)
	}
	out, _ = call(t, eve, "recall", map[string]any{"query": "indent"})
	if got := ids(out); !slices.Equal(got, []string{w.eveUser.ID}) {
		t.Errorf("eve recall: %v", got)
	}
	if _, isErr := call(t, eve, "get_memory", map[string]any{"id": w.org.ID}); !isErr {
		t.Error("eve read acme's org memory")
	}
	if _, isErr := call(t, bob, "forget", map[string]any{"id": w.anaUser.ID}); !isErr {
		t.Error("bob deleted ana's memory")
	}
	if _, isErr := call(t, bob, "remember", map[string]any{"content": "x", "layer": "org", "org": "acme"}); !isErr {
		t.Error("bob wrote the org layer")
	}
	m, isErr := call(t, ana, "remember", map[string]any{"content": "payments deploy needs a feature flag", "layer": "workspace"})
	if isErr || m["scope"] != "acme/payments" {
		t.Errorf("ana remember: %v", m)
	}
	if _, isErr := call(t, ana, "promote_memory", map[string]any{"id": m["id"], "layer": "org"}); isErr {
		t.Error("ana (owner) promote to org failed")
	}

	res, _ := http.Post(e.url+"/mcp", "application/json", bytes.NewReader([]byte(`{}`)))
	if res.StatusCode != 401 {
		t.Errorf("unauthenticated mcp: %d", res.StatusCode)
	}
}

// TestLatency reports p50/p99 for the hot paths over a keep-alive connection.
func TestLatency(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	e, _ := setup(t)
	w := build(t, e)
	layers := []store.NewMemory{{Layer: "user"}, {Layer: "workspace", Workspace: "acme/payments"},
		{Layer: "user@workspace", Workspace: "acme/payments"}, {Layer: "org", Org: "acme"}}
	for i := range 2000 {
		m := layers[i%4]
		m.Content = fmt.Sprintf("memory %d about project %d: the build uses go %d and postgres with tuned indexes", i, i%50, i%7)
		m.Tags = []string{fmt.Sprintf("p%d", i%50)}
		if i%10 == 0 {
			m.Key = fmt.Sprintf("setting.%d", i%40)
		}
		e.remember(w.ana, m)
	}
	measure := func(name string, f func()) {
		var d []time.Duration
		for range 300 {
			s := time.Now()
			f()
			d = append(d, time.Since(s))
		}
		slices.Sort(d)
		t.Logf("%-8s p50=%-10v p99=%v", name, d[len(d)/2], d[len(d)*99/100])
	}
	probe := e.remember(w.ana, store.NewMemory{Layer: "user", Content: "probe"})
	measure("get", func() { e.do(w.ana, "GET", "/v1/memories/"+probe.ID, nil, nil) })
	measure("create", func() {
		e.do(w.ana, "POST", "/v1/memories", store.NewMemory{Layer: "user", Content: "latency probe memory"}, nil)
	})
	measure("list", func() { e.do(w.ana, "GET", "/v1/memories?limit=20&workspace=acme/payments", nil, nil) })
	measure("search", func() {
		e.do(w.ana, "POST", "/v1/search", store.Query{Text: "which postgres indexes for project 7", Workspace: "acme/payments", Limit: 10}, nil)
	})
}
