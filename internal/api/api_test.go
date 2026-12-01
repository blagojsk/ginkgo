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
	t   *testing.T
	url string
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
	if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS memories, agents, spaces, schema_migrations CASCADE;
		CREATE EXTENSION IF NOT EXISTS pg_trgm`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&api.Server{
		Store: store.New(pool), Auth: auth.New(pool),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Version: "test",
		AdminToken: adminToken,
	}).Handler())
	t.Cleanup(srv.Close)
	return &env{t: t, url: srv.URL}, pool
}

func newAgent(t *testing.T, pool *pgxpool.Pool, space, name string) string {
	t.Helper()
	_, key, err := auth.CreateAgent(context.Background(), pool, space, name)
	if err != nil {
		t.Fatal(err)
	}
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

func contents(ms []store.Memory) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Content)
	}
	sort.Strings(out)
	return out
}

func TestPublicPrivateSegments(t *testing.T) {
	e, pool := setup(t)
	alice := newAgent(t, pool, "team", "alice")
	bob := newAgent(t, pool, "team", "bob")
	eve := newAgent(t, pool, "other", "eve")

	var priv, pub store.Memory
	if c := e.do(alice, "POST", "/v1/memories", store.NewMemory{Content: "alice private: deploy key lives in vault", Tags: []string{"Ops"}}, &priv); c != 201 {
		t.Fatalf("create private: %d", c)
	}
	if priv.Visibility != "private" || !slices.Equal(priv.Tags, []string{"ops"}) {
		t.Fatalf("defaults: %+v", priv)
	}
	e.do(alice, "POST", "/v1/memories", store.NewMemory{Content: "team convention: deploy on tuesdays", Visibility: "public", Tags: []string{"ops"}}, &pub)
	e.do(bob, "POST", "/v1/memories", store.NewMemory{Content: "bob private note about deploys"}, nil)

	// get
	for _, tc := range []struct {
		key, id string
		want    int
	}{
		{alice, priv.ID, 200}, {alice, pub.ID, 200},
		{bob, priv.ID, 404}, {bob, pub.ID, 200}, // bob sees alice's public, not her private
		{eve, priv.ID, 404}, {eve, pub.ID, 404}, // other space sees nothing
		{"", pub.ID, 401}, {"gk_nope", pub.ID, 401},
	} {
		if c := e.do(tc.key, "GET", "/v1/memories/"+tc.id, nil, nil); c != tc.want {
			t.Errorf("get %s: got %d want %d", tc.id, c, tc.want)
		}
	}

	// list
	var l list
	e.do(bob, "GET", "/v1/memories", nil, &l)
	if got := contents(l.Memories); !slices.Equal(got, []string{"bob private note about deploys", "team convention: deploy on tuesdays"}) {
		t.Errorf("bob list: %v", got)
	}
	e.do(bob, "GET", "/v1/memories?visibility=public", nil, &l)
	if len(l.Memories) != 1 || l.Memories[0].ID != pub.ID {
		t.Errorf("bob public list: %v", contents(l.Memories))
	}
	e.do(bob, "GET", "/v1/memories?visibility=private", nil, &l)
	if got := contents(l.Memories); !slices.Equal(got, []string{"bob private note about deploys"}) {
		t.Errorf("bob private list: %v", got)
	}
	e.do(eve, "GET", "/v1/memories", nil, &l)
	if len(l.Memories) != 0 {
		t.Errorf("eve list: %v", contents(l.Memories))
	}

	// search
	e.do(bob, "POST", "/v1/search", store.Query{Text: "when do we deploy?"}, &l)
	if got := contents(l.Memories); !slices.Equal(got, []string{"bob private note about deploys", "team convention: deploy on tuesdays"}) {
		t.Errorf("bob search: %v", got)
	}
	e.do(alice, "POST", "/v1/search", store.Query{Text: "vault", Tags: []string{"ops"}}, &l)
	if len(l.Memories) == 0 || l.Memories[0].ID != priv.ID || l.Memories[0].Score == nil {
		t.Errorf("alice search: %+v", l.Memories)
	}
	e.do(alice, "POST", "/v1/search", store.Query{Text: "tusdays"}, &l) // typo -> trigram
	if len(l.Memories) != 1 || l.Memories[0].ID != pub.ID {
		t.Errorf("typo search: %v", contents(l.Memories))
	}

	// update / delete: owner only, even for public memories
	newText := "hijacked"
	if c := e.do(bob, "PATCH", "/v1/memories/"+pub.ID, store.Patch{Content: &newText}, nil); c != 404 {
		t.Errorf("bob patch alice public: %d", c)
	}
	if c := e.do(bob, "DELETE", "/v1/memories/"+pub.ID, nil, nil); c != 404 {
		t.Errorf("bob delete alice public: %d", c)
	}
	vis := "public"
	var upd store.Memory
	if c := e.do(alice, "PATCH", "/v1/memories/"+priv.ID, store.Patch{Visibility: &vis}, &upd); c != 200 || upd.Visibility != "public" {
		t.Errorf("alice publish: %d %+v", c, upd)
	}
	if c := e.do(bob, "GET", "/v1/memories/"+priv.ID, nil, nil); c != 200 {
		t.Errorf("bob get after publish: %d", c)
	}
	if c := e.do(alice, "DELETE", "/v1/memories/"+priv.ID, nil, nil); c != 204 {
		t.Errorf("alice delete: %d", c)
	}
	if c := e.do(alice, "GET", "/v1/memories/"+priv.ID, nil, nil); c != 404 {
		t.Errorf("get after delete: %d", c)
	}

	// validation
	if c := e.do(alice, "POST", "/v1/memories", map[string]any{"content": "x", "visibility": "secret"}, nil); c != 400 {
		t.Errorf("bad visibility: %d", c)
	}
	if c := e.do(alice, "POST", "/v1/memories", map[string]any{"content": " "}, nil); c != 400 {
		t.Errorf("empty content: %d", c)
	}
	if c := e.do(alice, "GET", "/v1/memories/not-a-uuid", nil, nil); c != 404 {
		t.Errorf("bad id: %d", c)
	}
}

type bearer struct{ key string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.key)
	return http.DefaultTransport.RoundTrip(r)
}

func mcpSession(t *testing.T, e *env, key string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: e.url + "/mcp", HTTPClient: &http.Client{Transport: bearer{key}}, DisableStandaloneSSE: true,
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

func TestMCP(t *testing.T) {
	e, pool := setup(t)
	alice := mcpSession(t, e, newAgent(t, pool, "team", "alice"))
	bob := mcpSession(t, e, newAgent(t, pool, "team", "bob"))

	tools, err := alice.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) != 5 {
		t.Fatalf("list tools: %v %d", err, len(tools.Tools))
	}

	priv, _ := call(t, alice, "remember", map[string]any{"content": "alice prefers tabs over spaces", "tags": []string{"style"}})
	pub, _ := call(t, alice, "remember", map[string]any{"content": "the staging database is reset nightly", "visibility": "public"})
	if priv["visibility"] != "private" || pub["visibility"] != "public" {
		t.Fatalf("remember: %v %v", priv, pub)
	}

	out, _ := call(t, bob, "recall", map[string]any{"query": "staging database reset"})
	if ms := out["memories"].([]any); len(ms) != 1 || ms[0].(map[string]any)["id"] != pub["id"] {
		t.Errorf("bob recall: %v", out)
	}
	out, _ = call(t, bob, "recall", map[string]any{"query": "tabs spaces"})
	if ms := out["memories"].([]any); len(ms) != 0 {
		t.Errorf("bob recalled alice's private memory: %v", out)
	}
	if _, isErr := call(t, bob, "get_memory", map[string]any{"id": priv["id"]}); !isErr {
		t.Error("bob get_memory on alice private should fail")
	}
	if _, isErr := call(t, bob, "forget", map[string]any{"id": pub["id"]}); !isErr {
		t.Error("bob forget on alice public should fail")
	}
	if _, isErr := call(t, alice, "update_memory", map[string]any{"id": priv["id"], "tags": []string{"style", "editor"}}); isErr {
		t.Error("alice update failed")
	}
	if _, isErr := call(t, alice, "forget", map[string]any{"id": priv["id"]}); isErr {
		t.Error("alice forget failed")
	}

	// unauthenticated MCP is rejected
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
	e, pool := setup(t)
	key := newAgent(t, pool, "bench", "agent")
	for i := range 2000 {
		vis := "private"
		if i%3 == 0 {
			vis = "public"
		}
		e.do(key, "POST", "/v1/memories", store.NewMemory{
			Content:    fmt.Sprintf("memory %d about project %d: the build uses go %d and postgres with tuned indexes", i, i%50, i%7),
			Visibility: vis, Tags: []string{fmt.Sprintf("p%d", i%50)}}, nil)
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
	var m store.Memory
	e.do(key, "POST", "/v1/memories", store.NewMemory{Content: "probe"}, &m)
	measure("get", func() { e.do(key, "GET", "/v1/memories/"+m.ID, nil, nil) })
	measure("create", func() { e.do(key, "POST", "/v1/memories", store.NewMemory{Content: "latency probe memory"}, nil) })
	measure("list", func() { e.do(key, "GET", "/v1/memories?limit=20", nil, nil) })
	measure("search", func() {
		e.do(key, "POST", "/v1/search", store.Query{Text: "which postgres indexes for project 7", Limit: 10}, nil)
	})
}
