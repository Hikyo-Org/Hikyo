package releaseidentity

import (
	"strings"

	"github.com/Masterminds/semver/v3"
)

// IsUpdate reports whether an installation may move from installed to target: only
// forward in SemVer order, and from a nightly only to another nightly or to a release with a
// higher major, minor or patch. A nightly can hold migrations that a release with its own
// number lacks. This is eligibility, not migration authorization.
func IsUpdate(target, installed *semver.Version) bool {
	if IsNightly(installed) && !IsNightly(target) &&
		target.Major() == installed.Major() && target.Minor() == installed.Minor() && target.Patch() == installed.Patch() {
		return false
	}
	return target.GreaterThan(installed)
}

// IsNightly reports whether version names a nightly.
func IsNightly(version *semver.Version) bool {
	return strings.HasPrefix(version.Prerelease(), "nightly.")
}
