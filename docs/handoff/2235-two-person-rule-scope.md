# Handoff: scope of the two-person release rule (#2235)

## Result

- The owner decided on 2026-12-24: two people are needed only for `recovery-2` and recovery bridges.
- [#2235](https://github.com/Hikyo-Org/Hikyo/pull/2235) writes that into the stable signing ADR, the honest statement and the bridge ceremony runbook. It replaces #2184, which is closed.
- The [public notice](https://github.com/Hikyo-Org/Hikyo/issues/1422#issuecomment-8028634854) was to close on 2027-01-07 10:00 UTC. The owner ended it early. Both earlier comments on #1422 point to it.

## Evidence

- Two independent same-provider reviews by `claude-opus-5-5` classified the amendment as weakening. Their findings are fixed. Review by another provider did not run, not CLEAN.

## How it merged

The owner had accepted the text on 2026-12-24 and waived the rest of the notice on 2027-01-01, so that 1.2.0 can be tagged. It merged after #2156 and without #2057. The ADR banner has the record.

## After the merge

- Bring #1559 in line: its title and text say "before 1.2".
- #2155 still has to solve the "never split" contradiction in `GOVERNANCE.md` and the OSS mechanics ADR. It now concerns only `recovery-2`.
