package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/blagojsk/ginkgo/internal/api"
	"github.com/blagojsk/ginkgo/internal/db"
	"github.com/blagojsk/ginkgo/internal/version"
)

const shutdownGrace = 10 * time.Second

func serve(ctx context.Context, d deps, _ []string) error {
	adminToken := d.getenv("GINKGO_ADMIN_TOKEN")
	if adminToken != "" && len(adminToken) < api.MinAdminTokenLen {
		return fmt.Errorf("GINKGO_ADMIN_TOKEN must be at least %d characters (try: openssl rand -base64 36)",
			api.MinAdminTokenLen)
	}
	if err := db.Check(ctx, d.pool); err != nil {
		return err
	}
	addr := d.getenv("GINKGO_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(d.stderr, nil))
	s := &api.Server{Store: d.st, Auth: d.au, Log: log, Version: version.Get().Version, AdminToken: adminToken}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second, // agents reuse connections
	}
	// Membership and key changes made by any process (the CLI included) are
	// announced; drop what they make stale, and everything after a reconnect.
	invalidations := db.NewListener(d.pool, log,
		func() { d.st.InvalidateAccess(); d.au.InvalidateAll() },
		func(payload string) { d.st.Invalidate(payload); d.au.Invalidate(payload) })
	listenCtx, stopListening := context.WithCancel(ctx)
	listening := make(chan struct{})
	go func() {
		invalidations.Run(listenCtx)
		close(listening)
	}()
	defer func() {
		stopListening()
		<-listening
	}()

	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		done <- srv.Shutdown(shutdown)
	}()
	log.Info("listening", "addr", ln.Addr().String(), "version", s.Version)
	err = srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		err = <-done // let in-flight requests finish
	}
	return err
}
