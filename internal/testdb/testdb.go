// Package testdb gives integration tests a real, freshly migrated PostgreSQL
// database, and a way to make the n-th query of one call fail at the driver,
// so every error path in the store is exercised against the real database
// rather than a mock.
package testdb

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/db"
)

// EnvURL names the variable that points the tests at a disposable database.
const EnvURL = "GINKGO_TEST_DATABASE_URL"

// URL returns the test database URL, or skips the test when there is none.
func URL(t testing.TB) string {
	t.Helper()
	url := os.Getenv(EnvURL)
	if url == "" {
		t.Skip(EnvURL + " not set")
	}
	return url
}

// Open returns a pool on the test database, closed when the test ends,
// whose queries FailAt can break. It leaves the schema alone.
func Open(t testing.TB) *pgxpool.Pool {
	t.Helper()
	cfg, err := db.Config(URL(t), 8)
	Must(t, err)
	cfg.ConnConfig.Tracer = tracer{}
	pool, err := db.Connect(context.Background(), cfg)
	Must(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// Pool returns an Open pool on an empty, fully migrated database.
func Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool := Open(t)
	Reset(t, pool)
	Must(t, db.Migrate(context.Background(), pool))
	return pool
}

// Reset drops every table ginkgo has ever created, ledger included.
func Reset(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `DROP TABLE IF EXISTS memories, api_keys, scopes,
		workspace_members, workspaces, org_members, users, orgs, agents, spaces, schema_migrations,
		user_identities, oauth_clients, oauth_tokens, oauth_codes, sign_ins CASCADE;
		CREATE EXTENSION IF NOT EXISTS pg_trgm`)
	Must(t, err)
}

// WaitForLock returns once some query in this database waits on a lock, so a
// test can release it knowing the race it set up is under way.
func WaitForLock(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	waitForLock(t, pool, 10*time.Second)
}

func waitForLock(t testing.TB, pool *pgxpool.Pool, limit time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var waiting bool
		Must(t, pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting))
		if waiting {
			return
		}
	}
	t.Fatal("no query waited on a lock within ", limit)
}

// Must stops the test on err.
func Must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type faultKey struct{}

type fault struct {
	at   int64
	seen atomic.Int64
}

// FailAt returns a context under which the n-th query (counting from 1) made
// on an Open pool fails as if the context had been cancelled.
func FailAt(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, faultKey{}, &fault{at: int64(n)})
}

type tracer struct{}

func (tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if f, ok := ctx.Value(faultKey{}).(*fault); ok && f.seen.Add(1) == f.at {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		return ctx
	}
	return ctx
}

func (tracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Sweep runs op once with each of its queries failing in turn, then once
// cleanly, and reports an error that was swallowed, replaced or never cleared.
// After each failed run it calls check, if given, with the failed query's
// number, to look at what the failure left behind. It returns how many
// queries the clean run made.
func Sweep(t testing.TB, op func(ctx context.Context) error, check ...func(failed int)) int {
	t.Helper()
	for n := 1; ; n++ {
		ctx := FailAt(context.Background(), n)
		err := op(ctx)
		if seen := int(ctx.Value(faultKey{}).(*fault).seen.Load()); seen < n {
			if err != nil {
				t.Errorf("clean run after %d queries: %v", seen, err)
			}
			return seen
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("query %d failed, but the call returned %v", n, err)
			return n
		}
		for _, c := range check {
			c(n)
		}
	}
}
