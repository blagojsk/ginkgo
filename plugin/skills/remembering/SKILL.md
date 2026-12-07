---
name: remembering
description: >-
  Store a fact in ginkgo long-term memory in the right layer. Use when the user asks to remember something ("remember",
  "note that", "from now on"), or states a lasting preference, decision or lesson that is worth offering to save.
---

# Remembering with ginkgo

`remember` always takes an explicit `layer`, and the server has no default. Don't pick one silently: propose the layer
from the table below, and write once the user agrees. When the user has already named the layer, or it's their own
personal preference stated as "remember", go ahead and say which layer you used.

## Pick the layer

| What it is | Layer | Who can write it |
|---|---|---|
| The user's own habit or preference, in every project | `user` | the user (not org keys) |
| The user's own note about this project | `user@workspace` | the user; the only layer in a `~/name` workspace |
| A fact the whole project team should share | `workspace` | members with the `writer` role, and org keys pinned to it |
| A rule for the whole organization | `org` | org owners and admins, and org keys not pinned to a workspace |

If `whoami` is available, offer only layers in its `writable_layers`. For `org` outside an org workspace, offer the
slugs in its `writable_orgs`.

If the user hesitates between a personal and a shared layer, suggest the personal one: it can be promoted later, and
every member reads a shared memory. Always confirm before writing `workspace` or `org`.

`workspace` and `user@workspace` need a workspace (see the `using-memory` skill). For `org` outside an org workspace,
for example from a `~/name` workspace or when the user belongs to several orgs, pass the chosen slug from
`writable_orgs` as `org`.

## Write a good memory

- One self-contained fact per memory, readable with no context: "This repo uses tabs for Go and 2 spaces for YAML",
  not "use tabs".
- Use the words someone will search for; recall is lexical.
- Add a few short lowercase `tags`, e.g. `style`, `deploy`, `testing`. Recall matches words in tags and keys too.
- Never store secrets, API keys, tokens, passwords or personal data about anyone. ginkgo doesn't filter them out, and
  shared layers are read by every member.

## Keys and precedence

- Give a `key` to settings that a more specific layer may override: dotted lowercase `area.topic`, e.g.
  `code-style.indent`, `deploy.branch`, `review.required-approvals`.
- The same key in a more specific layer overrides less specific ones. The user's `user@workspace` note can override
  the team's `workspace` value, and that can override the `org` default.
- A keyed write **replaces** any memory with that key in the same scope, including its content, tags, metadata and
  author. A scope is one layer of one workspace for `workspace` and `user@workspace`, but the whole of `user` (all
  workspaces) and the whole of an `org`.
- Before a keyed write, `recall` with `key` and `layers: [<target layer>]`, so that a higher layer can't hide the
  memory you'd replace. If one exists, show it and confirm with the user. Current servers also return `"replaced":
  true` when a keyed write replaced a memory; tell the user when that happens.

## Errors

A failed tool call returns the server's error as text: on current servers the JSON
`{"error": {"code", "message", "details"}}`, on older ones the message alone. Go by `code` (and `details.reason`)
where present; the messages are the same on both:

- "read-only member of …", "only org owners and admins can write the org layer", "org keys have no personal layer":
  the caller can't write that layer. Suggest a personal layer instead.
- "layer workspace needs a workspace", "layer user@workspace needs a workspace": resolve the workspace first.
- "personal workspaces have no shared layer; use user@workspace": in a `~/name` workspace, use `user@workspace`.
- "layer org needs an org workspace context or an org you belong to": pass `org`.
