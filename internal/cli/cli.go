// Package cli implements the ginkgod commands: the server, migrations and
// the directory and key administration. Everything it touches outside the
// database (arguments, environment, output) is passed in, so tests drive it
// exactly as main does.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/db"
	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/version"
)

const usage = `usage:
  ginkgod serve | migrate | version
  ginkgod org create <slug> [name]
  ginkgod org add-member <org> <user> [owner|admin|member]
  ginkgod org remove-member <org> <user>
  ginkgod user create <handle> [name]
  ginkgod user link <user> google|github|oidc <email|login>  let that account sign in as the user
  ginkgod user unlink <user> google|github|oidc
  ginkgod user operator <user> on|off                 let the user sign in to /admin
  ginkgod workspace create <org>/<slug> [name]
  ginkgod workspace add-member <org>/<slug> <user> [writer|reader]
  ginkgod workspace remove-member <org>/<slug> <user>
  ginkgod key create @<user> <name>              key acting as the user
  ginkgod key create <org>[/<workspace>] <name>  org key, optionally pinned to a workspace
  ginkgod key revoke <key-id>
  ginkgod key list                                  keys, MCP clients and browser sign-ins`

var errUsage = errors.New(usage)

// env is what a command may touch besides the database.
type env struct {
	getenv         func(string) string
	stdout, stderr io.Writer
}

// Run executes one ginkgod command and returns the process exit code.
func Run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if err := run(ctx, args, env{getenv: getenv, stdout: stdout, stderr: stderr}); err != nil {
		fmt.Fprintln(stderr, "ginkgod:", err)
		return 1
	}
	return 0
}

func run(ctx context.Context, args []string, e env) error {
	if len(args) == 0 {
		return errUsage
	}
	if args[0] == "version" {
		return json.NewEncoder(e.stdout).Encode(version.Get())
	}
	cmd, err := lookup(args)
	if err != nil {
		return err
	}
	url := e.getenv("GINKGO_DATABASE_URL")
	if url == "" {
		return errors.New("GINKGO_DATABASE_URL is not set")
	}
	maxConns, _ := strconv.Atoi(e.getenv("GINKGO_DB_MAX_CONNS")) // unset or unparsable means the default
	if maxConns <= 0 {
		maxConns = 8
	}
	pool, err := db.Open(ctx, url, int32(maxConns))
	if err != nil {
		return err
	}
	defer pool.Close()
	return cmd(ctx, deps{env: e, pool: pool, st: store.New(pool), au: auth.New(pool)}, args)
}
