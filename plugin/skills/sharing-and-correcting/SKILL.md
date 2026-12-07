---
name: sharing-and-correcting
description: >-
  Share a personal ginkgo memory with the team, or fix one that is wrong or outdated. Use when the user wants a note
  shared with the workspace or organization, or when a recalled memory turns out to be stale, wrong or duplicated.
---

# Sharing and correcting ginkgo memories

## Share: promote

`promote_memory` copies a memory into another layer the caller may write, e.g. from `user@workspace` to `workspace`.
Promoting needs the target `layer`, and a `workspace` for the workspace layers.

- It copies; the original stays. If the original has a `key`, it is more specific than the shared copy and keeps
  overriding it for this user. After promoting, offer to `forget` the original, or to remove its key with
  `update_memory` and `key: ""`.
- A keyed promote replaces a memory with the same key that already exists in the target layer. Recall that key first
  and confirm with the user.
- Shared memories are read by every member. Reread the content before promoting: no secrets, nothing personal, and
  no wording that only makes sense to one person.

## Correct: update or forget

- Use `update_memory` when the memory is still about the right thing but its details have changed. Fields you leave
  out stay as they are. `tags` replaces all tags, and `key: ""` removes the key.
- Use `forget` only when the memory is false or no longer applies at all. Deleting can't be undone, so confirm first.
- For two memories that say the same thing, keep the clearer one, update it if needed, and forget the other.
- Change shared memories (`workspace`, `org`) only when the user asks, since other people rely on them. When the user
  only disagrees for themselves, add an override in their personal layer with the same `key` instead.

## Errors

- 404: the caller can't read that memory, or it doesn't exist. They look the same on purpose.
- 403: the caller can read it but not change it, e.g. it belongs to another user's layer, or the caller has the
  `reader` role. Suggest asking someone with write access, or a personal override.
