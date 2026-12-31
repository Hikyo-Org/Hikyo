# Web app, Playwright and TypeScript client

From 317 findings. For a diff that only touches `web/src`, start with 1, 2, 3 and 5.

## Questions

1. **UI text the server does not keep (23; #1551, #2132, #2278, #1549).** For every
   changed sentence in a dialog, notice or refusal, open the `internal/service`
   function it describes. Does it hold for instance grants, partial environments,
   paused objects and a retry after a lost response? Do shared confirmations still
   fit their new caller? Does any `hikyo ...` command parse?
2. **In-flight action (22; #827, #1521, #2309, #2286).** List every `await` between the
   click and the mutation. During each, is the button disabled by something other
   than `mutation.isPending`, are the fields locked, and is staleness rechecked just
   before `mutate`? Can `reset()` run while the mutation is pending? For each timer or
   queued callback, which events between scheduling and firing should cancel it, those
   handled by another cell or dialog included?
3. **Query state (19; #826, #1250, #2274, #2289).** For each `query.data ?? []`, what
   shows when it is pending, failed with no data, failed with old data, or disabled
   but cached? Which other query keys carry a value this mutation changes, `can_*`
   included? If the response is lost after commit, does the refresh still happen?
4. **Numbers and parsing (22; #843, #1549, #1143, #1224).** Try empty, 0, a value with
   a unit, above 2^53, and exactly the cap. Is there a helper already
   (`requestInteger`, `revisionNumber`, `normalizeValue`)? Does the Zod schema accept
   a combination the renderer throws on?
5. **Client gate differs from the server (18; #830, #828, #1594, #2365).** Do sibling
   buttons share one server-computed `can_*`? Can Save be enabled for a draft the
   server always refuses? Is a browse-only button marked `readOnlySafe`?
6. **Pointer, keyboard, focus (16; #1467, #1996, #798, #1455).** After the action, does
   the focused element still exist and is it enabled when `.focus()` runs? Trace
   mouse, touch, pen and keyboard, and Enter during IME composition. For each drag, swipe
   or hover, how does someone who can only click or tap get the same result? Does a status
   element stay mounted while empty?
7. **State outlives its scope (15; #2132, #1250, #827, #1594).** For each `useState` or
   `useRef` that belongs to an org, project, environment, token or remote: change
   only that param. Is the component keyed by it? For each link or button inside a result
   that is shown once, what is lost when it is followed? When the URL, a fragment and stored
   state disagree, does every reader pick the same winner? If the user leaves mid-request and
   returns, what does the new mount know?
8. **Secret lifetime (13; #1496, #1250, #883, #1467).** Did a file under `sources` in
   `sensitiveInventory.json` change? Then its hash and note must too. Is each copy of
   a token cleared on cancel and departure? For each call with an optional guard or
   signal, such as `isCurrent` on a clipboard write, does a sibling pass it, and what
   does leaving it out allow?
9. **Identity lost in a merge or label (13; #838, #1594, #804).** Are two items with
   the same name but a different project, kind or fault still distinct?
10. **Failure misclassified (12; #856, #1610, #2276).** Walk each formatter with a 4xx,
    5xx, `TransportError`, `NotAllowedError` and `ContinueInBrowserError`. "Nothing
    changed" only when that is certain.
11. **Layout (10; #1996, #1449, #1226).** Compute at 195x422, 844x380 and 320 wide.
    Touch rows use `--touch`. Measure before raising: two of these were disproved.
12. **Desktop and remote parity (6; #824, #825, #1458, #2355).** Does every new call on
    a workspace-reachable screen spread `useTransport()`, mutations included?
13. **Harness lifecycle (32; #2030, #1921, #1903, #1670).** For each temp dir, spawn or
    container, what runs if the next line throws? In `finally`, if the first `await`
    rejects, does the next cleanup run and the original error survive? Does each wait
    have a deadline?
14. **Test proves less than it says (29; #1458, #1919, #1921, #1513).** Name the
    one-line product mutation it should catch. When a story criterion moves to `auto`,
    does the spec assert every noun in it?
15. **Story journeys (22; #1869, #1919, #1903).** For each command in a changed `.md`,
    check required flags, ID versus name, and that an earlier step made each input.
    Are UI labels quoted exactly?
16. **Timing in tests (11; #827, #1903, #802).** Wait for the event, not for time.
17. **Shared setup and fixtures (15; #1921, #1869, #1521).** If this `beforeAll` fails,
    which unrelated criteria are lost? Would the real server accept the stub?

## Do not raise

- Version skew between the app and the server: the app is embedded in the binary.
- CSS overflow or widening without a measurement.
- An "unguarded" path that a disabled button or the server already blocks.
- Copy or scope the maintainer specified in the linked issue.
