// Command ginkgod is the ginkgo memory server and its admin CLI.
//
//	ginkgod serve      run the server (applies migrations first)
//	ginkgod migrate    apply migrations and exit
//
// plus directory and key commands; run ginkgod without arguments for the list.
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
	"strings"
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
  ginkgod serve | migrate | version
  ginkgod org create <slug> [name]
  ginkgod org add-member <org> <user> [owner|admin|member]
  ginkgod org remove-member <org> <user>
  ginkgod user create <handle> [name]
  ginkgod workspace create <org>/<slug> [name]
  ginkgod workspace add-member <org>/<slug> <user> [writer|reader]
  ginkgod workspace remove-member <org>/<slug> <user>
  ginkgod key create @<user> <name>          key acting as the user
  ginkgod key create <org>[/<workspace>] <name>  org key, optionally pinned to a workspace
  ginkgod key revoke <key-id>
  ginkgod key list`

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
	}
	return admin(ctx, store.New(pool), auth.New(pool), args)
}

func admin(ctx context.Context, st *store.Store, au *auth.Auth, args []string) error {
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	cmd := strings.Join(args[:min(2, len(args))], " ")
	need := func(n int) error {
		if len(args) < n {
			return errors.New(usage)
		}
		return nil
	}
	if err := need(2); err != nil {
		return err
	}
	switch cmd {
	case "org create":
		if err := need(3); err != nil {
			return err
		}
		o, err := st.CreateOrg(ctx, arg(2), strings.Join(args[min(3, len(args)):], " "))
		if err == nil {
			fmt.Println("created org", o.Slug)
		}
		return err
	case "org add-member":
		if err := need(4); err != nil {
			return err
		}
		return st.SetOrgMember(ctx, arg(2), strings.TrimPrefix(arg(3), "@"), arg(4))
	case "org remove-member":
		if err := need(4); err != nil {
			return err
		}
		return st.RemoveOrgMember(ctx, arg(2), strings.TrimPrefix(arg(3), "@"))
	case "user create":
		if err := need(3); err != nil {
			return err
		}
		u, err := st.CreateUser(ctx, strings.TrimPrefix(arg(2), "@"), strings.Join(args[min(3, len(args)):], " "))
		if err == nil {
			fmt.Println("created user @" + u.Handle)
		}
		return err
	case "workspace create":
		if err := need(3); err != nil {
			return err
		}
		w, err := st.CreateWorkspace(ctx, arg(2), strings.Join(args[min(3, len(args)):], " "))
		if err == nil {
			fmt.Println("created workspace", w.Path)
		}
		return err
	case "workspace add-member":
		if err := need(4); err != nil {
			return err
		}
		return st.SetWorkspaceMember(ctx, arg(2), strings.TrimPrefix(arg(3), "@"), arg(4))
	case "workspace remove-member":
		if err := need(4); err != nil {
			return err
		}
		return st.RemoveWorkspaceMember(ctx, arg(2), strings.TrimPrefix(arg(3), "@"))
	case "key create":
		if err := need(4); err != nil {
			return err
		}
		var (
			k   *auth.Key
			key string
			err error
		)
		if h, ok := strings.CutPrefix(arg(2), "@"); ok {
			k, key, err = au.CreateUserKey(ctx, h, strings.Join(args[3:], " "))
		} else {
			k, key, err = au.CreateOrgKey(ctx, arg(2), strings.Join(args[3:], " "))
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "created %s key %q for %s (id %s)\nAPI key (shown once):\n", k.Kind, k.Name, k.Owner, k.ID)
		fmt.Println(key)
		return nil
	case "key revoke":
		if err := need(3); err != nil {
			return err
		}
		return au.RevokeKey(ctx, arg(2))
	case "key list":
		ks, err := au.ListKeys(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tOWNER\tKIND\tNAME\tCREATED\tSTATUS")
		for _, k := range ks {
			status := "active"
			if k.RevokedAt != nil {
				status = "revoked " + k.RevokedAt.Format(time.DateOnly)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", k.ID, k.Owner, k.Kind, k.Name, k.CreatedAt.Format(time.DateOnly), status)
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
