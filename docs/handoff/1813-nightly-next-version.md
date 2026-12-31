# Nightlies carry the next patch version (#1813)

Owner decision of 2026-12-31 on [#1813](https://github.com/Hikyo-Org/Hikyo/issues/1813): a
nightly gets the next version number. It replaces the choice of
[#727](https://github.com/Hikyo-Org/Hikyo/pull/727) and its
[handoff](nightly-stable-base-transition.md), which kept the number of the latest stable
release.

## Result

- After stable `1.1.0` the next nightly is `1.1.1-nightly.<date>.<run>.g<sha>`. Published
  nightlies keep their number, and a re-run of an old nightly run keeps its tag.
- Any SemVer tool sorts the nightly after the stable release that it follows, and after the
  last old-style nightly (`1.1.0-nightly...`).
- The locked rule in the [upgrade ADR](../adr/signed-upgrade-compatibility.md) is unchanged: a
  nightly only moves to a stable release with a higher number than its own. So
  `1.1.1-nightly...` moves to `1.1.2` or `1.2.0`, not to `1.1.1`. It can hold migrations that
  `1.1.1` lacks.
- `hikyo update check` names such a release and says what to do. The installer and the bridge
  verifier say the same when they refuse it.
- `releaseidentity.IsUpdate` replaces `CompareUpdateVersions`, which put every nightly above
  the stable release with its number. With the new numbers that is wrong: `1.1.1-nightly...`
  gets its number before `1.1.1` is published. `hikyo update`, the update status
  and the maintenance coordinator use this rule in both directions. The bridge verifier uses it
  only from nightly to stable: from stable to nightly it compares sequences, as before.
  `hikyo upgrade` on a server picks the newest signed nightly, so in that direction the recovery
  key decides, by signing a bridge or not.

## Limit

A version built before this change keeps the old order. On the nightly channel it can offer
`1.1.1-nightly...` instead of `1.1.1` until the next nightly is published.

## Not part of this change

The pause of the nightly channel, which is the other half of #1813.
