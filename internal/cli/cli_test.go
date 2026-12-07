package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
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

// serve runs the server until the test ends and returns its base URL.
func serve(t *testing.T, env map[string]string) string {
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
			return "http://" + m[1]
		}
	}
	t.Fatalf("server did not start: %s", errOut.String())
	return ""
}

func TestServe(t *testing.T) {
	env := dbEnv(t)
	if r := run(context.Background(), env, "migrate"); r.code != 0 {
		t.Fatalf("migrate: %+v", r)
	}
	env["GINKGO_ADMIN_TOKEN"] = strings.Repeat("x", 32)
	base := serve(t, env)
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
