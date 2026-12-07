package db_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/db"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.b.String(), s)
}

// started runs l until the test ends, and returns what it saw.
func started(ctx context.Context, t *testing.T, l *db.Listener) (connects chan struct{}, payloads chan string) {
	t.Helper()
	connects, payloads = make(chan struct{}, 10), make(chan string, 10)
	l.OnConnect = func() { connects <- struct{}{} }
	l.OnNotify = func(p string) { payloads <- p }
	l.Retry = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		l.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Run did not return after its context ended")
		}
	})
	return connects, payloads
}

func await[T any](t *testing.T, what string, c chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: timed out", what)
		panic("unreachable")
	}
}

func announce(t *testing.T, pool *pgxpool.Pool, payload string, commit bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	testdb.Must(t, err)
	testdb.Must(t, db.Notify(ctx, tx, payload))
	if commit {
		testdb.Must(t, tx.Commit(ctx))
	} else {
		testdb.Must(t, tx.Rollback(ctx))
	}
}

func TestListener(t *testing.T) {
	pool := testdb.Open(t)
	var logged logBuffer
	l := db.NewListener(pool, slog.New(slog.NewTextHandler(&logged, nil)), nil, nil)
	connects, payloads := started(context.Background(), t, l)
	await(t, "connect", connects)

	// Only a committed announcement is delivered.
	announce(t, pool, "user:rolled-back", false)
	announce(t, pool, "user:committed", true)
	if p := await(t, "notify", payloads); p != "user:committed" {
		t.Fatalf("got %q", p)
	}

	// Killing the connection makes it reconnect, and say so, so that caches
	// can drop what was announced while it was away.
	var killed int
	testdb.Must(t, pool.QueryRow(context.Background(), `SELECT count(pg_terminate_backend(pid))
		FROM pg_stat_activity WHERE application_name = $1`, db.ListenerName).Scan(&killed))
	if killed == 0 {
		t.Fatal("no listener connection to terminate")
	}
	await(t, "reconnect", connects)
	announce(t, pool, "key:after", true)
	if p := await(t, "notify after reconnect", payloads); p != "key:after" {
		t.Fatalf("got %q", p)
	}
	if logged.count("invalidation listener down") != 1 || logged.count("invalidation listener connected") != 2 {
		t.Errorf("log: %s", logged.b.String())
	}
}

func TestListenerRetries(t *testing.T) {
	pool := testdb.Open(t)
	var logged logBuffer
	log := slog.New(slog.NewTextHandler(&logged, nil))

	// A database it cannot reach: it keeps trying, and says so each time.
	unreachable := db.NewListener(pool, log, nil, nil)
	unreachable.Config.Port, unreachable.Config.Fallbacks = 1, nil
	started(context.Background(), t, unreachable)
	for deadline := time.Now().Add(5 * time.Second); logged.count("listener down") < 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no retries logged: %s", logged.b.String())
		}
	}

	// A LISTEN that fails is retried on a new connection.
	l := db.NewListener(pool, log, nil, nil)
	connects, payloads := started(testdb.FailAt(context.Background(), 1), t, l)
	await(t, "connect after a failed LISTEN", connects)
	announce(t, pool, "user:x", true)
	if p := await(t, "notify", payloads); p != "user:x" {
		t.Fatalf("got %q", p)
	}
}

func TestNotifyFails(t *testing.T) {
	pool := testdb.Open(t)
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		return db.Notify(testdb.FailAt(context.Background(), 1), tx, "user:x")
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}
