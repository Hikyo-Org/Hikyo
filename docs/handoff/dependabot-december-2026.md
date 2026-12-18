# Handoff: December 2026 Dependabot npm alerts

## Scope

One change closes the 22 open npm Dependabot alerts (#197 to #229) across
`web`, `docs/site`, `clients/ts`, `scripts/mcp-conformance` and
`scripts/acceptance/mcp-fixture/clients`. It also pins sibling copies in the same
advisory ranges that Dependabot had auto-dismissed as development-only:

| Package | Advisories | Lockfiles | Resolved |
|---|---|---|---|
| vite | GHSA-p4f5-76q4-ffq7 | web, mcp-conformance, mcp-fixture | 8.2.6, 8.3.8, 8.4.4 |
| cross-spawn | GHSA-ghv9-86vm-4v8m, GHSA-m6qr-m48x-3xhh, GHSA-w3gc-668g-rf8f | clients/ts, mcp-conformance, mcp-fixture | 7.1.2 |
| ws | GHSA-37g9-w4hg-h9qr | web, mcp-conformance, mcp-fixture | 8.23.3 |
| dompurify | GHSA-qm7q-q8h9-jg8q, GHSA-hrxw-jjj6-2g2j | web | 3.5.1 |
| css-what | GHSA-2xp8-p559-r942, GHSA-4x64-245j-54h4, GHSA-9j36-46c5-8qff | docs/site | 8.1.0 |
| semver | GHSA-rfgr-cjwv-66j6 | web, docs/site, clients/ts | 6.3.2, 7.8.6 |
| terser | GHSA-6jpm-p5cq-9q44 | docs/site | 5.51.4 |

## Decisions

- `web` pins vite 8.2.6, because 8.2.5, the advisory's first patched version,
  was never published to npm.
- pnpm 12.21.0 neither moves transitive dependencies with `pnpm update --depth
  Infinity` nor keeps a newer version after a temporary override is removed.
  Each pnpm workspace therefore carries scoped `overrides` with the advisory, the
  fixed version and a removal condition, as the existing entries do.
- css-what crosses a major version: 8.x only drops its CommonJS build, has the
  same API, and Node 26 loads it through `require(esm)`. css-select 7 already
  depends on css-what 8, so drop the override once svgo moves to css-select 7.
- The npm fixture has no overrides. `npm update` resolved patched versions
  within the Inspector's ranges, which moved vite to 8.4.4.

## Verification

- `pnpm install --frozen-lockfile` and `pnpm peers check` passed in all four pnpm
  workspaces, and `npm ci --dry-run` passed for the fixture.
- `web`: typecheck, 2702 unit tests and the production build passed.
- `docs/site`: the build passed. svgo exercises css-what, and workbox-build
  exercises semver 6.
- `clients/ts`: 67 tests passed.
- `scripts/ci/check-mcp-conformance.sh` passed against the baseline with the
  updated Inspector dependency tree.

## Next steps

- After merge, confirm that GitHub closes the 22 alerts.
- Drop each override once its parent requires the patched version.
