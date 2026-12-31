# Version tags after publication (#2212)

Owner decision of 2026-12-31 on [#2212](https://github.com/Hikyo-Org/Hikyo/issues/2212): the
image gets its public version number only when the release is published.

## Result

- `release-build` pushes the image and the chart by digest, and signs those digests. No
  version tag exists until publication. `helm push` always creates the version tag, so
  `scripts/release/oci push-chart` lets Helm push to a registry inside its own process and
  copies the result by digest.
- `release-oci-tags` starts when the release is published. It runs from the released tag,
  verifies the public release and adds the version tags. It never moves a tag.
- A failed `build-signed-draft` can be re-run for the same tag. It refuses to build while the
  tag already has a draft or a release, so it cannot replace a reviewed draft.
- `publish` waits until an anonymous client reads both tags.
- The check that refuses a version that the registry already has stays in the build.

## Decisions

- The tag job is a workflow and not part of the local `publish` command. The workflow token
  exists for one job and can only read the repository and write packages. A local step would
  need a lasting token with package write access on the maintainer's computer.
- The chart follows the image, because a chart tag that was pushed early loses the version in
  the same way.

## Remaining

- The first stable release that contains this change is the first real run against GHCR. The
  chain was tried with a local registry only. See
  [version tags](../release/online-signing.md#version-tags) for the way out when the workflow
  does not run.
- Digests of failed builds stay in the registry without a version. Nothing removes them.
