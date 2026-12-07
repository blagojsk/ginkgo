package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blagojsk/ginkgo/internal/cli"
	"github.com/blagojsk/ginkgo/internal/testdb"
	"github.com/blagojsk/ginkgo/internal/version"
)

func TestVersion(t *testing.T) {
	r := run(context.Background(), nil, "version")
	var info version.Info
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &info) != nil || info != version.Get() {
		t.Errorf("version: %+v", r)
	}
}

// syncBuffer is written by a running server while the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type result struct {
	code           int
	stdout, stderr string
}

func run(ctx context.Context, env map[string]string, args ...string) result {
	var out, errOut syncBuffer
	code := cli.Run(ctx, args, func(k string) string { return env[k] }, &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

// dbEnv points the CLI at the test database, emptied.
func dbEnv(t *testing.T) map[string]string {
	t.Helper()
	testdb.Reset(t, testdb.Open(t))
	return map[string]string{"GINKGO_DATABASE_URL": testdb.URL(t), "GINKGO_ADDR": "127.0.0.1:0"}
}

func tableExists(t *testing.T, name string) bool {
	t.Helper()
	var ok bool
	testdb.Must(t, testdb.Open(t).QueryRow(context.Background(), `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok))
	return ok
}

func TestServeRequiresMigrate(t *testing.T) {
	env, ctx := dbEnv(t), context.Background()
	// Bounded, so a serve that migrated and started fails the test rather than hanging it.
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r := run(bounded, env, "serve")
	if r.code != 1 || !strings.Contains(r.stderr, "ginkgod migrate") {
		t.Fatalf("serve on an empty database: %+v", r)
	}
	if tableExists(t, "memories") || tableExists(t, "schema_migrations") {
		t.Fatal("serve changed the schema")
	}
	if r := run(ctx, env, "migrate"); r.code != 0 {
		t.Fatalf("migrate: %+v", r)
	}
	if !tableExists(t, "memories") {
		t.Fatal("migrate created no tables")
	}
	if r := run(ctx, env, "migrate"); r.code != 0 {
		t.Fatalf("migrate again: %+v", r)
	}
}

var listening = regexp.MustCompile(`"msg":"listening","addr":"([^"]+)"`)

// serve runs the server until the test ends and returns its base URL and log.
func serve(t *testing.T, env map[string]string) (string, *syncBuffer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var errOut syncBuffer
	done := make(chan int)
	go func() {
		done <- cli.Run(ctx, []string{"serve"}, func(k string) string { return env[k] }, &bytes.Buffer{}, &errOut)
	}()
	t.Cleanup(func() {
		cancel()
		if code := <-done; code != 0 {
			t.Errorf("serve exited %d: %s", code, errOut.String())
		}
	})
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if m := listening.FindStringSubmatch(errOut.String()); m != nil {
			return "http://" + m[1], &errOut
		}
	}
	t.Fatalf("server did not start: %s", errOut.String())
	return "", nil
}

func TestServe(t *testing.T) {
	env := dbEnv(t)
	if r := run(context.Background(), env, "migrate"); r.code != 0 {
		t.Fatalf("migrate: %+v", r)
	}
	env["GINKGO_ADMIN_TOKEN"] = strings.Repeat("x", 32)
	base, _ := serve(t, env)
	res, err := http.Get(base + "/healthz")
	testdb.Must(t, err)
	var health map[string]string
	testdb.Must(t, json.NewDecoder(res.Body).Decode(&health))
	res.Body.Close()
	if health["status"] != "ok" {
		t.Errorf("healthz: %v", health)
	}
	if res, err := http.Get(base + "/admin/"); err != nil || res.StatusCode != 200 {
		t.Errorf("admin UI with a token set: %v %v", res, err)
	}
}

var keyID = regexp.MustCompile(`\(id ([0-9a-f-]+)\)`)

// eventually fails the test unless ok holds within two seconds.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Errorf("%s: not seen within 2s", what)
}

// TestServeSeesChangesAtOnce: a change made by another process, here the CLI
// on its own pool, reaches a running server's caches at once rather than
// after their TTLs.
func TestServeSeesChangesAtOnce(t *testing.T) {
	env, ctx := dbEnv(t), context.Background()
	must := func(args ...string) result {
		t.Helper()
		r := run(ctx, env, args...)
		if r.code != 0 {
			t.Fatalf("%v: %+v", args, r)
		}
		return r
	}
	must("migrate")
	must("org", "create", "acme")
	must("user", "create", "ana")
	must("org", "add-member", "acme", "@ana")
	must("workspace", "create", "acme/payments")
	must("workspace", "add-member", "acme/payments", "@ana")
	r := must("key", "create", "@ana", "laptop")
	id := keyID.FindStringSubmatch(r.stderr)
	if id == nil {
		t.Fatalf("key create: %+v", r)
	}
	key := strings.TrimSpace(r.stdout)
	base, _ := serve(t, env)
	me := func() (int, map[string]any) {
		req, _ := http.NewRequest("GET", base+"/v1/me", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		res, err := http.DefaultClient.Do(req)
		testdb.Must(t, err)
		defer res.Body.Close()
		var body map[string]any
		json.NewDecoder(res.Body).Decode(&body) //nolint:errcheck // checked through body
		return res.StatusCode, body
	}
	if status, body := me(); status != 200 || body["workspaces"] == nil {
		t.Fatalf("me: %d %v", status, body)
	}

	must("workspace", "remove-member", "acme/payments", "@ana")
	eventually(t, "workspace member removed", func() bool { _, b := me(); return b["workspaces"] == nil })
	must("org", "remove-member", "acme", "@ana")
	eventually(t, "org member removed", func() bool { _, b := me(); return b["orgs"] == nil })
	must("org", "add-member", "acme", "@ana", "admin")
	eventually(t, "org member added", func() bool {
		_, b := me()
		orgs, _ := b["orgs"].(map[string]any)
		return orgs["acme"] == "admin"
	})
	must("workspace", "add-member", "acme/payments", "@ana", "reader")
	eventually(t, "workspace member added", func() bool {
		_, b := me()
		ws, _ := b["workspaces"].(map[string]any)
		return ws["acme/payments"] == "reader"
	})
	must("key", "revoke", id[1])
	eventually(t, "key revoked", func() bool { status, _ := me(); return status == 401 })
}

// TestServeCatchesUpAfterReconnecting: an announcement made while the
// server's listener is down is lost, so on reconnecting the server drops its
// caches rather than serve what they hold until the TTL ends.
func TestServeCatchesUpAfterReconnecting(t *testing.T) {
	env, ctx := dbEnv(t), context.Background()
	pool := testdb.Open(t)
	must := func(args ...string) result {
		t.Helper()
		r := run(ctx, env, args...)
		if r.code != 0 {
			t.Fatalf("%v: %+v", args, r)
		}
		return r
	}
	for _, args := range [][]string{{"migrate"}, {"org", "create", "acme"}, {"user", "create", "ana"},
		{"org", "add-member", "acme", "@ana"}, {"workspace", "create", "acme/payments"},
		{"workspace", "add-member", "acme/payments", "@ana"}} {
		must(args...)
	}
	key := strings.TrimSpace(must("key", "create", "@ana", "laptop").stdout)
	base, logged := serve(t, env)
	inPayments := func() bool {
		req, _ := http.NewRequest("GET", base+"/v1/me", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		res, err := http.DefaultClient.Do(req)
		testdb.Must(t, err)
		defer res.Body.Close()
		var body struct{ Workspaces map[string]string }
		testdb.Must(t, json.NewDecoder(res.Body).Decode(&body))
		return body.Workspaces["acme/payments"] != ""
	}
	listeners := func() (n int) {
		testdb.Must(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE application_name = 'ginkgod-listener' AND datname = current_database()`).Scan(&n))
		return n
	}
	// Once connected, the listener drops nothing more until it reconnects.
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(logged.String(), "listener connected"); {
		if time.Now().After(deadline) {
			t.Fatalf("the listener did not connect: %s", logged.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !inPayments() { // now cached for 30s
		t.Fatal("ana is not in acme/payments")
	}
	testdb.Must(t, pool.QueryRow(ctx, `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
		WHERE application_name = 'ginkgod-listener' AND datname = current_database()`).Scan(new(int)))
	for deadline := time.Now().Add(5 * time.Second); listeners() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the listener's backend is still there")
		}
	}
	must("workspace", "remove-member", "acme/payments", "@ana")
	if !inPayments() {
		t.Fatal("the change arrived while the listener was down")
	}
	// The listener retries after 5s; the cached membership would last 30s.
	for deadline := time.Now().Add(15 * time.Second); inPayments(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("still cached 15s after the listener went down")
		}
	}
	if listeners() != 1 {
		t.Errorf("listeners after reconnecting: %d", listeners())
	}
}

// TestRefusals: every way a command can fail exits 1 and says why.
func TestRefusals(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"no command", nil, nil, "usage:"},
		{"unknown command", nil, []string{"org", "explode"}, "usage:"},
		{"too few arguments", nil, []string{"org", "create"}, "usage:"},
		{"no database", nil, []string{"migrate"}, "GINKGO_DATABASE_URL is not set"},
		{"bad database url", map[string]string{"GINKGO_DATABASE_URL": "postgres://%zz"}, []string{"migrate"},
			"parse database url"},
	} {
		if r := run(ctx, c.env, c.args...); r.code != 1 || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%s: %+v", c.name, r)
		}
	}

	env := dbEnv(t)
	if r := run(ctx, env, "key", "list"); r.code != 1 || !strings.Contains(r.stderr, "api_keys") {
		t.Errorf("key list before migrating: %+v", r)
	}
	if r := run(ctx, env, "migrate"); r.code != 0 {
		t.Fatalf("migrate: %+v", r)
	}
	for _, args := range [][]string{
		{"org", "create", "Not-OK!"},
		{"user", "create", "Not-OK!"},
		{"workspace", "create", "nope"},
		{"key", "create", "@nobody", "laptop"},
		{"key", "create", "nope", "ci"},
		{"key", "revoke", "nope"},
	} {
		if r := run(ctx, env, args...); r.code != 1 || !strings.HasPrefix(r.stderr, "ginkgod: ") {
			t.Errorf("%v: %+v", args, r)
		}
	}

	// Bounded, so a serve that started after all fails the test rather than hanging it.
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env["GINKGO_ADMIN_TOKEN"] = "short"
	if r := run(bounded, env, "serve"); r.code != 1 || !strings.Contains(r.stderr, "at least") {
		t.Errorf("short admin token: %+v", r)
	}
	// Without GINKGO_ADDR serve takes 127.0.0.1:8090; hold it, so it fails there.
	env["GINKGO_ADMIN_TOKEN"], env["GINKGO_ADDR"] = "", ""
	if ln, err := net.Listen("tcp", "127.0.0.1:8090"); err == nil {
		defer ln.Close()
	}
	if r := run(bounded, env, "serve"); r.code != 1 || !strings.Contains(r.stderr, "127.0.0.1:8090") {
		t.Errorf("default address taken: %+v", r)
	}
}

func TestKeyList(t *testing.T) {
	env, ctx := dbEnv(t), context.Background()
	start := time.Now()
	for _, args := range [][]string{{"migrate"}, {"org", "create", "acme"}, {"user", "create", "ana"},
		{"key", "create", "acme", "ci"}} {
		if r := run(ctx, env, args...); r.code != 0 {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	r := run(ctx, env, "key", "create", "@ana", "laptop")
	if r := run(ctx, env, "key", "revoke", keyID.FindStringSubmatch(r.stderr)[1]); r.code != 0 {
		t.Fatalf("revoke: %+v", r)
	}
	r = run(ctx, env, "key", "list")
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	// The keys were made today, or yesterday if the test ran over midnight.
	today := "(" + start.Format(time.DateOnly) + "|" + time.Now().Format(time.DateOnly) + ")"
	if r.code != 0 || len(lines) != 3 || !strings.HasPrefix(lines[0], "ID") ||
		!regexp.MustCompile(`acme +org +ci +`+today+` +active$`).MatchString(lines[1]) ||
		!regexp.MustCompile(`@ana +user +laptop +`+today+` +revoked `+today+`$`).MatchString(lines[2]) {
		t.Errorf("key list:\n%s", r.stdout)
	}
}
