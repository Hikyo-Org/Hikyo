package releaseidentity

import (
	"strings"

	"github.com/Masterminds/semver/v3"
)

// CompareUpdateVersions orders a nightly after the stable release and the other
// prereleases with its own major, minor and patch. Nightlies up to 2026 carry the version
// of the stable release before them, newer ones the next patch version. Both may contain
// migrations that a stable release with that number lacks. All other comparisons
// retain SemVer ordering. This is eligibility, not migration authorization.
func CompareUpdateVersions(a, b *semver.Version) int {
	if a.Major() == b.Major() && a.Minor() == b.Minor() && a.Patch() == b.Patch() {
		aNightly := strings.HasPrefix(a.Prerelease(), "nightly.")
		bNightly := strings.HasPrefix(b.Prerelease(), "nightly.")
		if aNightly && !bNightly {
			return 1
		}
		if !aNightly && bNightly {
			return -1
		}
	}
	return a.Compare(b)
}
