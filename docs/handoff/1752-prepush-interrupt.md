# Handoff: interrupted pre-push leaves the demo servers running (1752)

Date: 2026-12-22. Tickets: [#1752](https://github.com/Hikyo-Org/Hikyo/issues/1752), closed by [#1981](https://github.com/Hikyo-Org/Hikyo/pull/1981) without being fixed, with follow-ups [#2017](https://github.com/Hikyo-Org/Hikyo/pull/2017) and [#2022](https://github.com/Hikyo-Org/Hikyo/pull/2022).

## Result

Interrupting the Storybook stage of `.githooks/pre-push` now stops everything the suite started, including Playwright's web servers.

- Playwright 1.62.1 starts each `webServer` detached, in its own session, and has no SIGTERM teardown. Stopping the suite's process group therefore never reached the servers. `vite preview` does not exit when its stdin closes either, because the suite sets `CI=true`.
- Since #1981 the suite runs outside the terminal's process group, so Playwright no longer gets the SIGINT of a Ctrl-C and cannot clean up by itself. The hook has to do it.
- The hook lists the suite's descendants, freezing each one before reading its children, then sends TERM, and KILL to whatever is left.
- Case 21 of `scripts/git/pre-push_test.sh` keeps starting children in their own sessions, as Playwright does. It fails with the previous hook, and when the freeze or the tree walk is removed.

## Known limits

- An interrupted run can leave its replay build, about 3.4 MB, in the OS temp directory: `web/e2e/demo.config.ts` drops its SIGTERM handler before the tests start. Keeping that handler was tried and did not help in the one run made with it, probably because the hook's KILL follows as soon as the suite script exits.
- If the hook itself gets SIGKILL while it lists the processes, the suite stays frozen and has to be killed by hand.

## Next steps

None for #1752. The pull request records which checks and reviews ran, and on which commit.
