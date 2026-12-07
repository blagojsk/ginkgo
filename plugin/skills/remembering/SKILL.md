---
name: remembering
description: >-
  Store a fact in ginkgo long-term memory in the right layer. Use when the user states a lasting preference, makes a
  decision, settles a convention, learns a lesson the hard way, or says "remember", "note that" or "from now on".
---

# Remembering with ginkgo

`remember` always takes an explicit `layer`; the server has no default, and neither should you. If the right layer
isn't clear from the table below, ask the user.

## Pick the layer

| What it is | Layer | Who can write it |
|---|---|---|
| The user's own habit or preference, in every project | `user` | the user (not org keys) |
| The user's own note about this project | `user@workspace` | the user; the only layer in a `~/name` workspace |
| A fact the whole project team should share | `workspace` | workspace members with the `writer` role |
| A rule for the whole organization | `org` | org owners and admins, and org keys not pinned to a workspace |

When unsure between a personal and a shared layer, choose the personal one: it can be promoted later, and a shared
memory is read by everyone. `workspace` and `user@workspace` need a workspace (see the `using-memory` skill).

## Write a good memory

- One self-contained fact per memory, readable with no context: "This repo uses tabs for Go and 2 spaces for YAML",
  not "use tabs".
- Use the words someone will search for; recall is lexical.
- Add a few short lowercase `tags`, e.g. `style`, `deploy`, `testing`.
- Never store secrets, API keys, tokens, passwords or personal data about anyone. ginkgo doesn't filter them out, and
  shared layers are read by every member.

## Keys and precedence

- Give a `key` to settings that a more specific layer may override: dotted lowercase `area.topic`, e.g.
  `code-style.indent`, `deploy.branch`, `review.required-approvals`.
- The same key in a more specific layer overrides less specific ones. The user's `user@workspace` note can override
  the team's `workspace` value, and that can override the `org` default.
- Remembering a key that already exists in the same layer and workspace **replaces** that memory. Before a keyed
  write, `recall` with that `key` and `include_shadowed: true`. If a memory would be replaced, show it and confirm
  with the user.

## Errors

- 403: the caller can't write that layer, e.g. a reader in the workspace or a non-admin in `org`. Suggest a personal
  layer instead.
- "needs a workspace": resolve the workspace first.
- "personal workspaces have no shared layer": in a `~/name` workspace, use `user@workspace`.
