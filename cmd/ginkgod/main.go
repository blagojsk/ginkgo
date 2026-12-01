// Command ginkgod is the ginkgo memory server and its admin CLI.
//
//	ginkgod serve                         run the server (applies migrations first)
//	ginkgod migrate                       apply migrations and exit
//	ginkgod agent create <space> <name>   create an agent and print its API key once
//	ginkgod agent revoke <space> <name>   revoke an agent's key
//	ginkgod agent list                    list agents
//
// Configuration comes from the environment:
//
//	GINKGO_DATABASE_URL   postgres connection string (required)
//	GINKGO_ADDR           listen address (default 127.0.0.1:8090)
//	GINKGO_DB_MAX_CONNS   pool size (default 8)
//	GINKGO_ADMIN_TOKEN    enables the management UI at /admin (>= 32 chars)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/blagojsk/ginkgo/internal/api"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/db"
	"github.com/blagojsk/ginkgo/internal/store"
)

var version = "dev"

const usage = `usage:
  ginkgod serve
  ginkgod migrate
  ginkgod agent create <space> <name>
  ginkgod agent revoke <space> <name>
  ginkgod agent list
  ginkgod version`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "ginkgod:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	if args[0] == "version" {
		fmt.Println(version)
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	url := os.Getenv("GINKGO_DATABASE_URL")
	if url == "" {
		return errors.New("GINKGO_DATABASE_URL is not set")
	}
	maxConns, _ := strconv.Atoi(os.Getenv("GINKGO_DB_MAX_CONNS"))
	if maxConns == 0 {
		maxConns = 8
	}
	pool, err := db.Open(ctx, url, int32(maxConns))
	if err != nil {
		return err
	}
	defer pool.Close()

	switch {
	case args[0] == "serve":
		adminToken := os.Getenv("GINKGO_ADMIN_TOKEN")
		if adminToken != "" && len(adminToken) < api.MinAdminTokenLen {
			return fmt.Errorf("GINKGO_ADMIN_TOKEN must be at least %d characters (try: openssl rand -base64 36)", api.MinAdminTokenLen)
		}
		if err := db.Migrate(ctx, pool); err != nil {
			return err
		}
		return serve(ctx, &api.Server{
			Store:      store.New(pool),
			Auth:       auth.New(pool),
			Log:        slog.New(slog.NewJSONHandler(os.Stderr, nil)),
			Version:    version,
			AdminToken: adminToken,
		})

	case args[0] == "migrate":
		return db.Migrate(ctx, pool)

	case len(args) == 4 && args[0] == "agent" && args[1] == "create":
		a, key, err := auth.CreateAgent(ctx, pool, args[2], args[3])
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "created agent %q in space %q (id %s)\nAPI key (shown once):\n", a.Name, args[2], a.ID)
		fmt.Println(key)
		return nil

	case len(args) == 4 && args[0] == "agent" && args[1] == "revoke":
		return auth.RevokeAgent(ctx, pool, args[2], args[3])

	case len(args) == 2 && args[0] == "agent" && args[1] == "list":
		rows, err := auth.ListAgents(ctx, pool)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "SPACE\tAGENT\tMEMORIES\tCREATED\tSTATUS")
		for _, r := range rows {
			status := "active"
			if r.Revoked != nil {
				status = "revoked " + r.Revoked.Format(time.DateOnly)
			}
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\n", r.Space, r.Name, r.Memories, r.Created.Format(time.DateOnly), status)
		}
		return tw.Flush()
	}
	return errors.New(usage)
}

func serve(ctx context.Context, s *api.Server) error {
	addr := os.Getenv("GINKGO_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second, // agents reuse connections
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	s.Log.Info("listening", "addr", addr, "version", s.Version)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}
