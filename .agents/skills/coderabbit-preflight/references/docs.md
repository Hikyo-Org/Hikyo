# Docs, ADRs, specs and OpenAPI

From 524 findings. The first class alone is a quarter of them.

## Questions

1. **Absolute claim that omits a condition (137; #1865, #1610, #1538, #1994).** For each
   sentence with *every, always, never, only, any, all, cannot, until, nothing*, open
   the implementing function and list its early returns, guards and error branches.
   Each must be excluded by the sentence or named in it. Check empty input, offline
   mode, managed configuration versus environment variable, truncation at a cap (per
   page, environment or project?), and rows created before the upgrade. For workflows, check `if:`, `on:` and repository
   variables.
2. **Procedure does not work as written (70, 17 Major; #1561, #2132, #2027, #811).** Run
   each block mentally from a clean shell. Are required flags shown, does the default
   output hold the field the text refers to, is each variable set before it is used, does
   each file exist from an earlier step, and what does running it twice do? Does the grant allow it (`read` does not deliver a `secret` key)? Does a
   step-up assume TOTP when the reader may only have a passkey?
3. **Contradicts the code (40; #2073, #825, #1999, #1294).** For each named actor, order,
   precedence, default or trigger, find the line that decides it. If the text says an
   error reaches the user, trace it through `internal/server/errors.go`.
4. **Runbook gap (40, 13 Major; #1510, #1664, #1501, #2073).** After each step that edits
   config, keys or trust: is a restart needed and stated? For each step: "this fails
   now, what state remains", and is a retry safe?
5. **Two documents disagree (39; #2070, #1771, #1651, #2153).** Search `docs/`,
   `GLOSSARY.md`, `api/openapi.yaml` and `DESIGN.md` for the rule ID or a distinctive
   noun. Did a summary drop an exception? When you find one false sentence, search
   for its other copies: the spec, the runbook and the site page often share it.
6. **OpenAPI differs from the server (32; #1610, #1994, #1594, #849).** List the errors
   each changed operation returns, mapped through `internal/server/errors.go`. Is each
   status declared, and none unreachable? For each changed field description, list
   every condition the service applies to it (confirmed or pending, policy set,
   assurance met): each belongs in the text. Can a list grow past `maxItems`? If two
   operations share a schema, is each field's optionality right for both?
7. **Spec leaves a hole (27, 15 Major; #1202, #1546, #1651, #2160).** Can an
   implementation that follows every decision pass each gate? Test the empty list,
   delete and recreate, and removal of the last holder.
8. **Stale statement (23; #969, #823, #1190, #1747).** Search the file for *pending, not
   yet, will be, remains, has not run, next step* and for the old number.
9. **Evidence overstated (20; #1622, #1300, #824).** Does the named test exist at this
   head and would it fail if the claim were false? Did a bulk rename touch a record
   of a past run?
10. **Not in this tree yet (13; #1461, #1538, #2066).** Does each named script, job or
    commit exist at the head? If it lands elsewhere, say where.
11. **Prerequisite or side effect missing (13; #2271, #1433, #1848).** Proxies: strip
    `X-Forwarded-For`, verify the backend certificate. Provider features: name the plan
    tier, and the permission a reader needs, with the route for one who lacks it. Open the
    files a procedure installs: is each port, subnet, user and volume
    they take stated? When the page changes a setting, what else reads that setting? For
    each option of another product mapped to ours, what does ours refuse or widen?
12. **Wrong number or private detail (15; #1610, #1750, #2039, #924).** Recompute from
    the source. Units too. Does the text name a real person, account or host where a
    role would do?
13. **Register out of step (11; #826, #829, #1610).** `mvp-boundary.md`,
    `docs/status/ledger.json` and the generated table.
14. **Contract compatibility (8, 7 Major; #848, #822, #829).** Does a closed response
    `enum` grow? Is there a `default` on an optional update field, which the generated
    client then sends?
15. **Locked ADR amended (3; #2402, #2404, #2416).** `GOVERNANCE.md` requires the
    reopened ticket, the cross-model review and a record in the ADR. A banner that
    says a step did not happen is a finding, not an excuse: the ticket has to be
    reopened, and an owner waiver recorded in the banner, as #2402 did.

## Do not raise

- Additive response fields: `/api/v1` clients must ignore unknown ones.
- A locked ADR's table not updated: those are amended by banner.
- Residual risks and open items the document lists as accepted.
- Text a back-merge carries unchanged, or an old sentence in a file touched only for
  spelling (list it under Not fixed here).
- A bypass claimed without tracing the code.
