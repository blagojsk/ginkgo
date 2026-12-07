---
name: sharing-and-correcting
description: >-
  Share a personal ginkgo memory with the team, or fix one that is wrong or outdated. Use when the user wants a note
  shared with the workspace or organization, or when a recalled memory turns out to be stale, wrong or duplicated.
---

# Sharing and correcting ginkgo memories

## Share: promote

`promote_memory` copies a memory into another layer the caller may write, e.g. from `user@workspace` to `workspace`.
It takes the memory `id` and the target `layer`, plus `workspace` for the workspace layers and `org` for `org` outside
an org workspace.

- The copy is yours: you become its author, and `promoted_from` gives the original's id. Promoting into the layer
  and workspace the memory is already in is refused (`same_scope`).
- It copies; the original stays. If both are keyed, the higher layer wins for this user. A `user@workspace` original
  keeps overriding a `workspace` copy, so offer to `forget` it, or to remove its key with `update_memory` and
  `key: ""`. A `user` original is overridden by its `workspace` copy.
- A keyed promote replaces a memory with the same key in the target scope. First `recall` with that `key` and
  `layers: [<target layer>]`: without the filter, the higher original hides it. If one exists, show it and confirm.
- Every member reads a shared memory. Reread the content before promoting: no secrets, nothing personal, and no
  wording that only makes sense to one person. Confirm with the user before promoting.

## Correct: update or forget

- Use `update_memory` when the memory is still about the right thing but its details have changed. Fields you leave
  out stay as they are. `tags` replaces all tags, and `key: ""` removes the key.
- Use `forget` only when the memory is false or no longer applies at all. Deleting can't be undone, so confirm first.
- For two memories that say the same thing, keep the clearer one, update it if needed, and forget the other.
- Change shared memories (`workspace`, `org`) only when the user asks, since other people rely on them. When the user
  only disagrees for themselves, add an override in their personal layer with the same `key` instead.

## Errors

A failed tool call returns the server's error as text: on current servers the JSON
`{"error": {"code", "message", "details"}}`, on older ones the message alone. The messages are the same on both:

- code `not_found`, "memory not found": the caller can't read it, or it doesn't exist; the server doesn't say which.
  Another user's personal memories always look like this.
- code `forbidden`, "you can read this memory but not change it": e.g. the caller has the `reader` role in the
  workspace, isn't an owner or admin of the org, or is a pinned org key and the memory is in the org layer. Suggest
  asking someone with write access, or a personal override.
