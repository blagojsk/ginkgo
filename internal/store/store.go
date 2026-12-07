// Package store owns every SQL query: memories, access and the directory.
// Every memory query filters on a scopeSet from access.go, so the HTTP, MCP
// and admin front ends cannot diverge. A memory the caller may not reach is
// reported as not found, never as forbidden, so other people's memories don't
// leak their existence.
package store

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

type Store struct {
	pool  *pgxpool.Pool
	cache accessCache
}

func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, cache: accessCache{m: map[string]*membership{}, now: time.Now}}
}

// collect runs a query and scans every row. pgx hands a failed Query's error
// to the rows as well, so CollectRows reports it.
func collect[T any](ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, scan pgx.RowToFunc[T], sql string, args ...any) ([]T, error) {
	rows, _ := q.Query(ctx, sql, args...)
	return pgx.CollectRows(rows, scan)
}

func invalid(msg string, d apperr.Details) error   { return apperr.New(apperr.Invalid, msg, d) }
func forbidden(msg string, d apperr.Details) error { return apperr.New(apperr.Forbidden, msg, d) }

func notFound(resource string) error {
	return apperr.New(apperr.NotFound, resource+" not found", apperr.Details{"resource": resource})
}

var errMemoryNotFound = notFound("memory")

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func isUUID(s string) bool { return uuidRe.MatchString(s) }

func itoa(i int) string { return strconv.Itoa(i) }

func pgCode(err error) string {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		return pe.Code
	}
	return ""
}

func isUniqueViolation(err error) bool { return pgCode(err) == "23505" }
func isCheckViolation(err error) bool  { return pgCode(err) == "23514" }
