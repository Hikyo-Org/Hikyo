# Docs-only dev pushes run only the docs checks

Branch `hotfix/dev-docs-only-plan`, PR to `main`. Decision record:
[cut 6](../adr/ci-coverage-cuts.md). Behaviour:
[CI guide](../development/ci.md#docs-only-dev-pushes).

## What changed

- `scripts/ci/plan-merge-group.sh` also plans dev pushes. It compares with the last
  complete green `ci-dev` run and reuses the merge queue's docs rule.
- `ci.yml`: `changes` calls it on the first attempt only. `ci-required` checks a
  narrowed dev plan as the queue's docs mode, which demands that docs passed and every
  other planned job was skipped.
- `scripts/ci/source-proof`: `--mode dev --latest` passes over narrowed runs. Without
  this, `nightly-promote` fails whenever the newest green dev run is narrowed.
- Six documents that Go or web unit tests read joined the executable-docs list in
  `scripts/ci/classify-changed-paths.sh`, and a deleted or renamed document keeps the
  full plan. Both rules apply to the queue too.
- `report-dev-status.sh` says that its last green commit can be a docs-only run.

## Unchanged on purpose

- When the red issue closes: a run narrows only when the newest verdict before it is
  green, so a green narrowed run may close it.
- `ci-dev-race.yml`: race-only runs never reach the dev push branch of the planner step.

## Remaining

- The change is inactive on dev until the main-to-dev backmerge lands. That backmerge
  changes CI files, so its own run is full.
- After it lands, check the first docs-only merge: its `ci-dev` run shows four executed
  jobs, and the `changes` summary says `Mode: docs`.
- "CI: promotion reuses dev's proof of the same tree" edits the same classify step and
  rebases on this.
- `scan-xplat (macos-latest)` was cancelled without a runner in 5 of the 17 red runs of
  the replay and was their only failure. Cut 5 removed that leg from `ci-dev`; the replay
  was not repeated with it.
