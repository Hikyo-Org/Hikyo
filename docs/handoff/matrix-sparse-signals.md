# Handoff: one cell save sends one cell's data

Date: 2026-12-23. One of three changes that reduce data over the wire, with [compressed metadata responses](api-response-compression.md) and [conditional catalogue reads](conditional-catalogue-reads.md).

## Result

Saving a matrix cell re-downloaded the environment's whole key set: every signals cell, twice, and every value.

- `getEnvironmentSignals` takes an opt-in `sparse=true` (API revision 23). It leaves out cells with no pending draft and no change in the latest revision. `revision` is always present. Without the parameter the answer is unchanged.
- The matrix asks for the sparse form. A key with no cell has no signal.
- `hikyo values pending` asks for it for the default table only. `--all` and `-o json` read every cell.
- A staged set, first value or clear no longer refetches the values list. Signals still refetch it when the revision advanced, and a save still retries a values read that had failed.

An older server ignores the parameter and answers every cell. Both clients accept that.

## Why the values refetch was not needed

Staging writes the draft, its audit event and scan rows, never a published value. The conformance scenario `staging_moves_neither_values_nor_revision` compares the whole values list before and after each kind of draft. A new key's row arrives with the key's own creation, which advances the revision in every environment; the same scenario pins that.

## Measured

Response bodies in a real browser against the built binary: 200 keys, two environments, SQLite, before signals were compressed.

| Save | Before | After |
| --- | --- | --- |
| Latest revision changed one key | 116,351 B | 2,003 B |
| Same, with one draft already pending | 117,327 B | 3,257 B |
| Latest revision changed every key, as after an import | 125,921 B | 65,404 B |

The visible cells had the same accessible names on both builds after every step.

The server also gzips a signals body of 1 KB or more. The usual sparse body is smaller and stays plain; the large one after an import is compressed.

## Known limits

- Signals and drafts are each read twice per save: once for the save and once for the tab's own `pending.staged` event. One read of each would be about 1.1 KB. The event carries no version id, so the tab cannot tell its own save from the same user staging that key in another tab. Skipping one safely needs an additive, own-drafts-only field on that event.
- After a publish that changed every key, every cell carries a signal, so a save sends every signal, compressed, until the next publish.
- Restoring a revision also only stages drafts and still refetches values. It is rare, so it was left alone.
