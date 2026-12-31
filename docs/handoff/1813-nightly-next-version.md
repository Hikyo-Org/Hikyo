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

## Not part of this change

The pause of the nightly channel, which is the other half of #1813.
