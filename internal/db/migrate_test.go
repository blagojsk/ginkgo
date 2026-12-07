package db_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/db"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

var discard = slog.New(slog.DiscardHandler)

func files(kv ...string) fstest.MapFS {
	m := fstest.MapFS{"README": {Data: []byte("not a migration")}}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]+".sql"] = &fstest.MapFile{Data: []byte(kv[i+1])}
	}
	return m
}

func sum(s string) string {
	b := sha256.Sum256([]byte(s))
	return hex.EncodeToString(b[:])
}

func ledger(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT version, coalesce(checksum, '') FROM schema_migrations`)
	testdb.Must(t, err)
	got := map[string]string{}
	for rows.Next() {
		var v, c string
		testdb.Must(t, rows.Scan(&v, &c))
		got[v] = c
	}
	testdb.Must(t, rows.Err())
	return got
}

func emptyDB(t *testing.T) *pgxpool.Pool {
	pool := testdb.Open(t)
	testdb.Reset(t, pool)
	return pool
}

func TestMigrateRecordsChecksumsAndRefusesChangedFiles(t *testing.T) {
	pool, ctx := emptyDB(t), context.Background()
	testdb.Must(t, db.MigrateFS(ctx, pool, files("0001_a", "SELECT 1"), discard))
	if got := ledger(t, pool); got["0001_a"] != sum("SELECT 1") {
		t.Fatalf("ledger: %v", got)
	}
	// Applying again is a no-op.
	testdb.Must(t, db.MigrateFS(ctx, pool, files("0001_a", "SELECT 1"), discard))

	err := db.MigrateFS(ctx, pool, files("0001_a", "SELECT 2", "0002_b", "SELECT 1"), discard)
	if !errors.Is(err, db.ErrChanged) || !strings.Contains(err.Error(), "0001_a") {
		t.Fatalf("changed file: %v", err)
	}
	if _, ok := ledger(t, pool)["0002_b"]; ok {
		t.Error("a later migration ran although an applied one had changed")
	}
	if err := db.CheckFS(ctx, pool, files("0001_a", "SELECT 2")); !errors.Is(err, db.ErrChanged) {
		t.Errorf("check on a changed file: %v", err)
	}
}

func TestMigrateAdoptsChecksumsOfAnOldLedger(t *testing.T) {
	pool, ctx := emptyDB(t), context.Background()
	_, err := pool.Exec(ctx, `CREATE TABLE schema_migrations (version text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()); INSERT INTO schema_migrations VALUES ('0001_a')`)
	testdb.Must(t, err)
	if err := db.CheckFS(ctx, pool, files("0001_a", "SELECT 1")); !errors.Is(err, db.ErrBehind) {
		t.Errorf("check before the ledger has checksums: %v", err)
	}
	var logged logBuffer
	testdb.Must(t, db.MigrateFS(ctx, pool, files("0001_a", "SELECT 1", "0002_b", "SELECT 1"),
		slog.New(slog.NewTextHandler(&logged, nil))))
	if logged.count("version=0001_a") != 1 || logged.count("version=0002_b") != 0 {
		t.Errorf("log: %s", logged.b.String())
	}
	want := map[string]string{"0001_a": sum("SELECT 1"), "0002_b": sum("SELECT 1")}
	if got := ledger(t, pool); !maps.Equal(got, want) {
		t.Errorf("ledger: %v", got)
	}
	testdb.Must(t, db.CheckFS(ctx, pool, files("0001_a", "SELECT 1", "0002_b", "SELECT 1")))
}

// TestMigrateRefusesOutOfOrder: a new file that sorts before an applied one
// would run after what follows it, so nothing is applied.
func TestMigrateRefusesOutOfOrder(t *testing.T) {
	pool, ctx := emptyDB(t), context.Background()
	testdb.Must(t, db.MigrateFS(ctx, pool, files("0001_a", "SELECT 1", "0003_c", "SELECT 1"), discard))
	late := files("0001_a", "SELECT 1", "0002_b", "SELECT 1", "0003_c", "SELECT 1", "0004_d", "SELECT 1")
	if err := db.MigrateFS(ctx, pool, late, discard); !errors.Is(err, db.ErrOutOfOrder) ||
		!strings.Contains(err.Error(), "0002_b") {
		t.Errorf("migrate: %v", err)
	}
	if got := ledger(t, pool); len(got) != 2 {
		t.Errorf("ledger: %v", got)
	}
	if err := db.CheckFS(ctx, pool, late); !errors.Is(err, db.ErrOutOfOrder) {
		t.Errorf("check: %v", err)
	}
}

// TestConcurrentMigrations: two runs at once apply each migration once; the
// second waits for the first, then finds nothing left to do.
func TestConcurrentMigrations(t *testing.T) {
	pool, ctx := emptyDB(t), context.Background()
	_, err := pool.Exec(ctx, `DROP TABLE IF EXISTS ginkgo_gate, ginkgo_once; CREATE TABLE ginkgo_gate (x int)`)
	testdb.Must(t, err)
	gate, err := pool.Begin(ctx)
	testdb.Must(t, err)
	defer gate.Rollback(ctx) //nolint:errcheck // committed below
	_, err = gate.Exec(ctx, `LOCK TABLE ginkgo_gate`)
	testdb.Must(t, err)
	// Each run would wait at the gate, then create a table that may exist once.
	fsys := files("0001_a", "LOCK TABLE ginkgo_gate; CREATE TABLE ginkgo_once (x int)")
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- db.MigrateFS(ctx, pool, fsys, discard) }()
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var waiting int
		testdb.Must(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting))
		if waiting == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d runs waiting", waiting)
		}
	}
	testdb.Must(t, gate.Commit(ctx))
	for range 2 {
		if err := <-done; err != nil {
			t.Errorf("concurrent migrate: %v", err)
		}
	}
	if got := ledger(t, pool); len(got) != 1 {
		t.Errorf("ledger: %v", got)
	}
}

func TestMigrateFailureLeavesNothingRecorded(t *testing.T) {
	pool, ctx := emptyDB(t), context.Background()
	err := db.MigrateFS(ctx, pool, files("0001_a", "CREATE TABLE ginkgo_half (x int); SELECT 1/0"), discard)
	if err == nil || !strings.Contains(err.Error(), "migration 0001_a") {
		t.Fatalf("failing migration: %v", err)
	}
	if got := ledger(t, pool); len(got) != 0 {
		t.Errorf("ledger after a failed migration: %v", got)
	}
	var exists bool
	testdb.Must(t, pool.QueryRow(ctx, `SELECT to_regclass('ginkgo_half') IS NOT NULL`).Scan(&exists))
	if exists {
		t.Error("a failed migration left its table behind")
	}
}

func TestCheckFS(t *testing.T) {
	pool, ctx := emptyDB(t), context.Background()
	if err := db.CheckFS(ctx, pool, files("0001_a", "SELECT 1")); !errors.Is(err, db.ErrBehind) {
		t.Errorf("check without a ledger: %v", err)
	}
	testdb.Must(t, db.MigrateFS(ctx, pool, files("0001_a", "SELECT 1"), discard))
	if err := db.CheckFS(ctx, pool, files("0001_a", "SELECT 1", "0002_b", "SELECT 1")); !errors.Is(err, db.ErrBehind) {
		t.Errorf("check with a pending migration: %v", err)
	}
	testdb.Must(t, db.CheckFS(ctx, pool, files("0001_a", "SELECT 1")))
}

func TestEmbeddedMigrations(t *testing.T) {
	pool, ctx := emptyDB(t), context.Background()
	if err := db.Check(ctx, pool); !errors.Is(err, db.ErrBehind) {
		t.Errorf("check on an empty database: %v", err)
	}
	testdb.Must(t, db.Migrate(ctx, pool))
	testdb.Must(t, db.Migrate(ctx, pool))
	testdb.Must(t, db.Check(ctx, pool))
	names, err := fs.Glob(db.Migrations(), "*.sql")
	testdb.Must(t, err)
	if got := slices.Sorted(maps.Keys(ledger(t, pool))); len(got) != len(names) || got[0] != "0001_init" {
		t.Errorf("applied %v, embedded %v", got, names)
	}
}

// brokenFS fails to open one name.
type brokenFS struct {
	files fstest.MapFS
	bad   string
}

func (b brokenFS) Open(name string) (fs.File, error) {
	if name == b.bad {
		return nil, fs.ErrPermission
	}
	return b.files.Open(name)
}

func TestUnreadableMigrations(t *testing.T) {
	pool, ctx := emptyDB(t), context.Background()
	for _, bad := range []string{".", "0001_a.sql"} {
		fsys := brokenFS{files("0001_a", "SELECT 1"), bad}
		if err := db.MigrateFS(ctx, pool, fsys, discard); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("migrate, %s unreadable: %v", bad, err)
		}
		if err := db.CheckFS(ctx, pool, fsys); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("check, %s unreadable: %v", bad, err)
		}
	}
}

func TestMigrateDatabaseFailures(t *testing.T) {
	pool := emptyDB(t)
	testdb.Must(t, db.MigrateFS(context.Background(), pool, files("0001_a", "SELECT 1"), discard))
	unsummed := func(ctx context.Context) error {
		_, err := pool.Exec(ctx, `UPDATE schema_migrations SET checksum = NULL`)
		return err
	}
	i := 0
	n := testdb.Sweep(t, func(ctx context.Context) error {
		testdb.Must(t, unsummed(context.Background()))
		i++
		next := fmt.Sprintf("%04d_b", i+1)
		return db.MigrateFS(ctx, pool, files("0001_a", "SELECT 1", next, "SELECT 1"), discard)
	})
	if n < 5 {
		t.Errorf("migrate made %d queries", n)
	}
	testdb.Sweep(t, func(ctx context.Context) error {
		return db.CheckFS(ctx, pool, files("0001_a", "SELECT 1"))
	})
	// Only a missing ledger means the schema is behind; another failure is just that.
	if err := db.CheckFS(testdb.FailAt(context.Background(), 1), pool, files("0001_a", "SELECT 1")); errors.Is(err,
		db.ErrBehind) {
		t.Errorf("check that could not read the ledger: %v", err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := db.MigrateFS(cancelled, pool, files(), discard); !errors.Is(err, context.Canceled) {
		t.Errorf("migrate with a cancelled context: %v", err)
	}
}
