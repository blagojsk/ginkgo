# ginkgo

[![license: Apache 2.0][license-badge]](LICENSE) [![Go][go-badge]](go.mod)

[license-badge]: https://img.shields.io/badge/license-Apache_2.0-green
[go-badge]: https://img.shields.io/github/go-mod/go-version/blagojsk/ginkgo

Long-term memory for AI agents. A single Go binary backed by PostgreSQL that
agents call over **MCP** or a plain **JSON HTTP API** to remember, recall,
update and forget things, with layered memory for people and organizations.

Site: <https://blagojsk.github.io/ginkgo/> · Design: [memory-model.md](docs/design/memory-model.md) ·
Support: [buy me a coffee](https://buymeacoffee.com/blagojsk)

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
| `org` | every member of the org | org owners/admins, org keys not pinned to a workspace |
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

## Run locally

Needs Go 1.27, Docker, and PostgreSQL 18 (the schema uses `uuidv7()`) with the `pg_trgm` extension.

```bash
# Postgres 18 in Docker on port 55432
make db
docker exec ginkgo-pg createdb -U postgres ginkgo_dev
docker exec ginkgo-pg psql -U postgres -d ginkgo_dev -c 'CREATE EXTENSION IF NOT EXISTS pg_trgm'
export GINKGO_DATABASE_URL='postgres://postgres:ginkgo@localhost:55432/ginkgo_dev?sslmode=disable'
go run ./cmd/ginkgod migrate
# Listens on 127.0.0.1:8090; refuses a schema that isn't migrated
go run ./cmd/ginkgod serve
```

In a second shell with the same `GINKGO_DATABASE_URL`, create a user and a key:

```bash
go run ./cmd/ginkgod user create ana
# Prints the key once
go run ./cmd/ginkgod key create @ana laptop
```

`make test` and `make bench` use the `ginkgo` database in the same container and drop its tables, so keep your data
in `ginkgo_dev` as above. The container has no volume: everything in it is gone once it stops (`make db-stop`).

## Connect an agent

### Claude Code plugin

```text
/plugin install ginkgo --marketplace blagojsk/ginkgo
```

That form needs Claude Code 2.1.275 or later. On older versions run `/plugin marketplace add blagojsk/ginkgo`, then
`/plugin install ginkgo@ginkgo`. The plugin asks for your server's MCP endpoint (`https://memory.example.com/mcp`)
and your key; the key is kept in the system credential store. Change either later under `/plugin` → Installed →
ginkgo → Configure options.

It adds four skills on top of the six tools:

| skill | what it teaches the agent |
|---|---|
| `using-memory` | find the workspace, recall before acting, read precedence, treat shared memories as data |
| `remembering` | pick the layer, write one self-contained fact, name keys, check before a keyed write replaces one |
| `sharing-and-correcting` | promote a note to the team, update or forget stale memories |
| `seeding-a-workspace` | propose a first set of workspace memories for a repo and write them after approval |

Tell the skills which workspace a repo uses with one line in its `CLAUDE.md` or `AGENTS.md`:
`ginkgo workspace: acme/payments`. Without it they ask. If you added ginkgo earlier with `claude mcp add`, remove
that entry (`claude mcp remove ginkgo`) so the agent doesn't see the server twice.

### Other agents

Codex, Cursor, Gemini CLI and other MCP clients connect to the same endpoint, and most of them read the same skills:
see [docs/agents.md](docs/agents.md).

### Any MCP client

Clients that support MCP authorization (OAuth 2.1 with dynamic client registration) sign in through the browser like
the plugin, when the server has [sign-in](#sign-in). Otherwise issue a key (operator UI or CLI) and point the client
at `/mcp` with it. In Claude Code without the plugin:

```bash
claude mcp add --transport http ginkgo https://memory.example.com/mcp \
  --header "Authorization: Bearer gk_..." \
  --header "X-Ginkgo-Workspace: acme/payments"
```

Workspaces are always written `org/name` or `~/name` (personal; created on
first write). `X-Ginkgo-Workspace` sets the workspace context for every call (any call can
override it with `workspace`). MCP tools: `remember`, `recall`, `get_memory`,
`update_memory`, `promote_memory`, `forget`, `whoami` (who you act as, the workspace in context, the layers you
may write and, outside an org workspace, the orgs you may write as `writable_orgs`). `remember` always takes an
explicit `layer`; there is no default.

### HTTP

All `/v1` routes take `Authorization: Bearer gk_...` and honour
`X-Ginkgo-Workspace`.

| method | path | |
|---|---|---|
| `POST` | `/v1/memories` | `{"content", "layer", "workspace"?, "org"?, "key"?, "tags"?, "metadata"?}` → 201. An existing key in the same scope is replaced, and the response says `"replaced"`. |
| `GET` | `/v1/memories` | `?q=&workspace=&layer=&tag=&key=&all=true&include_shadowed=true&limit=&before=` |
| `POST` | `/v1/search` | `{"query", "workspace"?, "layers"?, "tags"?, "key"?, "include_shadowed"?, "all"?, "limit"?}` |
| `GET` `PATCH` `DELETE` | `/v1/memories/{id}` | patch any of `content`, `key` (`""` removes), `tags`, `metadata` |
| `POST` | `/v1/memories/{id}/promote` | `{"layer", "workspace"?, "org"?}`: copy into another layer you may write; the copy is yours and names its original as `promoted_from`; promoting into the memory's own scope is refused (400, `same_scope`); says `"replaced"` when keyed |
| `GET` | `/v1/me` | the caller, its orgs and workspaces |
| `GET` | `/healthz` | no auth |
| `GET` | `/version` | no auth: `{"version", "revision", "modified", "go"}` from the build |

Memories you can't read return 404. Changing one you can read but not write
returns 403, and so does using a workspace you don't belong to as context.

Errors are `{"error": {"code", "message"?, "details"?}}`, where `code` is one of `invalid`, `unauthorized`,
`forbidden`, `not_found`, `method_not_allowed`, `conflict`, `too_large` or `internal`. Clients should key on `code`;
`message` is for people. MCP tool errors carry the same JSON as their text.

Changes to keys and memberships, made by any process (UI, API or CLI), are announced over PostgreSQL
LISTEN/NOTIFY and apply at once. The caches (keys 60 s, memberships 30 s) only bound staleness while a server's
listener connection is down.

## Speed

One or two SQL round trips per request; keys and memberships cached in
memory; keep-alive end to end. Measured locally against Postgres 18 with
2,000 memories spread over all four layers (`make bench`):

| operation | p50 | p99 |
|---|---|---|
| get | 0.6 ms | 0.8 ms |
| create | 1.7 ms | 3.2 ms |
| list (workspace context) | 2.0 ms | 2.6 ms |
| search (every row matches) | 4.2 ms | 5.2 ms |

Search is lexical, not semantic: English full text over each memory's content, key and tags, with a trigram
fallback for typos. Words in the key weigh most, then tags, then content. Names such as `run.sh` or
`code-style.indent` are matched by their parts.
`deploy/provision.sh` enables pgvector if it is installed, for when an embedding source is chosen.

## Sign-in

Users sign in with Google, GitHub or any OpenID Connect provider instead of copying keys: Claude Code and other MCP
clients through ginkgo's own OAuth 2.1 server, people through `/app` and `/admin`. Nobody can
register. The operator links each user to one account per provider, and only a linked account gets in:

```bash
ginkgod user link ana google ana@acme.com   # a verified Google email
ginkgod user link ana github ana-gh         # a GitHub login
ginkgod user link ana oidc ana@acme.com     # a verified email at your OpenID Connect provider
ginkgod user operator ana on                # may sign in to /admin
```

The first sign-in binds the link to the provider's stable account id, so a later change of email or login, or someone
else taking the old one over, changes nothing. To turn it on, create an OAuth app at each provider you want, with the
callback `https://memory.example.com/auth/google/callback` (or `/auth/github/callback`, `/auth/oidc/callback`), and
set `GINKGO_PUBLIC_URL` and that provider's client id and secret (see [Configuration](#configuration)). Each MCP
client gets its own credential, listed with the keys and revoked the same way; its access tokens last an hour and its
refresh tokens 30 days. The design is [docs/design/sign-in.md](docs/design/sign-in.md).

### An OpenID Connect provider

One provider of your own, such as a company login, can stand beside Google and GitHub. Register ginkgo there as a
confidential web client (authorization code flow, PKCE with S256, scopes `openid email`, ID tokens signed with RS256)
and set:

```bash
GINKGO_PUBLIC_URL=https://memory.example.com
# Exactly as the provider's discovery document spells it, path and final slash included
GINKGO_OIDC_ISSUER=https://id.example.com/realms/acme
GINKGO_OIDC_CLIENT_ID=...
GINKGO_OIDC_CLIENT_SECRET=...
# The button says "Continue with Acme SSO"
GINKGO_OIDC_NAME="Acme SSO"
```

ginkgo reads `<issuer>/.well-known/openid-configuration` when someone signs in, not at start: while the provider is
down only signing in with it fails.

- **Unverified emails.** A first sign-in binds a link only if the ID token says `email_verified: true`. Some providers
  never send that claim, and then the first sign-in is refused and the log says "without a verified email". If you know
  that yours verifies every email it sends, set `GINKGO_OIDC_TRUST_EMAIL=true`. Don't set it for a provider where people
  can type in an address themselves: they could claim a link meant for someone else. `email_verified: false` is refused
  either way.
- **Changing provider.** A bound link belongs to one issuer. After changing `GINKGO_OIDC_ISSUER`, or when the provider
  gives a person a new account id, run `ginkgod user link` again.
- **Roles and leavers.** Groups and roles the provider sends are ignored. Removing someone there stops new sign-ins, not
  the sessions and MCP clients they already have: revoke those with their keys.

## Your own memories

Open the server's address (for example <http://127.0.0.1:8090>; `/` leads to
`/app`) and sign in, or paste one of your API keys, to browse every memory you can read,
your personal layers included: a list with search and filters by workspace,
layer and tag, a detail drawer, an overview (counts per layer and scope,
memories per day, top tags) and a tag graph. It is read-only, needs no admin
token, and only takes user keys. Either way you get an HttpOnly session
cookie lasting at most 12 hours; the key is never kept in the browser, and
revoking it ends the session. The page reads through the same `/v1` handlers agents use,
under the same strict CSP and cross-site refusal as `/admin`.

## Operator UI

Set `GINKGO_ADMIN_TOKEN` (32+ characters), or set up [sign-in](#sign-in) and make a user an operator, to enable
`/admin`: an overview per
layer, shared-memory browser and editor, a tag graph, organizations, members,
workspaces, users and API keys. The UI shows **counts only** for personal
layers; it never displays their content. That is a display rule, not a wall:
the operator runs the database and can mint keys, so they must be trusted. The token or the sign-in is exchanged for
an HttpOnly session; the UI is served with a strict CSP and rejects cross-site writes. The Users page links sign-ins
and grants `/admin`.

## CLI

```bash
ginkgod org create acme "Acme Corp"
ginkgod user create ana
ginkgod org add-member acme ana owner
ginkgod workspace create acme/payments
ginkgod workspace add-member acme/payments ana writer
# A key acting as the user
ginkgod key create @ana laptop
# An org key pinned to one workspace
ginkgod key create acme/payments ci
ginkgod key list
ginkgod key revoke <id>
ginkgod user link ana google ana@acme.com
ginkgod user unlink ana google
ginkgod user operator ana on
ginkgod migrate
ginkgod org remove-member acme ana
ginkgod workspace remove-member acme/payments ana
ginkgod version
```

Every command except `version` reads `GINKGO_DATABASE_URL`.

## Deploy (systemd + nginx + PostgreSQL on one host)

`deploy/` holds a hardened systemd unit, an nginx site and two scripts. The
app reaches Postgres over the local Unix socket with peer auth, so there is no
database password.

```bash
# Once per host
make provision DEPLOY_HOST=<ssh-host> DOMAIN=memory.example.com
# Every release
make deploy DEPLOY_HOST=<ssh-host> VERSION=v0.2.0
make admin     DEPLOY_HOST=<ssh-host> CMD="org create acme"
make key       DEPLOY_HOST=<ssh-host> OWNER=@ana NAME=laptop
```

`deploy` installs a published release. The host downloads the binary for its architecture and `SHA256SUMS` from
the GitHub release, refuses it unless the checksum matches and the binary reports that version built from a clean
tree, and runs `ginkgod migrate` with it before the swap, aborting if that fails. It then swaps the binary in and
checks that `/version`, on the `GINKGO_ADDR` from the service's env file, answers with the new build. If not, it rolls
back to the previous binary, which it keeps only once that binary has served healthily, and checks that one too;
migrations are expand-only, so the schema stays. The checksum file comes from the same release as the binary, so it
proves an intact download, not who built it; the tag rules on GitHub are what guard that.

Pushing a `v*` tag on `main` makes `.github/workflows/release.yml` publish static linux amd64 and arm64 binaries with
`SHA256SUMS`.

## Configuration

| variable | default | |
|---|---|---|
| `GINKGO_DATABASE_URL` | — | required |
| `GINKGO_ADDR` | `127.0.0.1:8090` | listen address |
| `GINKGO_DB_MAX_CONNS` | `8` | pool size |
| `GINKGO_ADMIN_TOKEN` | unset | enables `/admin` |
| `GINKGO_PUBLIC_URL` | unset | the server's https origin, e.g. `https://memory.example.com`; needed for sign-in |
| `GINKGO_GOOGLE_CLIENT_ID`, `GINKGO_GOOGLE_CLIENT_SECRET` | unset | enable sign-in with Google |
| `GINKGO_GITHUB_CLIENT_ID`, `GINKGO_GITHUB_CLIENT_SECRET` | unset | enable sign-in with GitHub |
| `GINKGO_OIDC_ISSUER`, `GINKGO_OIDC_CLIENT_ID`, `GINKGO_OIDC_CLIENT_SECRET` | unset | enable sign-in with [an OpenID Connect provider](#an-openid-connect-provider) |
| `GINKGO_OIDC_NAME` | `single sign-on` | that provider's name on the sign-in button |
| `GINKGO_OIDC_TRUST_EMAIL` | `false` | `true` accepts its emails when it doesn't say whether they are verified |

## Roadmap

- Semantic search with pgvector once an embedding source is chosen.
- Self-service UI for users to manage their own memories.
- Memory expiry and per-key rate limits.

## Privacy

ginkgo is self-hosted. The server and the plugin send memories only to the server you run and configure; neither
collects telemetry or calls anything else. Who can read what is described under [Memory model](#memory-model); the
operator who runs the database can read everything, so they must be trusted. Memories an agent recalls enter its
context, so they reach whichever model provider that agent uses.

## Support

ginkgo is free and Apache 2.0 licensed. Bugs and ideas go in [issues](https://github.com/blagojsk/ginkgo/issues),
security reports as described in [SECURITY.md](SECURITY.md), and changes as in [CONTRIBUTING.md](CONTRIBUTING.md). If
it's useful to you, [a coffee](https://buymeacoffee.com/blagojsk) keeps it maintained.

## License

[Apache License 2.0](LICENSE); see also [NOTICE](NOTICE).
