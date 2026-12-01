# ginkgo

Long-term memory for AI agents. A single Go binary backed by PostgreSQL that
agents call over **MCP** or a plain **JSON HTTP API** to remember, recall,
update and forget things, with layered memory for people and organizations.

> Not to be confused with the [Ginkgo](https://github.com/onsi/ginkgo) Go
> testing framework; the binary here is `ginkgod`.

## Memory model

Full design: [docs/design/memory-model.md](docs/design/memory-model.md).

Users belong to **organizations**; an org has **workspaces** (members-only
containers, one per project). Users can also have personal workspaces
(`~/name`). Every memory lives in one of four layers, from lowest to highest
precedence:

| layer | who can read it | who can write it |
|---|---|---|
| `org` | every member of the org | org owners/admins, org keys |
| `user` | that user only | that user |
| `workspace` | members of that workspace | workspace writers, keys pinned to it |
| `user@workspace` | that user only | that user |

- **Isolation: lookups go up, never down.** No user or org key reads
  another user's personal layers, org owners included. An org key
  sees only the org layer; a workspace key sees its workspace and the org.
- **Inheritance.** A recall from a workspace searches every layer visible
  from there (org + user + that workspace + your notes in it). Without a
  workspace: org + user.
- **Precedence.** Memories may carry a `key` (e.g. `code-style.indent`). The
  same key in a more specific layer overrides the less specific ones; recall
  returns only the winner (`shadows` says how many it overrides;
  `include_shadowed` shows them). Results also carry `layer`, `scope` and
  `precedence`.

## Connect an agent

Issue a key (operator UI or CLI), then in Claude Code, per project:

```bash
claude mcp add --transport http ginkgo https://memory.example.com/mcp \
  --header "Authorization: Bearer gk_..." \
  --header "X-Ginkgo-Workspace: acme/payments"
```

Workspaces are always written `org/name` or `~/name` (personal; created on
first write). `X-Ginkgo-Workspace` sets the workspace context for every call (any call can
override it with `workspace`). MCP tools: `remember`, `recall`, `get_memory`,
`update_memory`, `promote_memory`, `forget`. `remember` always takes an
explicit `layer`; there is no default.

### HTTP

All `/v1` routes take `Authorization: Bearer gk_...` and honour
`X-Ginkgo-Workspace`.

| method | path | |
|---|---|---|
| `POST` | `/v1/memories` | `{"content", "layer", "workspace"?, "org"?, "key"?, "tags"?, "metadata"?}` → 201. An existing key in the same scope is replaced. |
| `GET` | `/v1/memories` | `?q=&workspace=&layer=&tag=&key=&all=true&include_shadowed=true&limit=&before=` |
| `POST` | `/v1/search` | `{"query", "workspace"?, "layers"?, "tags"?, "key"?, "include_shadowed"?, "all"?, "limit"?}` |
| `GET` `PATCH` `DELETE` | `/v1/memories/{id}` | patch any of `content`, `key` (`""` removes), `tags`, `metadata` |
| `POST` | `/v1/memories/{id}/promote` | `{"layer", "workspace"?}`: copy into another layer you may write |
| `GET` | `/v1/me` | the caller, its orgs and workspaces |
| `GET` | `/healthz` | no auth |

Memories you can't read return 404. Changing one you can read but not write
returns 403, and so does using a workspace you don't belong to as context.

Keys are cached for 60 s and memberships for 30 s. Changes made through the
server (UI or API) apply at once; changes made with the CLI or another
process can take that long to reach a running server.

## Speed

One or two SQL round trips per request; keys and memberships cached in
memory; keep-alive end to end. Measured locally against Postgres 18 with
2,000 memories spread over all four layers (`make bench`):

| operation | p50 | p99 |
|---|---|---|
| get | 0.6 ms | 0.8 ms |
| create | 1.6 ms | 2.8 ms |
| list (workspace context) | 1.6 ms | 1.9 ms |
| search (every row matches) | 3.9 ms | 4.7 ms |

Search is lexical (English full-text with a trigram fallback for typos), not
semantic. pgvector is provisioned for when an embedding source is chosen.

## Operator UI

Set `GINKGO_ADMIN_TOKEN` (32+ characters) to enable `/admin`: an overview per
layer, shared-memory browser and editor, a tag graph, organizations, members,
workspaces, users and API keys. The UI shows **counts only** for personal
layers; it never displays their content. That is a display rule, not a wall:
the operator runs the database and can mint keys, so they must be trusted. The token is exchanged for an HttpOnly session; the UI is
served with a strict CSP and rejects cross-site writes.

## CLI

```bash
ginkgod org create acme "Acme Corp"
ginkgod user create ana
ginkgod org add-member acme ana owner
ginkgod workspace create acme/payments
ginkgod workspace add-member acme/payments ana writer
ginkgod key create @ana laptop            # user key
ginkgod key create acme/payments ci       # workspace-pinned org key
ginkgod key list | key revoke <id>
```

## Run locally

```bash
make test     # starts Postgres 18 in Docker, runs the integration tests
make bench    # latency numbers
GINKGO_DATABASE_URL=postgres://postgres:ginkgo@localhost:55432/ginkgo?sslmode=disable \
  go run ./cmd/ginkgod serve     # 127.0.0.1:8090, migrates on start
```

The database needs `pg_trgm` (`CREATE EXTENSION pg_trgm` as a superuser).

## Deploy (systemd + nginx + PostgreSQL on one host)

`deploy/` holds a hardened systemd unit, an nginx site and two scripts. The
app reaches Postgres over the local Unix socket with peer auth, so there is no
database password.

```bash
make provision DEPLOY_HOST=<ssh-host> DOMAIN=memory.example.com   # once
make deploy    DEPLOY_HOST=<ssh-host>                             # every release
make admin     DEPLOY_HOST=<ssh-host> CMD="org create acme"
make key       DEPLOY_HOST=<ssh-host> OWNER=@ana NAME=laptop
```

`deploy` builds a static linux/amd64 binary, swaps it in, health-checks it and
rolls back if the check fails.

## Configuration

| variable | default | |
|---|---|---|
| `GINKGO_DATABASE_URL` | — | required |
| `GINKGO_ADDR` | `127.0.0.1:8090` | listen address |
| `GINKGO_DB_MAX_CONNS` | `8` | pool size |
| `GINKGO_ADMIN_TOKEN` | unset | enables `/admin` |

## Roadmap

- Semantic search with pgvector once an embedding source is chosen.
- Self-service UI for users to manage their own memories.
- Memory expiry and per-key rate limits.

## License

MIT
