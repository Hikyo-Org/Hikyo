# Docs and landing page refresh after 1.2.0

Hikyo 1.2.0 was published on 2 January 2027. The landing page and about 35 docs
pages still described it, or features in it, as planned. This change corrects them.
It builds on [#2493](https://github.com/Hikyo-Org/Hikyo/pull/2493), which corrects
the desktop app texts.

## What changed

- **Landing page.** Automated secret rotation is marked as included and links to
  its guide. The footnote describes the released version. The other products were
  checked again on 2 January 2027; only the Phase recovery label changed.
- **Roadmap and docs home.** The capability table names what 1.2 added. Open
  qualifications each link to their own issue, because #79 is closed.
- **Installation and upgrades.** The homelab page installs the stable image
  instead of a nightly. Pages that told readers to wait for 1.2.0 no longer do.
- **Reference pages.** Commands, settings and browser surfaces that were missing
  are listed, and statements that the code contradicts are corrected.
- **CLI help.** `hikyo definitions scaffold` help says `every key secret + TODO`,
  which is what the command writes.
- **API description.** It names all three declared closed-enum growths, and says that
  Hikyo retries a refused credential drop. No operation or schema changed.

## Checked with the published 1.2.0 image

The homelab recipe was started from an empty instance on Docker Desktop, with
named volumes and other host ports. The server became ready, `admin create` worked,
the sign-in page was served through Caddy with a verified certificate, and the
server became ready again after a restart. Signing in with a second factor and the
CLI sign-in were not tried. The cloud recipe was not started.

The GitOps generator accepted the published 1.2.0 chart for Flux and Argo CD with
Helm 4.2.3. No controller installed it.

## Open points for the owner

1. `hikyo scim credential mint --indefinite` is always refused: nothing in
   production code sets the opt-in that the help mentions. Connect it or remove it.
2. `docs/site/src/content/docs/docs/mcp.mdx` still lists the named-client proof as required. #651 is open, so the
   text was left alone.
3. Root key rotation has no supported path without the Helm chart's
   `rollout.rootSources`, and no open issue tracks that.
4. The capability ledger has no entries for scheduled credential rotation, dynamic secrets, transit,
   private PKI, SSH certificates and incident containment.
5. The design prototypes under `docs/site/src/pages/prototype/` keep their wording
   from before 1.0.
6. For a run refused as `published_versions_changed`, the CLI and the browser say that
   a restore put an earlier value back. A value published by hand gives the same
   result. The docs now say so; the product text is unchanged
   (`internal/cli/credential_rotation.go`, `web/src/api/rotations.ts`).
