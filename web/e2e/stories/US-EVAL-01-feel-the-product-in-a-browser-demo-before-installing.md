---
id: US-EVAL-01
title: "Feel the product in a browser demo before installing"
persona: "evaluator"
priority: P2
status: draft
surfaces: [web]
targets: [dev]
criteria:
  - id: AC1
    text: "The demo loads without an account or server and works on desktop and on a 390 px phone viewport."
    mode: todo
  - id: AC2
    text: "As demo admin I can declare a key and set a value."
    mode: todo
  - id: AC3
    text: "Switching to a read-only role hides edit and publish actions rather than showing them and failing."
    mode: todo
  - id: AC4
    text: "A clear banner says the data is sample data and that nothing is sent unless the visitor opts in to session recording."
    mode: todo
  - id: AC5
    text: "The \"install\" call-to-action links to a released-binary path, not a source build."
    mode: known-gap
    issue: 1808
  - id: AC6
    text: "A newly declared key can be published."
    mode: known-gap
    issue: 1808
  - id: AC7
    text: "Key names are identifiable at a 390 px viewport."
    mode: known-gap
    issue: 1802
  - id: AC8
    text: "Reveal explains the real reauthentication step."
    mode: known-gap
    issue: 1808
---
As an evaluator comparing Hikyo with Infisical and Doppler, I want to click through a realistic demo with role switching in my browser so that I can judge the matrix, publishing and reveal model before I spend time installing anything.

## Assumptions users bring

- Doppler/Infisical let you sign up and click around in minutes; a demo shows the real UI, not screenshots.

## Journey

1. Open the landing page and click the demo link (web `/demo/` static build).
2. See a sample project matrix with several environments and set/absent cells.
3. Switch role (admin, developer, read-only) and see actions appear or disappear.
4. Stage a draft, open the publish sheet, publish.
5. Try to reveal a secret and see the reauthentication step explained.
6. Open the demo on a phone.
7. Follow a "try it for real" link to the install path.

## Hands-on result (2026-12-12)

- AC1: CONFUSING: the page loads without an account or server and does not scroll sideways at 390 px, but the key column collapses to type icons and shows no key names, so rows cannot be identified. The demo controls also take about a third of the screen.
- AC2: WORKS (declare); BROKEN on hikyo.app when publishing that key.
- AC3: WORKS.
- AC4: CONFUSING: the controls say `Sample data only. Changes reset on reload.` and offer opt-in session recording to PostHog, so the story's "nothing is sent anywhere" does not match the product. Only the wording needs an owner decision. The banner now reads `Sample data. Changes reset on reload. Nothing is sent unless you allow session recording.`
- AC5: MISSING: the demo UI has no install or "try it for real" link. The landing page links `Install Hikyo` to docs that open with a Go and checkout verification flow. (gap: #1808)
- AC6: BROKEN on the hosted demo: New key, Declare, then Publish drafts answers `Publish refused: The selected drafts have changed. Reload the pending changes.` On a dev build the publish succeeds, but production stays blocked because the demo seed carries a required-but-absent `AUTH_SECRET`. (gap: #1808)
- AC7: BROKEN at 390 px: the key column shows only type icons and no key names, so a visitor cannot tell which row is which. (gap: #1802)
- AC8: MISSING: Reveal on `DATABASE_URL` shows the value at once with `Disclosure recorded`; nothing explains that the real product requires reauthentication. (gap: #1808)
