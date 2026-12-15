# Memory model: isolation, inheritance, precedence

Status: **approved 2026-12-01** (decisions A1 and B1 below). Supersedes the
private/public + space model in the first commit.

## 1. Entities

| entity | what it is |
|---|---|
| **user** | A person. Owns API keys for their agents. |
| **organization** | A group of users (members, with a role: `owner`, `admin`, `member`). |
| **workspace** | A container for one project. Owned by an **org** (shared container, its own member list) or by a **user** (personal). Addressed as `org-slug/ws-slug` or `~/ws-slug`. |
| **principal** | Who is calling: a **user key** (acts as that user) or an **org service key** (acts as the org, optionally pinned to one workspace). |

## 2. Layers

Every memory lives in exactly one **scope**. There are four scope kinds,
from most general to most specific:

| layer | scope | readable by | writable by |
|---|---|---|---|
| L1 `org` | organization global | every org member; the org's keys | org `owner`/`admin`; unpinned org keys |
| L2 `user` | the user's global memory | that user only | that user |
| L3 `workspace` | an org workspace (shared container) | that workspace's members; org keys pinned to it | members with the `writer` role; keys pinned to it |
| L4 `user@workspace` | the user's personal layer inside a workspace | that user only, while they can see the workspace | that user |

A personal workspace has no shared layer: its memories are L4 for its owner.

```mermaid
flowchart BT
    subgraph acme [org: acme]
        O["L1 org: acme"]
        W1["L3 workspace: acme/payments"]
        W2["L3 workspace: acme/web"]
    end
    U["L2 user: ana"]
    UW1["L4 ana @ acme/payments"]
    UW1 --> W1 --> O
    UW1 --> U
    W2 --> O
```

Arrows point **up**: a layer can read what is above it, never below.

## 3. Isolation: lookups go up, never down

The readable set for a call is computed from the principal and the
workspace context, and nothing outside it is ever queried:

| caller, context | reads |
|---|---|
| user **ana**, no workspace | L1 of each org she belongs to, L2 ana |
| user **ana**, in `acme/payments` | L1 acme, L2 ana, L3 acme/payments, L4 ana@acme/payments |
| user **bob**, in `acme/payments` | L1 acme, L2 bob, L3 acme/payments, L4 bob@acme/payments (never ana's) |
| org service key **acme** | L1 acme only (+ L3 of the workspace it is pinned to) |
| anyone, in a workspace they aren't a member of | rejected (403 on the context, not an empty result) |

Consequences:

- No principal can read another user's L2 or L4, including org owners.
  "Upper can't look down."
- A workspace never sees another workspace, even in the same org.
- An org never sees its members' personal memories.
- Leaving an org or a workspace removes those layers from the user's
  readable set at once. Their L4 memories in that workspace become
  unreachable; they are kept (owned by the user) and deleted with the
  workspace or on the user's request.

Enforcement: scopes are rows in a `scopes` table; each memory has one
`scope_id`. Per request the server resolves the principal + context into a
short array of scope ids (keys cached 60 s, memberships 30 s; every change
is announced with LISTEN/NOTIFY and applied at once; the TTLs only bound
staleness while the listener is down) and every query filters `scope_id = ANY($readable)`. One indexed
predicate, one round trip, and no code path that can forget it.

## 4. Inheritance

Inheritance means **union**: a recall in a context searches every layer in
its readable set, and each result says where it came from:

```json
{"id": "...", "content": "...", "layer": "workspace", "scope": "acme/payments", "precedence": 3}
```

Agents don't need to know about orgs: they pass a workspace (or set the
`X-Ginkgo-Workspace` header once in their MCP config) and get the right
union.

## 5. Precedence

Memories are free text, so precedence can't merge sentences. It works in
two ways:

1. **Ordering.** Results are ranked by relevance with a small boost per
   layer, so among equally relevant memories the more specific one comes
   first. Results also carry `precedence` so an agent can resolve
   conflicts itself; the MCP instructions tell it to prefer the higher one.
2. **Overrides by key.** A memory may carry an optional `key`
   (for example `code-style.indent`). When several readable layers hold a
   memory with the same key, only the highest-precedence one is returned;
   the winner's `shadows` counts the others, which are returned only with
   `include_shadowed`. This is the real override mechanism: a user can
   override an org convention for one workspace without editing it.

### Decision A: the order between user-global and workspace — **A1 chosen**

Within workspace `acme/payments`, from lowest to highest:

- **A1 (recommended): context beats person.**
  `L1 org` < `L2 user` < `L3 workspace` < `L4 user@workspace`.
  A repo's convention outranks your general habit; your explicit
  per-workspace override outranks both. This is how git config,
  editorconfig and most layered settings behave.
- **A2: person beats context.**
  `L1 org` < `L3 workspace` < `L2 user` < `L4 user@workspace`.
  Your general preferences win everywhere unless the workspace is
  personal.

## 6. Writing

- `remember` takes an explicit `layer`: `user`, `workspace`,
  `user@workspace` or `org`. There is no silent default: a wrong guess
  either leaks a personal note to a team or buries a team rule in one
  person's layer.
- The workspace comes from the request or the header; asking for a
  workspace layer without one is an error. A workspace reference is always
  `org/name` or `~/name` (personal); a bare name is rejected. A personal
  workspace is created on first write, never by a read.
- A memory you can read but not change returns 403; one you can't read
  returns 404.
- **Promote** copies a memory up a layer (for example L4 → L3) when the
  caller may write there. The copy is the promoter's own memory and
  records the original's id (`promoted_from`, cleared if the original is
  deleted); it never shows the original's author to the readers of the
  target layer. Promoting into the source's own scope is refused.
- Any of a user's keys may edit or delete that user's L2/L4 memories.
  Shared layers follow the write column in §2.

## 7. Data model (sketch)

```
orgs(id, slug, name)
users(id, handle, name)
org_members(org_id, user_id, role)                 -- owner | admin | member
workspaces(id, org_id NULL, owner_user_id NULL, slug)   -- exactly one owner
workspace_members(workspace_id, user_id, role)     -- writer | reader (org workspaces)
scopes(id, kind, org_id, workspace_id, user_id)    -- unique per kind
api_keys(id, user_id NULL, org_id NULL, workspace_id NULL, name, key_hash, revoked_at)
memories(id, scope_id, author_user_id, author_key_id, key NULL,
         promoted_from NULL,                            -- the memory it was promoted from
         content, tags, metadata, created_at, updated_at, tsv)
  index (scope_id, id DESC), unique (scope_id, key) WHERE key IS NOT NULL
schema_migrations(version, checksum)               -- sha256 of each applied file
```

## 8. Operator access

The management UI (§ /admin) is for whoever runs the server. Isolation
says nobody reads a user's L2/L4, so:

### Decision B: what the operator UI can see — **B1 chosen**

- **B1 (recommended): structure and counts only for personal layers.**
  The operator manages orgs, users, workspaces, members and keys, reads
  and edits L1/L3 content, and sees only counts for L2/L4. This limits
  what the UI *shows*; it is not a guarantee against the operator, who can
  mint a key for any user and runs the database.

A user sees their own memories, personal layers included, at `/app`: they
sign in with a linked Google or GitHub account or one of their own API keys,
and get a session cookie (see `sign-in.md`). The page reads through the same `/v1`
handlers an agent calls (`me`, `list`, `get`, read-only), so it shows exactly
what that key can read and nothing an operator screen shows.
- **B2: full read with an audit log.** The operator can open any memory;
  every read of L2/L4 content is logged and visible to that user.

## 9. What changed from the first build

- `spaces` → organizations; `visibility` → layers; agents → API keys
  owned by a user or an org.
- HTTP and MCP gained `workspace`, `layer`, `key`, `include_shadowed`;
  results gained `layer`, `scope`, `precedence`.
- The admin UI's private/public charts became per-layer charts, and the
  graph colors memories by layer.
- Tests: an isolation matrix (each principal × each layer × read/write)
  over HTTP and MCP, plus shadowing and precedence-order tests.
