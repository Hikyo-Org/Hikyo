# Handoff: remove Graphify

## Decision

Graphify is removed from the repository. Use `rg` and focused source reads.

A comparison on another repository ran the same two read-only code questions
three times with a fresh graph and three times without one. With the graph, agents
used about 6% more input tokens and cost about 11% more. It is a small sample,
and it was not run on Hikyo, but it gives no reason to keep the setup.

## What changed

- Removed `.claude/settings.json`, which held only the Graphify hooks, and
  `.opencode/plugins/graphify.js`.
- Removed the seed tool `scripts/dev/graphify_worktree.py` with its tests, and
  `graphify-out/README.md`.
- Removed the `AGENTS.md` section and the `.gitattributes` entries.
- `.gitignore` still ignores `graphify-out/`, so graphs left in existing checkouts
  stay untracked.

## Cleanup in existing checkouts

Delete `graphify-out/` and, if present, `web/graphify-out/` in each checkout. On a
branch from before this change, `graphify-out/README.md` is still tracked, so keep
that file there.

Also delete `hikyo-graphify/` under the common Git directory. It holds the
installed `bootstrap.py`, so first remove any T3 Code project script that calls it
when a worktree is created (see the [seeding handoff](graphify-worktree-seeding.md)).
