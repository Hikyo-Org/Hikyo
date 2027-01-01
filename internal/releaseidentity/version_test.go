package releaseidentity

import (
	"testing"

	"github.com/Masterminds/semver/v3"
)

func TestIsUpdate(t *testing.T) {
	const oldStyle, newStyle, later = "1.1.0-nightly.20261208.144.gaaaaaaaa", "1.1.1-nightly.20270102.150.gaaaaaaaa", "1.1.1-nightly.20270103.151.gaaaaaaaa"
	for _, tc := range []struct {
		installed, target string
		want              bool
	}{
		{"1.1.0", "1.1.1", true}, {"1.1.1", "1.1.0", false}, {"1.1.1", "1.1.1", false},
		{"1.1.0", newStyle, true}, {"1.1.1", newStyle, false}, {"1.1.0", oldStyle, false},
		{oldStyle, "1.1.0", false}, {oldStyle, "1.1.1", true}, {oldStyle, newStyle, true},
		{newStyle, "1.1.0", false}, {newStyle, "1.1.1", false}, {newStyle, "1.1.1-rc.1", false},
		{newStyle, "1.1.2", true}, {newStyle, "1.2.1", true}, {newStyle, "2.1.1", true},
		{newStyle, later, true}, {later, newStyle, false}, {newStyle, oldStyle, false},
		// Only a "nightly." prerelease is a nightly.
		{"1.1.0-rc.1", "1.1.0", true}, {"1.1.0-nightlyish.1", "1.1.0", true}, {"1.1.0-rc.nightly.1", "1.1.0", true},
		{"1.1.0-rc.1+nightly.1", "1.1.0", true},
	} {
		installed, target := semver.MustParse(tc.installed), semver.MustParse(tc.target)
		if got := IsUpdate(target, installed); got != tc.want {
			t.Errorf("from %s to %s: %t, want %t", installed, target, got, tc.want)
		}
	}
}
