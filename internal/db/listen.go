package db

import (
	"context"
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
	Log       *slog.Logger
}

// NewListener returns a Listener that connects like pool does.
func NewListener(pool *pgxpool.Pool, log *slog.Logger, onConnect func(), onNotify func(string)) *Listener {
	cfg := pool.Config().ConnConfig.Copy()
	cfg.RuntimeParams["application_name"] = ListenerName
	return &Listener{Config: cfg, OnConnect: onConnect, OnNotify: onNotify, Retry: 5 * time.Second, Log: log}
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
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		l.OnNotify(n.Payload)
	}
}
