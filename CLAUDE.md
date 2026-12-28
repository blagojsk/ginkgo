# ginkgo — repository rules

Long-term memory for AI agents: one Go binary (`ginkgod`) on PostgreSQL, spoken to over MCP and a JSON HTTP API, with
layered memory for users and organizations. The design is `docs/design/memory-model.md`; read it before touching
access, search or precedence. Sign-in, OAuth and sessions are `docs/design/sign-in.md`; read it before touching
`internal/auth` or credentials.

ginkgo workspace: ~/ginkgo

The project remembers itself: with the ginkgo plugin installed, agents recall from and write to the personal
workspace above, on whatever server each contributor runs. Nothing there is shared through this repository.

## Never, at all

- **Never store a key or token in clear.** API keys are kept as their SHA-256 and shown once, when created. Secrets are
  compared in constant time.
- **Never query memories without the caller's scope set.** Every read goes through `readable`/`reachable` in
  `internal/store/access.go`; no handler or tool builds its own scope filter.
- **Never let the operator API read a personal layer.** Every content query in `internal/store/operator.go` is limited
  to `org` and `workspace` scopes; the operator sees counts only for `user` and `user@workspace`.
- **Never pick a layer for the caller.** `remember` and `POST /v1/memories` take an explicit `layer`; there is no
  default.
- **Never put agent-written text into the DOM as HTML.** The web UIs (`/admin`, `/app`) build nodes with
  `createElement`/`textContent`.
- **Never commit secrets or personal data**: env files, dumps, keys, real names or addresses. Examples use `acme`,
  `ana`, `memory.example.com`.

## Never, unless explicitly asked

- Deploy, or run anything else against the production host or database. ginkgo is used internally only for now, with
  one environment, production, and no TEST. A deploy is `make deploy` of a published tag, then a check that
  `/version` reports that tag.
- Push to `main`, merge, tag or force-push. Work goes on a branch with a pull request.
- Add a dependency. `pgx` and the MCP Go SDK are the whole list; anything more needs its reason written down here.
- Change an applied migration. A schema change is a new `NNNN_name.sql`, expand first, contract in a later release.

## Code

- `context.Context` first on I/O; wrap errors with `%w`, test them with `errors.Is`.
- SQL is hand-written and parameterised, inside `internal/store`. HTTP and MCP handlers are thin: parse, call the store,
  encode.
- A memory the caller cannot read is a 404; an action refused on one they can read is a 403.
- Workspace references are always `org/name` or `~/name`. A personal workspace is created by its first write, never by
  a read.
- Comments only for a non-obvious why. Lines are at most 120 characters outside gofmt-owned files.
- Commits are conventional (`feat`, `fix`, `docs`, `ci`, …) and carry no AI attribution.

## Tests

- Integration tests run against a real PostgreSQL 19; no mocks of the store. New behaviour comes with a test that fails
  without it.
- The web UIs (`internal/api/ui` for `/admin`, `internal/api/app` for `/app`, sharing `ui/lib.js`) stay plain
  JavaScript with no build step. Their tests (`test/ui`, `make ui-test`) use Node's own test runner over a fake DOM
  that throws on any HTML-parsing sink; no npm packages.
- `-count=1` is what makes a run evidence; a cached `ok` is not.
- Tests skip without `GINKGO_TEST_DATABASE_URL`, so a run that printed no failures but set no database proved nothing.

## Before a commit or a suggestion

```bash
mkdir -p logs && make check > logs/check.log 2>&1
```

`make check` is `quick` (gofmt, vet, staticcheck, line lengths, shellcheck, actionlint, the UI tests) then `heavy`
(build, govulncheck, and `make cover`: `go test -race` against a throwaway tmpfs Postgres removed with its volume,
failing if any statement was never run). `heavy` runs under `GATE_LOCK` when it is set: a command that holds the
machine's one heavy-gate lock. The only checks GitHub runs are its own security checks (code scanning, secret scanning,
dependency review); this gate is the only quality check, and its log goes on the pull request. A pull request merges
only once those have passed too, so whoever asks for the merge reads them first, at that commit; when dependency review
fails with no change of ours, the package is updated or the maintainer accepts the finding by name. `make quick` alone
while working; `make test` and `make bench` reuse a long-lived local Postgres on port 55432.
