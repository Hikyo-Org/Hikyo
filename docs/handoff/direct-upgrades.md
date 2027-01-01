# Direct upgrades between nightlies and stable releases

Ticket: [#638](https://github.com/Hikyo-Org/Hikyo/issues/638). Decision: the direct upgrades
amendment in [signed upgrade compatibility](../adr/signed-upgrade-compatibility.md). It is in
force only when the owner merges the pull request that adds it.

## Result

An older installation can go to a new release in one step, also when the release does not name it.
All of these must be true:

- Both releases are authenticated, and the new one has a higher sequence, at least 1751.
- The step goes to a nightly, or from a nightly to a stable release with a higher major, minor or
  patch. From stable to stable, only an edge that the release declares counts.
- The migrations of the new release start with exactly those of the installed release.
- The installed release is not older than the oldest source that the new release declares (the
  floor). If it is, the upgrade first goes to a release with the older floor.

| From | To | Result |
| --- | --- | --- |
| `1.0.0` or `1.1.0` | `1.2.0` | Works (declared edge, as before) |
| `1.0.0` or `1.1.0` | A new nightly | Works |
| `1.0.0-nightly` or `1.1.0-nightly` | `1.2.0` | Works |
| Any nightly | A newer nightly | Works, also across the signing policy change of 2026-12-11 |
| A nightly | The stable release with the same number | Refused, as decided in #1813 |
| `1.0.0` or `1.0.0-nightly` | `1.1.0` | Cannot work: `1.1.0` is published and does not name them |
| Any | A nightly up to run 175 | Only the edges that it names: it is published |

"New" and "`1.2.0`" mean a release that is built with this change. Nightlies and stable releases
are built from `main`. A stable release cut from `main` without this change gets sequence 3, and no
nightly can ever go to it.

## How it works

- `internal/upgradecompat/span.go` adds the edges, from the installed release only. The target's
  signed migrations must start with those of the installed release. The installed release must
  include the oldest source that the target declares (`legacy/v1` today).
- `internal/app/automatic_release.go` adds the installed release to the evidence when no route
  exists without it. `sudo hikyo upgrade --target` accepts stable versions. It asks before it
  changes a stable installation to a nightly.
- `scripts/release/stable` puts stable releases on the sequence line of the nightlies: one more
  than the highest of the last stable sequence and ten times the highest nightly run in the history
  of the commit. `FirstSpanSequence` (1751) starts that line.

The program of the target release plans the route. So the fix in a new release also helps
installations that run an old release.

## To raise the floor later

Replace the `legacy/v1` entry in `release/compatibility/sources.json`. Older installations then go
over the last release with the old floor. Keep that release published and name it in the release
notes. The amendment lists the duties.

## Evidence

Checked on 2027-01-01, on macOS with SQLite and PostgreSQL 18:

- The migrations of all 88 published releases are an exact start of the current ones. Each has a
  direct route to a new nightly and to a new stable release, on both engines: 352 routes.
- Programs built from the tags of nightly 27, `1.0.0`, `1.1.0`, nightly 144 and nightly 175 each
  created a database with a secret. New nightly and stable candidates upgraded it, with backup and
  restore drill, and then read the secret: 20 of 20 passed. These tests used test signing keys. The
  harness is not in the repository.
- `TestPackagedNightlyReleaseUpgrade` proves one undeclared edge between two signing policies. The
  nightly workflow runs its published mode against the previous nightly.

Not checked: `sudo hikyo upgrade` on a real Linux server with the new question, and an upgrade to a
published release, because none has this change yet.

## Possible follow-up

The nightly workflow could also prove the upgrade from the newest stable release and from an old
nightly. It needs their signed files and a test bundle for each.
