# Nightly changelog by pull request handoff

Task branch: `dunky13/nightly-changelog-ci-report`.

Nightly release notes now list merged pull request titles instead of every
non-merge commit. The 2026-12-19 nightly went from 1,199 commit bullets (105 KB,
close to GitHub's 125 KB release body limit) to 91 pull request bullets. The
grouping by Conventional Commits type and the advisory SemVer line from
[the earlier handoff](./nightly-changelog-groups.md) are unchanged, now read from
pull request titles.

The nightly workflow pipes `gh pr list --state merged --json
number,title,headRefName,baseRefName,mergeCommit` into `scripts/release/nightly-changelog.sh`,
which lists every pull request whose merge commit is in the previous nightly's
range, newest first. GitHub's merge commit covers merge, squash and rebase merges,
stacked pull requests merged into another branch, and pull requests GitHub marked
merged because another one carried their head. The publish job gains
`pull-requests: read` for this. The script rejects input that is not exactly one
array of pull requests and fails on any `jq`, `git` or `awk` error; the step's
`set -o pipefail` makes a `gh` failure fail it too, instead of publishing partial
notes.

Promotions (`chore(release): promote dev ...`) and back-merges into `dev` (head
`main`, a `backmerge/` branch as `nightly-backmerge.sh` and the manual back-merge
use, or one of the two back-merge branches from before that rule) are skipped, because the pull requests they carry are listed on
their own. A hotfix to `main` or a dev feature whose branch only mentions a
back-merge, such as #1942, is listed.

Known limits:

- Breaking changes come from a `!` in the pull request title only. A breaking
  commit inside a pull request without `!` does not raise the section; the
  comparison link still shows it.
- Titles are the current pull request titles, so later edits, including by an
  external author, show up in the next nightly's notes.
- A stacked pull request whose base branch was rewritten after it merged has an
  unreachable merge commit and is not listed (#913, #955); the pull request that
  shipped its content is.
- Security advisory merges (`Merge commit from fork`) are not pull requests and
  are not listed.
- `--limit 100000` caps the pull requests read; the repository has about 1,130.

## Backfill

All 79 published nightly releases were rewritten on 2026-12-19 with the new
format through `gh release edit --notes-file`. Immutable releases still allow note
edits; tags, assets, prerelease flags and the latest release (`v1.1.0`) did not
change. Each release kept its original range, taken from its own compare link.
Text above the changes section, the hand-written `Previous nightly:` lines and the
OpenAEV lab blocks were preserved, no release lists a pull request twice, and
every published body was compared with the generated file afterwards. This
replaces the earlier note that published nightly notes stay as first written.

## Validation

- `scripts/release/nightly-changelog_test.sh` with the script under macOS `sh`
  and `dash`, plus a mutation check that each filter and failure path is covered.
- `scripts/ci/check-nightly-release_test.sh`, the `scripts/ci` Go tests that read
  `nightly.yml`, `actionlint` and `shellcheck`.
- Two independent Standards and Spec reviews. The second compared every published
  nightly with GitHub's merged pull requests; its findings (back-merge filter too
  broad, empty input accepted) were fixed and the affected releases re-edited.

Hosted CI and the first nightly published by the changed workflow are not yet
observed. Next step: after the next nightly, confirm its notes list pull requests.
