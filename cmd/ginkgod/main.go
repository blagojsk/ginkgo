// Command ginkgod is the ginkgo memory server and its admin CLI.
//
//	ginkgod serve      run the server
//	ginkgod migrate    apply migrations and exit
//	ginkgod version    print the build's version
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
	"os"
	"os/signal"
	"syscall"

	"github.com/blagojsk/ginkgo/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
