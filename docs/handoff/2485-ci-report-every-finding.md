# CI reports every finding when one check fails

Ticket: [#2485](https://github.com/Hikyo-Org/Hikyo/issues/2485).

## Result

One failing check in the fast feedback lanes no longer hides what the others would report.

- `scripts/ci/fast-feedback.sh` runs every selected check of a lane, then names the failed ones and
  exits with the first failing status. The whitespace check is named too.
- `scripts/ci/static-invariants.sh` runs the suites that were built. It names a suite that was not
  built as not run, and fails.
- `.github/workflows/ci-feedback.yml` runs a deferred lint run also after fast feedback has failed.
- The lint driver (`internal/lint/vetdriver_test.go`) reports the findings beside a package that does
  not compile. It leaves the notices of the go command out of the error excerpt.

## Limits

- A missing or wrong tool version still stops a lane before its checks start.
- Two lanes under one deadline still stop together when one fails. CI runs one lane per job.
- An interrupt and the deadline still stop the run at once.
- CI takes the workflow and the feedback scripts from the merge of the pull request into its base.
  Once the base contains them, they apply at the next push to a pull request, not when an old run is
  repeated. The lint driver comes from the pull request head, which must contain the change itself.

## Verification

- A compile error in `internal/isolation` and a forbidden import in `internal/app` were both shown in
  one run, which failed. Before, only the compile error was shown.
- Regression tests: `scripts/ci/fast-feedback_test.sh`, `scripts/ci/fast-feedback-lanes_test.sh`,
  `scripts/ci/feedback_workflow_test.go`, `TestVetFailuresKeepTheOtherFindings` and
  `TestVetDriverReportsFindingsBesideACompileError`.
- The `internal/lint` and `scripts/ci` packages passed in full on macOS.
