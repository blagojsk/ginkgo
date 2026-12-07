package db

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Channel carries cache invalidations between the processes sharing a database.
const Channel = "ginkgo_invalidate"

// ListenerName is the application_name of the listening connection.
const ListenerName = "ginkgod-listener"

// Notify announces payload on Channel when tx commits, and not at all if it rolls back.
func Notify(ctx context.Context, tx pgx.Tx, payload string) error {
	_, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, Channel, payload)
	return err
}

// Listener keeps one connection listening on Channel. While it is down,
// announcements are lost, so caches fall back to their TTLs; OnConnect runs
// after every (re)connect so they can drop what they may have missed.
type Listener struct {
	Config    *pgx.ConnConfig
	OnConnect func()
	OnNotify  func(payload string)
	Retry     time.Duration
	// Idle is how long it waits for a notification before pinging, and how
	// long a ping may take: a connection that died without a word (a
	// half-open socket) would otherwise wait forever.
	Idle time.Duration
	Log  *slog.Logger
}

// NewListener returns a Listener that connects like pool does.
func NewListener(pool *pgxpool.Pool, log *slog.Logger, onConnect func(), onNotify func(string)) *Listener {
	cfg := pool.Config().ConnConfig.Copy()
	cfg.RuntimeParams["application_name"] = ListenerName
	return &Listener{Config: cfg, OnConnect: onConnect, OnNotify: onNotify, Retry: 5 * time.Second,
		Idle: 30 * time.Second, Log: log}
}

// Run listens until ctx ends, reconnecting after Retry whenever the connection fails.
func (l *Listener) Run(ctx context.Context) {
	for {
		err := l.listen(ctx)
		if ctx.Err() != nil {
			return
		}
		l.Log.Warn("invalidation listener down; caches fall back to their TTLs", "err", err, "retry", l.Retry)
		select {
		case <-ctx.Done():
			return
		case <-time.After(l.Retry):
		}
	}
}

func (l *Listener) listen(ctx context.Context) error {
	conn, err := pgx.ConnectConfig(ctx, l.Config)
	if err != nil {
		return err
	}
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		conn.Close(closing) //nolint:errcheck // the connection is being dropped either way
	}()
	if _, err := conn.Exec(ctx, "LISTEN "+Channel); err != nil {
		return err
	}
	l.Log.Info("invalidation listener connected")
	l.OnConnect()
	for {
		wait, cancel := context.WithTimeout(ctx, l.Idle)
		n, err := conn.WaitForNotification(wait)
		cancel()
		switch {
		case err == nil:
			l.OnNotify(n.Payload)
		case ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded):
			ping, cancel := context.WithTimeout(ctx, l.Idle)
			err := conn.Ping(ping)
			cancel()
			if err != nil {
				return fmt.Errorf("no answer to a ping after %s idle: %w", l.Idle, err)
			}
		default:
			return err
		}
	}
}
