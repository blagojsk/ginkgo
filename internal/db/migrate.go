package db

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var embedded embed.FS

// Migrations are the schema changes built into this binary.
func Migrations() fs.FS {
	sub, _ := fs.Sub(embedded, "migrations") // a directory embedded above, so Sub cannot fail
	return sub
}

var (
	// ErrChanged means a migration file differs from the one that was applied.
	ErrChanged = errors.New("an applied migration was changed")
	// ErrBehind means the database lacks migrations this binary needs.
	ErrBehind = errors.New("database schema is behind this binary; run `ginkgod migrate`")
	// ErrOutOfOrder means a migration not yet applied sorts before one that
	// is: it was added out of order, and would run after what follows it.
	ErrOutOfOrder = errors.New("a migration that is not applied sorts before one that is")
)

type migration struct{ version, sql, checksum string }

// load reads every *.sql file in fsys, in name order.
func load(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var ms []migration
	for _, e := range entries {
		version, ok := strings.CutSuffix(e.Name(), ".sql")
		if !ok {
			continue
		}
		body, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(body)
		ms = append(ms, migration{version: version, sql: string(body), checksum: hex.EncodeToString(sum[:])})
	}
	return ms, nil
}

type querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// ledger maps each applied version to its recorded checksum ("" before
// checksums were recorded).
func ledger(ctx context.Context, q querier) (map[string]string, error) {
	rows, _ := q.Query(ctx, `SELECT version, coalesce(checksum, '') FROM schema_migrations`)
	applied := map[string]string{}
	var version, sum string
	_, err := pgx.ForEachRow(rows, []any{&version, &sum}, func() error {
		applied[version] = sum
		return nil
	})
	return applied, err
}

// plan returns the migrations still to apply and those applied before the
// ledger kept checksums, or ErrChanged.
func plan(ms []migration, applied map[string]string) (pending, unsummed []migration, err error) {
	latest := ""
	for v := range applied {
		latest = max(latest, v)
	}
	for _, m := range ms {
		sum, ok := applied[m.version]
		switch {
		case !ok && m.version < latest:
			return nil, nil, fmt.Errorf("%w: %s, though %s is applied; rename it to sort after %s",
				ErrOutOfOrder, m.version, latest, latest)
		case !ok:
			pending = append(pending, m)
		case sum == "":
			unsummed = append(unsummed, m)
		case sum != m.checksum:
			return nil, nil, fmt.Errorf("%w: %s (applied %.12s, file now %.12s); restore it and add a new migration",
				ErrChanged, m.version, sum, m.checksum)
		}
	}
	return pending, unsummed, nil
}

// Migrate applies the embedded migrations, logging nothing; see MigrateFS.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return MigrateFS(ctx, pool, Migrations(), slog.New(slog.DiscardHandler))
}

// MigrateFS applies every *.sql file in fsys that the ledger has not
// recorded, in name order, each in its own transaction, under an advisory
// lock so concurrent runs don't race. If any recorded file has changed since
// it was applied, or a new one sorts before an applied one, it applies
// nothing. Rows from before the ledger kept checksums take the current
// file's, and say so in log.
func MigrateFS(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS, log *slog.Logger) error {
	ms, err := load(fsys)
	if err != nil {
		return err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	const lockKey = 0x67696e6b676f // "ginkgo"
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockKey); err != nil {
		return err
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockKey) //nolint:errcheck

	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    text PRIMARY KEY,
			applied_at timestamptz NOT NULL DEFAULT now());
		ALTER TABLE schema_migrations ADD COLUMN IF NOT EXISTS checksum text`); err != nil {
		return err
	}
	applied, err := ledger(ctx, conn)
	if err != nil {
		return err
	}
	pending, unsummed, err := plan(ms, applied)
	if err != nil {
		return err
	}
	for _, m := range unsummed {
		if _, err := conn.Exec(ctx, `UPDATE schema_migrations SET checksum = $2 WHERE version = $1`,
			m.version, m.checksum); err != nil {
			return err
		}
		log.Warn("recorded the checksum of a migration applied before checksums were kept; "+
			"it is trusted to be the file that ran", "version", m.version, "checksum", m.checksum)
	}
	for _, m := range pending {
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, m.sql); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, checksum) VALUES ($1, $2)`,
				m.version, m.checksum)
			return err
		}); err != nil {
			return fmt.Errorf("migration %s: %w", m.version, err)
		}
	}
	return nil
}

func pgCode(err error) string {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		return pe.Code
	}
	return ""
}

// Check reports whether the embedded migrations are all applied, unchanged;
// see CheckFS.
func Check(ctx context.Context, pool *pgxpool.Pool) error { return CheckFS(ctx, pool, Migrations()) }

// CheckFS returns ErrBehind unless every file in fsys is recorded with its
// current checksum, and ErrChanged if one was changed. It writes nothing.
func CheckFS(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) error {
	ms, err := load(fsys)
	if err != nil {
		return err
	}
	applied, err := ledger(ctx, pool)
	if code := pgCode(err); code == "42P01" || code == "42703" { // no ledger, or one without checksums
		return fmt.Errorf("%w (%w)", ErrBehind, err)
	}
	if err != nil {
		return err
	}
	pending, unsummed, err := plan(ms, applied)
	if err != nil {
		return err
	}
	if len(pending)+len(unsummed) > 0 {
		return ErrBehind
	}
	return nil
}
