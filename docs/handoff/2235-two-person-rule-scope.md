# Handoff: scope of the two-person release rule (#2235)

## Result

- The owner decided on 2026-12-24: two people are needed only for `recovery-2` and recovery bridges.
- [#2235](https://github.com/Hikyo-Org/Hikyo/pull/2235) (draft) writes that into the stable signing ADR, the honest statement and the bridge ceremony runbook. It replaces #2184, which is closed.
- The [public notice](https://github.com/Hikyo-Org/Hikyo/issues/1422#issuecomment-8028634854) closes on 2027-01-07 10:00 UTC. Both earlier comments on #1422 point to it.

## Evidence

- Two independent same-provider reviews by `claude-opus-5-5` classified the amendment as weakening. Their findings are fixed. Review by another provider did not run, not CLEAN.

## Before the merge

1. The owner accepts the text of #2235. Record the time and the commit in the ADR banner, where it says that the acceptance is still open.
2. #2057 and #2156 are merged, in that order.
3. The notice has closed and every substantive objection on #1422 is answered.
4. Merge `dev` into the branch, mark it ready, and merge it once the required check is green.

A material change to the text restarts the 14 days.

## After the merge

- Bring #1559 in line: its title and text say "before 1.2".
- #2155 still has to solve the "never split" contradiction in `GOVERNANCE.md` and the OSS mechanics ADR. It now concerns only `recovery-2`.
