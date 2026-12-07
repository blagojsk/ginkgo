---
name: seeding-a-workspace
description: >-
  Onboard a repository into ginkgo by proposing a first set of shared workspace memories. Use when the user asks to
  set up, seed, bootstrap or onboard ginkgo memory for a project.
---

# Seeding a ginkgo workspace

1. **Resolve the workspace** as in the `using-memory` skill. Seeding writes the shared `workspace` layer, so it has to
   be an org workspace (`org/name`) where the user has the `writer` role. In a personal `~/name` workspace, seed
   `user@workspace` instead.
2. **See what's already there.** `recall` with no query and `limit: 100`, plus a few topic queries, so you don't write
   duplicates.
3. **Read the project's own sources:** README, `CLAUDE.md` or `AGENTS.md`, contributing guides, build and CI files,
   linters and formatters, and the deploy scripts.
4. **Propose 10–20 memories**, each a single self-contained fact a newcomer or agent would otherwise get wrong:
   - build, test and lint commands
   - code style that the tooling doesn't enforce
   - branch and review rules
   - how to deploy and what not to touch
   - names of the key services and where they live
   Skip anything that's obvious from the code. Give lasting settings a `key` (see the `remembering` skill) and add a
   few tags.
5. **Show the list and wait for approval.** The user may edit, drop or re-layer items. Nothing is written before they
   approve.
6. **Write the approved ones** with `remember`, `layer: workspace` and the workspace. Then report what was written,
   with ids.
7. **Offer to add** `ginkgo workspace: <ref>` to the project's `AGENTS.md` or `CLAUDE.md`, so later sessions find the
   workspace.

Never seed secrets, credentials, internal hostnames the user hasn't approved, or anything about specific people.
