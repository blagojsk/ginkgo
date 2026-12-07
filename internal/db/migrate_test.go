package db_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/db"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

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
	testdb.Must(t, db.MigrateFS(ctx, pool, files("0001_a", "SELECT 1")))
	if got := ledger(t, pool); got["0001_a"] != sum("SELECT 1") {
		t.Fatalf("ledger: %v", got)
	}
	// Applying again is a no-op.
	testdb.Must(t, db.MigrateFS(ctx, pool, files("0001_a", "SELECT 1")))

	err := db.MigrateFS(ctx, pool, files("0001_a", "SELECT 2", "0002_b", "SELECT 1"))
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
	testdb.Must(t, db.MigrateFS(ctx, pool, files("0001_a", "SELECT 1", "0002_b", "SELECT 1")))
	want := map[string]string{"0001_a": sum("SELECT 1"), "0002_b": sum("SELECT 1")}
	if got := ledger(t, pool); !maps.Equal(got, want) {
		t.Errorf("ledger: %v", got)
	}
	testdb.Must(t, db.CheckFS(ctx, pool, files("0001_a", "SELECT 1", "0002_b", "SELECT 1")))
}

func TestMigrateFailureLeavesNothingRecorded(t *testing.T) {
	pool, ctx := emptyDB(t), context.Background()
	err := db.MigrateFS(ctx, pool, files("0001_a", "CREATE TABLE ginkgo_half (x int); SELECT 1/0"))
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
	testdb.Must(t, db.MigrateFS(ctx, pool, files("0001_a", "SELECT 1")))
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
		if err := db.MigrateFS(ctx, pool, fsys); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("migrate, %s unreadable: %v", bad, err)
		}
		if err := db.CheckFS(ctx, pool, fsys); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("check, %s unreadable: %v", bad, err)
		}
	}
}

func TestMigrateDatabaseFailures(t *testing.T) {
	pool := emptyDB(t)
	testdb.Must(t, db.MigrateFS(context.Background(), pool, files("0001_a", "SELECT 1")))
	unsummed := func(ctx context.Context) error {
		_, err := pool.Exec(ctx, `UPDATE schema_migrations SET checksum = NULL`)
		return err
	}
	i := 0
	n := testdb.Sweep(t, func(ctx context.Context) error {
		testdb.Must(t, unsummed(context.Background()))
		i++
		next := fmt.Sprintf("%04d_b", i+1)
		return db.MigrateFS(ctx, pool, files("0001_a", "SELECT 1", next, "SELECT 1"))
	})
	if n < 5 {
		t.Errorf("migrate made %d queries", n)
	}
	testdb.Sweep(t, func(ctx context.Context) error {
		return db.CheckFS(ctx, pool, files("0001_a", "SELECT 1"))
	})
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := db.MigrateFS(cancelled, pool, files()); !errors.Is(err, context.Canceled) {
		t.Errorf("migrate with a cancelled context: %v", err)
	}
}
