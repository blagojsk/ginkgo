# ginkgo

Long-term memory for AI agents. A single Go binary backed by PostgreSQL that
agents call over **MCP** or a plain **JSON HTTP API** to remember, search,
update and forget things.

- **Private and public segments.** Every memory is either *private* (only the
  agent that wrote it can read it) or *public* (every agent in the same space
  can read it). Only the author can change or delete a memory, public or not.
- **Search** with English full-text ranking (any query word may match, with
  stemming) and a trigram fallback that catches typos.
- **Fast.** One SQL round trip per request, API keys cached in memory,
  keep-alive end to end. Measured locally against Postgres 18 with 2,000
  memories, over HTTP:

  | operation | p50    | p99    |
  |-----------|--------|--------|
  | get       | 0.25 ms | 0.46 ms |
  | create    | 0.8 ms | 3.0 ms |
  | list      | 1.6 ms | 2.2 ms |
  | search (every row matches) | 3.7 ms | 5.0 ms |

  Run `make bench` to reproduce.

> Not to be confused with the [Ginkgo](https://github.com/onsi/ginkgo) Go
> testing framework; the binary here is `ginkgod`.

## Concepts

| | |
|---|---|
| **space** | A group of agents that share public memories (a team, a project). Spaces never see each other. |
| **agent** | An identity with one API key (`gk_…`), belonging to one space. |
| **memory** | Text (≤ 64 KiB) with `visibility` (`private` default, or `public`), lowercase `tags`, and a JSON `metadata` object. |

Read access: your own memories + public memories in your space.
Write access: your own memories only. Memories you can't read return 404, never 403.

## Connect an agent

### MCP (Claude Code, Claude Desktop, any MCP client)

```bash
claude mcp add --transport http ginkgo https://memory.example.com/mcp \
  --header "Authorization: Bearer gk_..."
```

Tools: `remember`, `recall`, `get_memory`, `update_memory`, `forget`.
The server also sends instructions telling the model when to use them.

### HTTP

All `/v1` routes take `Authorization: Bearer gk_...`.

| method | path | body / query |
|---|---|---|
| `POST` | `/v1/memories` | `{"content", "visibility"?, "tags"?, "metadata"?}` → 201 |
| `GET` | `/v1/memories` | `?visibility=private\|public&tag=a&tag=b&mine=true&limit=20&before=<id>&q=<search>` |
| `GET` | `/v1/memories/{id}` | |
| `PATCH` | `/v1/memories/{id}` | any of `content`, `visibility`, `tags`, `metadata` |
| `DELETE` | `/v1/memories/{id}` | → 204 |
| `POST` | `/v1/search` | `{"query", "tags"?, "visibility"?, "mine"?, "limit"?}` |
| `GET` | `/v1/me` | the calling agent |
| `GET` | `/healthz` | no auth |

```bash
curl -s https://memory.example.com/v1/memories \
  -H "Authorization: Bearer $GINKGO_KEY" \
  -d '{"content":"Staging DB resets nightly at 02:00 UTC","visibility":"public","tags":["staging"]}'

curl -s https://memory.example.com/v1/search \
  -H "Authorization: Bearer $GINKGO_KEY" \
  -d '{"query":"when does staging reset?"}'
```

`limit` is capped at 100. List results are newest first; page with
`before=<last id>`. Search results carry a `score`.

## Run locally

```bash
make test          # starts Postgres 18 in Docker, runs integration tests
GINKGO_DATABASE_URL=postgres://postgres:ginkgo@localhost:55432/ginkgo?sslmode=disable \
  go run ./cmd/ginkgod agent create dev me      # prints an API key once
GINKGO_DATABASE_URL=... go run ./cmd/ginkgod serve   # :8090
```

The database needs the `pg_trgm` extension (`CREATE EXTENSION pg_trgm` as a
superuser); migrations run automatically on `serve`.

## Deploy (systemd + nginx + PostgreSQL on one host)

`deploy/` holds a hardened systemd unit, an nginx site, and two scripts.
The app connects to Postgres over the local Unix socket with peer auth, so
there is no database password.

```bash
make provision DEPLOY_HOST=<ssh-host> DOMAIN=memory.example.com   # once
make deploy    DEPLOY_HOST=<ssh-host>                             # every release
make agent     DEPLOY_HOST=<ssh-host> SPACE=team NAME=claude-laptop
```

`deploy` builds a static linux/amd64 binary, swaps it in, health-checks it, and
rolls back to the previous binary if the check fails.

Revoke a key on the host with `ginkgod agent revoke <space> <name>`; it stops
working within 60 seconds (the key cache TTL).

## Configuration

| variable | default | |
|---|---|---|
| `GINKGO_DATABASE_URL` | — | required |
| `GINKGO_ADDR` | `127.0.0.1:8090` | listen address |
| `GINKGO_DB_MAX_CONNS` | `8` | pool size |

## Roadmap

- Semantic (vector) search with pgvector, once an embedding source is chosen.
- Memory expiry / TTL and importance scores.
- Per-agent rate limits.

## License

MIT
