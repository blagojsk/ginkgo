package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

// world: org acme (ana owner, bob member), workspace acme/payments (ana
// writer, bob reader), dan in no org, an org key and a payments-pinned key.
type world struct {
	st                       *store.Store
	au                       *auth.Auth
	pool                     *pgxpool.Pool
	ana, bob, dan, acme, pay *store.Principal
}

var ctx = context.Background()

func newWorld(t *testing.T) *world {
	t.Helper()
	pool := testdb.Pool(t)
	w := &world{st: store.New(pool), au: auth.New(pool), pool: pool}
	_, err := w.st.CreateOrg(ctx, "acme", "Acme")
	testdb.Must(t, err)
	for _, h := range []string{"ana", "bob", "dan"} {
		_, err := w.st.CreateUser(ctx, h, "")
		testdb.Must(t, err)
	}
	testdb.Must(t, w.st.SetOrgMember(ctx, "acme", "ana", "owner"))
	testdb.Must(t, w.st.SetOrgMember(ctx, "acme", "bob", ""))
	_, err = w.st.CreateWorkspace(ctx, "acme/payments", "Payments")
	testdb.Must(t, err)
	testdb.Must(t, w.st.SetWorkspaceMember(ctx, "acme/payments", "ana", ""))
	testdb.Must(t, w.st.SetWorkspaceMember(ctx, "acme/payments", "bob", "reader"))
	key := func(k *auth.Key, secret string, err error) *store.Principal {
		t.Helper()
		testdb.Must(t, err)
		p, err := w.au.Verify(ctx, secret)
		testdb.Must(t, err)
		return p
	}
	w.ana = key(w.au.CreateUserKey(ctx, "ana", "laptop"))
	w.bob = key(w.au.CreateUserKey(ctx, "bob", "laptop"))
	w.dan = key(w.au.CreateUserKey(ctx, "dan", "laptop"))
	w.acme = key(w.au.CreateOrgKey(ctx, "acme", "ci"))
	w.pay = key(w.au.CreateOrgKey(ctx, "acme/payments", "deploy"))
	return w
}

func (w *world) create(t *testing.T, p *store.Principal, in store.NewMemory) *store.Memory {
	t.Helper()
	m, err := w.st.Create(ctx, p, in)
	testdb.Must(t, err)
	return m
}

// refused fails unless err is the coded error with exactly these details.
func refused(t *testing.T, what string, err error, code apperr.Code, details apperr.Details) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Code != code || !reflect.DeepEqual(e.Details, details) {
		t.Errorf("%s: got %#v, want %s %v", what, err, code, details)
	}
}

func ptr[T any](v T) *T { return &v }

func ids(ms []*store.Memory) []string {
	out := []string{}
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

func TestWriteValidation(t *testing.T) {
	w := newWorld(t)
	tags33 := make([]string, store.MaxTags+1)
	for _, c := range []struct {
		name    string
		p       *store.Principal
		in      store.NewMemory
		details apperr.Details
	}{
		{"no content", w.ana, store.NewMemory{Layer: "user", Content: " "}, apperr.Details{"field": "content",
			"reason": "required"}},
		{"content too long", w.ana, store.NewMemory{Layer: "user", Content: strings.Repeat("x", store.MaxContent+1)},
			apperr.Details{"field": "content", "reason": "too_long", "max_bytes": store.MaxContent}},
		{"metadata not an object", w.ana, store.NewMemory{Layer: "user", Content: "x",
			Metadata: json.RawMessage(`[1]`)}, apperr.Details{"field": "metadata", "reason": "malformed"}},
		{"metadata too large", w.ana, store.NewMemory{Layer: "user", Content: "x",
			Metadata: json.RawMessage(`{"x":"` + strings.Repeat("x", store.MaxMetadata) + `"}`)},
			apperr.Details{"field": "metadata", "reason": "too_long", "max_bytes": store.MaxMetadata}},
		{"key too long", w.ana, store.NewMemory{Layer: "user", Content: "x", Key: strings.Repeat("k", store.MaxKeyLen+1)},
			apperr.Details{"field": "key", "reason": "too_long", "max_bytes": store.MaxKeyLen}},
		{"too many tags", w.ana, store.NewMemory{Layer: "user", Content: "x", Tags: tags33},
			apperr.Details{"field": "tags", "reason": "too_many", "max": store.MaxTags}},
		{"tag too long", w.ana, store.NewMemory{Layer: "user", Content: "x",
			Tags: []string{strings.Repeat("t", store.MaxTagLen+1)}},
			apperr.Details{"field": "tags", "reason": "too_long", "max_bytes": store.MaxTagLen}},
		{"personal workspace name", w.ana, store.NewMemory{Layer: "user@workspace", Workspace: "~/no spaces",
			Content: "x"}, apperr.Details{"field": "workspace", "reason": "malformed"}},
		{"org layer without an org", w.dan, store.NewMemory{Layer: "org", Content: "x"},
			apperr.Details{"field": "org", "reason": "required"}},
	} {
		_, err := w.st.Create(ctx, c.p, c.in)
		refused(t, c.name, err, apperr.Invalid, c.details)
	}

	// Tags are trimmed, lowercased and deduplicated; empty ones dropped.
	m := w.create(t, w.ana, store.NewMemory{Layer: "user", Content: "x", Tags: []string{" A ", "a", "", "b"}})
	if !slices.Equal(m.Tags, []string{"a", "b"}) || m.Replaced == nil || *m.Replaced {
		t.Errorf("tags: %+v", m)
	}
	// The only org of an owner needs no naming. No tags is an empty list, not null.
	if m := w.create(t, w.ana, store.NewMemory{Layer: "org", Content: "x"}); m.Scope != "acme" || m.Tags == nil {
		t.Errorf("org layer: %+v", m)
	}
}

func TestUpdate(t *testing.T) {
	w := newWorld(t)
	m := w.create(t, w.ana, store.NewMemory{Layer: "user", Content: "a", Key: "a.b"})
	w.create(t, w.ana, store.NewMemory{Layer: "user", Content: "c", Key: "c.d"})
	tags33 := make([]string, store.MaxTags+1)
	for _, c := range []struct {
		name    string
		patch   store.Patch
		details apperr.Details
	}{
		{"no content", store.Patch{Content: ptr("")}, apperr.Details{"field": "content", "reason": "required"}},
		{"key too long", store.Patch{Key: ptr(strings.Repeat("k", store.MaxKeyLen+1))},
			apperr.Details{"field": "key", "reason": "too_long", "max_bytes": store.MaxKeyLen}},
		{"too many tags", store.Patch{Tags: &tags33},
			apperr.Details{"field": "tags", "reason": "too_many", "max": store.MaxTags}},
		{"metadata", store.Patch{Metadata: ptr(json.RawMessage(`"x"`))},
			apperr.Details{"field": "metadata", "reason": "malformed"}},
		{"key taken", store.Patch{Key: ptr("C.D")}, apperr.Details{"field": "key", "reason": "taken"}},
	} {
		_, err := w.st.Update(ctx, w.ana, m.ID, c.patch)
		refused(t, c.name, err, apperr.Invalid, c.details)
	}
	got, err := w.st.Update(ctx, w.ana, m.ID, store.Patch{Key: ptr(" New.Key "), Tags: &[]string{"X"},
		Metadata: ptr(json.RawMessage(`{"a":1}`))})
	testdb.Must(t, err)
	if *got.Key != "new.key" || !slices.Equal(got.Tags, []string{"x"}) || string(got.Metadata) != `{"a": 1}` ||
		got.Content != "a" {
		t.Errorf("update: %+v %s", got, got.Metadata)
	}
	if got, err := w.st.Update(ctx, w.ana, m.ID, store.Patch{Key: ptr("")}); err != nil || got.Key != nil {
		t.Errorf("clear the key: %+v %v", got, err)
	}

	// Ids that are not UUIDs are simply not found.
	_, err = w.st.Get(ctx, w.ana, "x")
	refused(t, "get", err, apperr.NotFound, apperr.Details{"resource": "memory"})
	_, err = w.st.Update(ctx, w.ana, "x", store.Patch{})
	refused(t, "update", err, apperr.NotFound, apperr.Details{"resource": "memory"})
	refused(t, "delete", w.st.Delete(ctx, w.ana, "x"), apperr.NotFound, apperr.Details{"resource": "memory"})
	_, err = w.st.Promote(ctx, w.ana, "x", "user", "", "")
	refused(t, "promote", err, apperr.NotFound, apperr.Details{"resource": "memory"})

	// A pinned key changes and deletes in its own workspace.
	pm := w.create(t, w.pay, store.NewMemory{Layer: "workspace", Workspace: "acme/payments", Content: "p"})
	if got, err := w.st.Update(ctx, w.pay, pm.ID, store.Patch{Content: ptr("q")}); err != nil || got.Content != "q" {
		t.Errorf("pinned key update: %+v %v", got, err)
	}
	testdb.Must(t, w.st.Delete(ctx, w.pay, pm.ID))
}

func TestSearchFilters(t *testing.T) {
	w := newWorld(t)
	ws := "acme/payments"
	org := w.create(t, w.ana, store.NewMemory{Layer: "org", Content: "deploys freeze on fridays", Tags: []string{"ops"}})
	shared := w.create(t, w.ana, store.NewMemory{Layer: "workspace", Workspace: ws, Content: "refunds via ledger"})
	notes := w.create(t, w.ana, store.NewMemory{Layer: "user@workspace", Workspace: "~/notes", Content: "my notes"})
	search := func(p *store.Principal, q store.Query) []string {
		t.Helper()
		ms, err := w.st.Search(ctx, p, q)
		testdb.Must(t, err)
		return ids(ms)
	}

	if got := search(w.ana, store.Query{Text: "fridyas"}); !slices.Equal(got, []string{org.ID}) {
		t.Errorf("a typo falls back to trigram similarity: %v", got)
	}
	// Words over 64 bytes and repeats are dropped, and only the first 32 kept.
	long := strings.Repeat("w", 65) + " fridays fridays"
	for i := range 40 {
		long += " filler" + strconv.Itoa(i)
	}
	long += " refunds"
	if got := search(w.ana, store.Query{Text: long}); !slices.Equal(got, []string{org.ID}) {
		t.Errorf("long query: %v", got)
	}
	if got := search(w.ana, store.Query{Tags: []string{"OPS"}}); !slices.Equal(got, []string{org.ID}) {
		t.Errorf("tags: %v", got)
	}
	if got := search(w.ana, store.Query{Workspace: "~/notes", Layers: []string{"user@workspace"}}); !slices.Equal(
		got, []string{notes.ID}) {
		t.Errorf("personal workspace: %v", got)
	}
	newest := search(w.ana, store.Query{Workspace: ws, Limit: 1})
	if !slices.Equal(newest, []string{shared.ID}) {
		t.Fatalf("newest: %v", newest)
	}
	if got := search(w.ana, store.Query{Workspace: ws, Before: shared.ID}); !slices.Equal(got, []string{org.ID}) {
		t.Errorf("before: %v", got)
	}
	if got := search(w.acme, store.Query{}); !slices.Equal(got, []string{org.ID}) {
		t.Errorf("org key: %v", got)
	}
	if got := search(w.pay, store.Query{Workspace: ws}); !slices.Equal(got, []string{shared.ID, org.ID}) {
		t.Errorf("pinned key: %v", got)
	}

	_, err := w.st.Search(ctx, w.ana, store.Query{Before: "x"})
	refused(t, "before", err, apperr.Invalid, apperr.Details{"field": "before", "reason": "malformed"})
	_, err = w.st.Search(ctx, w.ana, store.Query{Layers: []string{"team"}})
	refused(t, "layer", err, apperr.Invalid, apperr.Details{"field": "layers", "reason": "unknown", "value": "team"})
	_, err = w.st.Search(ctx, w.ana, store.Query{Tags: make([]string, store.MaxTags+1)})
	refused(t, "tags", err, apperr.Invalid, apperr.Details{"field": "tags", "reason": "too_many", "max": store.MaxTags})
}

func TestSearchRanksCoverageOverRepetition(t *testing.T) {
	w := newWorld(t)
	ws := "acme/payments"
	both := w.create(t, w.ana, store.NewMemory{Layer: "org", Content: "cache warmup runs nightly"})
	stuffed := w.create(t, w.ana, store.NewMemory{Layer: "workspace", Workspace: ws,
		Content: "cache misses: the cache is cold, cache"})
	once := w.create(t, w.ana, store.NewMemory{Layer: "user@workspace", Workspace: ws, Content: "the cache is small"})
	ms, err := w.st.Search(ctx, w.ana, store.Query{Text: "cache warmup", Workspace: ws})
	testdb.Must(t, err)
	// Matching more of the query beats repeating one word, and a higher
	// layer's boost doesn't outweigh it.
	if got := ids(ms); !slices.Equal(got, []string{both.ID, stuffed.ID, once.ID}) {
		t.Errorf("recall: %v, want %v", got, []string{both.ID, stuffed.ID, once.ID})
	}
	shared, err := w.st.SharedList(ctx, store.OperatorFilter{Text: "cache warmup"})
	testdb.Must(t, err)
	if got := ids(shared); !slices.Equal(got, []string{both.ID, stuffed.ID}) {
		t.Errorf("operator: %v, want %v", got, []string{both.ID, stuffed.ID})
	}
}

func TestSearchMatchesKeysTagsAndNames(t *testing.T) {
	w := newWorld(t)
	plain := w.create(t, w.ana, store.NewMemory{Layer: "user", Content: "ginkgod serves http"})
	dotted := w.create(t, w.ana, store.NewMemory{Layer: "user", Content: "settings live in ginkgod.env"})
	keyed := w.create(t, w.ana, store.NewMemory{Layer: "user", Key: "deploy.upgrade", Content: "swap the binary"})
	tagged := w.create(t, w.ana, store.NewMemory{Layer: "user", Content: "keep the previous binary",
		Tags: []string{"rollback"}})
	for _, c := range []struct {
		text string
		want []string
	}{
		{"ginkgod", []string{dotted.ID, plain.ID}},
		{"upgrade", []string{keyed.ID}},
		{"rollback", []string{tagged.ID}},
		// A word in the key outweighs one in another memory's content.
		{"previous upgrade", []string{keyed.ID, tagged.ID}},
	} {
		ms, err := w.st.Search(ctx, w.ana, store.Query{Text: c.text})
		testdb.Must(t, err)
		if got := ids(ms); !slices.Equal(got, c.want) {
			t.Errorf("%q: %v, want %v", c.text, got, c.want)
		}
	}
}

func TestOperator(t *testing.T) {
	w := newWorld(t)
	ws := "acme/payments"
	org := w.create(t, w.ana, store.NewMemory{Layer: "org", Content: "deploys freeze on fridays", Tags: []string{"ops"}})
	shared := w.create(t, w.ana, store.NewMemory{Layer: "workspace", Workspace: ws, Content: "refunds via ledger"})
	mine := w.create(t, w.ana, store.NewMemory{Layer: "user", Content: "private deploy note"})
	list := func(f store.OperatorFilter) []string {
		t.Helper()
		ms, err := w.st.SharedList(ctx, f)
		testdb.Must(t, err)
		return ids(ms)
	}
	for _, c := range []struct {
		name string
		f    store.OperatorFilter
		want []string
	}{
		{"all shared", store.OperatorFilter{}, []string{shared.ID, org.ID}},
		{"org", store.OperatorFilter{Org: "ACME"}, []string{shared.ID, org.ID}},
		{"workspace", store.OperatorFilter{Workspace: ws}, []string{shared.ID}},
		{"layer", store.OperatorFilter{Layer: "org"}, []string{org.ID}},
		{"tag", store.OperatorFilter{Tag: " Ops "}, []string{org.ID}},
		{"before", store.OperatorFilter{Before: shared.ID}, []string{org.ID}},
		{"text never reaches personal layers", store.OperatorFilter{Text: "deploy"}, []string{org.ID}},
	} {
		if got := list(c.f); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	_, err := w.st.SharedList(ctx, store.OperatorFilter{Workspace: "payments"})
	refused(t, "workspace", err, apperr.Invalid, apperr.Details{"field": "workspace", "reason": "malformed"})
	_, err = w.st.SharedList(ctx, store.OperatorFilter{Layer: "user"})
	refused(t, "layer", err, apperr.Invalid, apperr.Details{"field": "layer", "reason": "not_allowed"})
	_, err = w.st.SharedList(ctx, store.OperatorFilter{Before: "x"})
	refused(t, "before", err, apperr.Invalid, apperr.Details{"field": "before", "reason": "malformed"})

	notFound := apperr.Details{"resource": "memory"}
	for _, id := range []string{"x", mine.ID} {
		_, err := w.st.SharedGet(ctx, id)
		refused(t, "get "+id, err, apperr.NotFound, notFound)
		_, err = w.st.SharedUpdate(ctx, id, store.Patch{Content: ptr("y")})
		refused(t, "update "+id, err, apperr.NotFound, notFound)
		refused(t, "delete "+id, w.st.SharedDelete(ctx, id), apperr.NotFound, notFound)
	}
	if got, err := w.st.SharedUpdate(ctx, shared.ID, store.Patch{Content: ptr("refunds via the ledger")}); err != nil ||
		got.Content != "refunds via the ledger" {
		t.Errorf("update: %+v %v", got, err)
	}
	testdb.Must(t, w.st.SharedDelete(ctx, shared.ID))

	st, err := w.st.Stats(ctx, "ACME", 0)
	testdb.Must(t, err)
	if st.Orgs != 1 || st.Memories != 1 || st.Layers.Org != 1 || st.Layers.User != 0 || len(st.Daily) != 7 {
		t.Errorf("stats for acme: %+v", st)
	}

	long := strings.Repeat("é", 200)
	for i := range 11 {
		w.create(t, w.ana, store.NewMemory{Layer: "workspace", Workspace: ws, Content: long + string(rune('a'+i)),
			Tags: []string{"graph"}})
	}
	g, err := w.st.Graph(ctx, store.OperatorFilter{Org: "acme"}, 1)
	testdb.Must(t, err)
	if !g.Truncated || len(g.Memories) != 10 || len([]rune(g.Memories[0].Snippet)) != 160 {
		t.Errorf("graph: truncated=%v memories=%d", g.Truncated, len(g.Memories))
	}
	_, err = w.st.Graph(ctx, store.OperatorFilter{Layer: "user"}, 10)
	refused(t, "graph layer", err, apperr.Invalid, apperr.Details{"field": "layer", "reason": "not_allowed"})

	// Personal layers reach the operator as counts only: not even their tags.
	w.create(t, w.ana, store.NewMemory{Layer: "user", Content: "x", Tags: []string{"private-user"}})
	w.create(t, w.ana, store.NewMemory{Layer: "user@workspace", Workspace: ws, Content: "x",
		Tags: []string{"private-ws"}})
	private := func(tags []store.TagCount) bool {
		seen := map[string]bool{}
		for _, tc := range tags {
			seen[tc.Tag] = true
		}
		return !seen["graph"] || seen["private-user"] || seen["private-ws"]
	}
	for _, org := range []string{"", "acme"} {
		st, err := w.st.Stats(ctx, org, 0)
		testdb.Must(t, err)
		if private(st.TopTags) {
			t.Errorf("stats for %q: top tags %v", org, st.TopTags)
		}
		g, err := w.st.Graph(ctx, store.OperatorFilter{Org: org}, 100)
		testdb.Must(t, err)
		if private(g.Tags) {
			t.Errorf("graph for %q: tags %v", org, g.Tags)
		}
		for _, m := range g.Memories {
			if m.Layer != "org" && m.Layer != "workspace" {
				t.Errorf("graph for %q: %+v", org, m)
			}
		}
	}
}

func TestDirectory(t *testing.T) {
	w := newWorld(t)
	malformed := func(f string) apperr.Details { return apperr.Details{"field": f, "reason": "malformed"} }

	_, err := w.st.CreateOrg(ctx, "Not ok!", "")
	refused(t, "org slug", err, apperr.Invalid, malformed("slug"))
	_, err = w.st.CreateOrg(ctx, "acme", "")
	refused(t, "org exists", err, apperr.Conflict, apperr.Details{"resource": "org"})
	_, err = w.st.CreateUser(ctx, "", "")
	refused(t, "empty handle", err, apperr.Invalid, malformed("handle"))
	_, err = w.st.CreateUser(ctx, "ana", "")
	refused(t, "user exists", err, apperr.Conflict, apperr.Details{"resource": "user"})
	_, err = w.st.CreateWorkspace(ctx, "payments", "")
	refused(t, "workspace path", err, apperr.Invalid, malformed("workspace"))
	_, err = w.st.CreateWorkspace(ctx, "nope/x", "")
	refused(t, "no org", err, apperr.Invalid, apperr.Details{"field": "org", "reason": "not_found"})
	_, err = w.st.CreateWorkspace(ctx, "acme/payments", "")
	refused(t, "workspace exists", err, apperr.Conflict, apperr.Details{"resource": "workspace"})
	_, err = w.st.CreateWorkspace(ctx, "acme/no spaces", "")
	refused(t, "workspace slug", err, apperr.Invalid, malformed("workspace"))

	unknown := func(f string) apperr.Details { return apperr.Details{"field": f, "reason": "unknown"} }
	refused(t, "org role", w.st.SetOrgMember(ctx, "acme", "dan", "boss"), apperr.Invalid, unknown("role"))
	refused(t, "org member", w.st.SetOrgMember(ctx, "acme", "nobody", ""), apperr.Invalid,
		apperr.Details{"reason": "not_found"})
	refused(t, "workspace role", w.st.SetWorkspaceMember(ctx, "acme/payments", "ana", "boss"), apperr.Invalid,
		unknown("role"))
	refused(t, "workspace member path", w.st.SetWorkspaceMember(ctx, "payments", "ana", ""), apperr.Invalid,
		malformed("workspace"))
	refused(t, "remove path", w.st.RemoveWorkspaceMember(ctx, "payments", "ana"), apperr.Invalid,
		malformed("workspace"))
	refused(t, "remove non-member", w.st.RemoveWorkspaceMember(ctx, "acme/payments", "dan"), apperr.Invalid,
		apperr.Details{"reason": "not_member"})
	refused(t, "remove from org", w.st.RemoveOrgMember(ctx, "acme", "dan"), apperr.Invalid,
		apperr.Details{"reason": "not_member"})

	_, err = w.st.CreateWorkspace(ctx, "acme/empty", "Nobody yet")
	testdb.Must(t, err)
	orgs, err := w.st.ListOrgs(ctx)
	testdb.Must(t, err)
	if len(orgs) != 1 || orgs[0].Slug != "acme" || orgs[0].Members != 2 || orgs[0].Workspaces != 2 {
		t.Errorf("orgs: %+v", orgs)
	}
	users, err := w.st.ListUsers(ctx)
	testdb.Must(t, err)
	if len(users) != 3 || users[0].Handle != "ana" || !slices.Equal(users[0].Orgs, []string{"acme"}) ||
		len(users[2].Orgs) != 0 {
		t.Errorf("users: %+v", users)
	}
	d, err := w.st.GetOrg(ctx, "acme")
	testdb.Must(t, err)
	if d.Members != 2 || d.Workspaces != 2 || d.Spaces[0].Path != "acme/empty" || len(d.Spaces[0].Members) != 0 ||
		d.Spaces[1].Path != "acme/payments" || len(d.Spaces[1].Members) != 2 || d.Spaces[1].Members[0].Handle != "ana" {
		t.Errorf("org detail: %+v", d)
	}
}

// TestDatabaseFailures fails each query of every store operation in turn and
// checks the failure reaches the caller, rather than a wrong answer.
func TestDatabaseFailures(t *testing.T) {
	w := newWorld(t)
	ws := "acme/payments"
	m := w.create(t, w.ana, store.NewMemory{Layer: "workspace", Workspace: ws, Content: "refunds via ledger",
		Key: "refunds"})
	w.create(t, w.ana, store.NewMemory{Layer: "user@workspace", Workspace: ws, Content: "mine", Key: "refunds"})
	var n int
	fresh := func(prefix string) string { n++; return prefix + strings.Repeat("x", n) }
	// Other operations below take bob out of the workspace.
	bobReads := func() { testdb.Must(t, w.st.SetWorkspaceMember(context.Background(), ws, "bob", "reader")) }
	ops := map[string]func(ctx context.Context) error{
		"create in a new personal workspace": func(ctx context.Context) error {
			_, err := w.st.Create(ctx, w.ana, store.NewMemory{Layer: "user@workspace", Workspace: "~/" + fresh("w"),
				Content: "x"})
			return err
		},
		"create in the org layer": func(ctx context.Context) error {
			_, err := w.st.Create(ctx, w.ana, store.NewMemory{Layer: "org", Content: "x"})
			return err
		},
		"get":    func(ctx context.Context) error { _, err := w.st.Get(ctx, w.ana, m.ID); return err },
		"update": func(ctx context.Context) error { _, err := w.st.Update(ctx, w.ana, m.ID, store.Patch{}); return err },
		"update refused": func(ctx context.Context) error {
			bobReads()
			_, err := w.st.Update(ctx, w.bob, m.ID, store.Patch{})
			if errors.Is(err, apperr.ErrForbidden) {
				return nil
			}
			return err
		},
		"delete": func(ctx context.Context) error {
			d := w.create(t, w.ana, store.NewMemory{Layer: "user", Content: "x"})
			return w.st.Delete(ctx, w.ana, d.ID)
		},
		"delete refused": func(ctx context.Context) error {
			bobReads()
			if err := w.st.Delete(ctx, w.bob, m.ID); !errors.Is(err, apperr.ErrForbidden) {
				return err
			}
			return nil
		},
		"promote": func(ctx context.Context) error {
			_, err := w.st.Promote(ctx, w.ana, m.ID, "org", ws, "")
			return err
		},
		"search": func(ctx context.Context) error {
			_, err := w.st.Search(ctx, w.ana, store.Query{Text: "refunds", Workspace: ws})
			return err
		},
		"search by similarity": func(ctx context.Context) error {
			_, err := w.st.Search(ctx, w.ana, store.Query{Text: "refnuds", Workspace: ws})
			return err
		},
		"list": func(ctx context.Context) error {
			_, err := w.st.Search(ctx, w.ana, store.Query{Workspace: ws, IncludeShadowed: true})
			return err
		},
		"me":     func(ctx context.Context) error { _, err := w.st.Me(ctx, w.ana); return err },
		"whoami": func(ctx context.Context) error { _, err := w.st.WhoAmI(ctx, w.ana, "~/notes"); return err },
		"create org": func(ctx context.Context) error {
			_, err := w.st.CreateOrg(ctx, fresh("o"), "")
			return err
		},
		"create user": func(ctx context.Context) error {
			_, err := w.st.CreateUser(ctx, fresh("u"), "")
			return err
		},
		"create workspace": func(ctx context.Context) error {
			_, err := w.st.CreateWorkspace(ctx, "acme/"+fresh("w"), "")
			return err
		},
		"list orgs":  func(ctx context.Context) error { _, err := w.st.ListOrgs(ctx); return err },
		"list users": func(ctx context.Context) error { _, err := w.st.ListUsers(ctx); return err },
		"get org":    func(ctx context.Context) error { _, err := w.st.GetOrg(ctx, "acme"); return err },
		"set org member": func(ctx context.Context) error {
			return w.st.SetOrgMember(ctx, "acme", "dan", "member")
		},
		"remove org member": func(ctx context.Context) error {
			testdb.Must(t, w.st.SetOrgMember(context.Background(), "acme", "dan", "member"))
			return w.st.RemoveOrgMember(ctx, "acme", "dan")
		},
		"set workspace member": func(ctx context.Context) error {
			return w.st.SetWorkspaceMember(ctx, ws, "bob", "reader")
		},
		"remove workspace member": func(ctx context.Context) error {
			testdb.Must(t, w.st.SetWorkspaceMember(context.Background(), ws, "bob", "reader"))
			return w.st.RemoveWorkspaceMember(ctx, ws, "bob")
		},
		"shared list":   func(ctx context.Context) error { _, err := w.st.SharedList(ctx, store.OperatorFilter{}); return err },
		"shared get":    func(ctx context.Context) error { _, err := w.st.SharedGet(ctx, m.ID); return err },
		"shared update": func(ctx context.Context) error { _, err := w.st.SharedUpdate(ctx, m.ID, store.Patch{}); return err },
		"shared delete": func(ctx context.Context) error {
			d := w.create(t, w.acme, store.NewMemory{Layer: "org", Content: "x"})
			return w.st.SharedDelete(ctx, d.ID)
		},
		"stats": func(ctx context.Context) error { _, err := w.st.Stats(ctx, "", 30); return err },
		"graph": func(ctx context.Context) error { _, err := w.st.Graph(ctx, store.OperatorFilter{}, 10); return err },
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			testdb.Sweep(t, func(ctx context.Context) error {
				w.st.InvalidateAccess() // so the membership lookup is made, and can fail, every time
				return op(ctx)
			})
		})
	}
}
