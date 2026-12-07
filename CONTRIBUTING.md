# Contributing to ginkgo

Thanks for helping. Bugs and ideas go in [issues](https://github.com/blagojsk/ginkgo/issues); for anything larger
than a small fix, open an issue first so we can agree on the approach.

## Before you start

- Read [docs/design/memory-model.md](docs/design/memory-model.md) before touching access, search or precedence.
- [CLAUDE.md](CLAUDE.md) holds the repository rules. They apply to people and AI agents alike.
- You need Go 1.27, Docker and Node 20 or newer (for the admin UI's tests; no npm packages). See
  [Run locally](README.md#run-locally).

## Making a change

1. Branch from `main`.
2. Add a test that fails without your change. Integration tests run against a real PostgreSQL 18; the store isn't
   mocked.
3. Run the gate and read its result:

   ```bash
   mkdir -p logs && make check > logs/check.log 2>&1; echo $?
   ```

   It runs gofmt, vet, staticcheck, a 120-column line check, the admin UI's tests, the build, govulncheck and
   `go test -race` against a throwaway Postgres. Go coverage is held at 100%: the gate fails on any block no test
   ran.
4. Use [conventional commits](https://www.conventionalcommits.org/) (`feat`, `fix`, `docs`, `ci`, …).
5. Open a pull request that says what changed, why, and how you tested it.

## Ground rules

- A schema change is a new migration file. Applied migrations never change.
- No new dependencies without a reason written down in `CLAUDE.md`.
- Never commit secrets, dumps or personal data. Examples use `acme`, `ana` and `memory.example.com`.

## The plugin

The Claude Code plugin lives in [`plugin/`](plugin), and the repository root is its marketplace. Check it with
`claude plugin validate ./` and `claude plugin validate ./plugin`. Try it locally with
`claude --plugin-dir ./plugin`. Bump `version` in `plugin/.claude-plugin/plugin.json` with every plugin change:
installed copies update only when it changes.
