# ginkgo — repository rules

Long-term memory for AI agents: one Go binary (`ginkgod`) on PostgreSQL, spoken to over MCP and a JSON HTTP API, with
layered memory for users and organizations. The design is `docs/design/memory-model.md`; read it before touching
access, search or precedence.

## Never, at all

- **Never store a key or token in clear.** API keys are kept as their SHA-256 and shown once, when created. Secrets are
  compared in constant time.
- **Never query memories without the caller's scope set.** Every read goes through `readable`/`reachable` in
  `internal/store/access.go`; no handler or tool builds its own scope filter.
- **Never let the operator API read a personal layer.** Every content query in `internal/store/operator.go` is limited
  to `org` and `workspace` scopes; the operator sees counts only for `user` and `user@workspace`.
- **Never pick a layer for the caller.** `remember` and `POST /v1/memories` take an explicit `layer`; there is no
  default.
- **Never put agent-written text into the DOM as HTML.** The admin UI builds nodes with `createElement`/`textContent`.
- **Never commit secrets or personal data**: env files, dumps, keys, real names or addresses. Examples use `acme`,
  `ana`, `memory.example.com`.

## Never, unless explicitly asked

- Push to `main`, merge, tag or force-push. Work goes on a branch with a pull request.
- Deploy, or run anything against a production host or database.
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

- Integration tests run against a real PostgreSQL 18; no mocks of the store. New behaviour comes with a test that fails
  without it.
- `-count=1` is what makes a run evidence; a cached `ok` is not.
- Tests skip without `GINKGO_TEST_DATABASE_URL`, so a run that printed no failures but set no database proved nothing.

## Before a commit or a suggestion

```bash
mkdir -p logs && make check > logs/check.log 2>&1
```

`make check` is `quick` (gofmt, vet, staticcheck, line lengths) then `heavy` (build, govulncheck, `go test -race`
against a throwaway tmpfs Postgres removed with its volume). `make quick` alone while working; `make test` and
`make bench` reuse a long-lived local Postgres on port 55432.

## Not yet done (2026-12-07)

- `serve` migrates on start, and the migration ledger stores no checksum: move migrations to `ginkgod migrate` only,
  run by the deploy, and refuse a changed applied file.
- The version is a `-X`-style variable defaulting to `dev`: stamp it from VCS build info and answer it on `/version`,
  which the deploy checks.
- Releases are built on the operator's machine by `deploy/deploy.sh`: build them from a version tag instead, with
  `SHA256SUMS`, and have the host fetch and verify a published release.
- Error bodies carry English sentences: return a stable code plus details, and let clients own the text.
- `.github/workflows/ci.yml` runs the tests on GitHub; the local gate is the one that counts.
- No coverage floor yet.
