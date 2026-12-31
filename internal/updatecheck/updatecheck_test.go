package updatecheck

import (
	"strings"
	"testing"
	"time"
)

func TestSelectSeparatesStableAndNightlyChannels(t *testing.T) {
	releases := []Release{
		{Version: "1.0.1", URL: "https://github.com/Hikyo-Org/hikyo/releases/tag/v1.0.1"},
		{Version: "1.1.0-nightly.20260824.41.gaaaaaaaa", URL: "https://github.com/Hikyo-Org/hikyo/releases/tag/v1.1.0-nightly.20260824.41.gaaaaaaaa", Prerelease: true},
		{Version: "1.1.0-nightly.20260824.42.gbbbbbbbb", URL: "https://github.com/Hikyo-Org/hikyo/releases/tag/v1.1.0-nightly.20260824.42.gbbbbbbbb", Prerelease: true},
	}

	stable, err := Select("1.0.0", ChannelStable, releases)
	if err != nil {
		t.Fatal(err)
	}
	if !stable.Available || stable.LatestVersion != "1.0.1" || stable.Prerelease {
		t.Fatalf("stable status = %+v, want stable 1.0.1", stable)
	}

	nightly, err := Select("1.0.0", ChannelNightly, releases)
	if err != nil {
		t.Fatal(err)
	}
	if !nightly.Available || nightly.LatestVersion != "1.1.0-nightly.20260824.42.gbbbbbbbb" || !nightly.Prerelease {
		t.Fatalf("nightly status = %+v, want newest nightly", nightly)
	}
}

func TestSelectNightlyChannelRefusesStableWithTheNightlyNumber(t *testing.T) {
	releases := []Release{
		{Version: "1.1.0"},
		{Version: "1.1.0-nightly.20260824.42.gbbbbbbbb", Prerelease: true},
	}

	status, err := Select("1.1.0-nightly.20260824.42.gbbbbbbbb", ChannelNightly, releases)
	if err != nil {
		t.Fatal(err)
	}
	if status.Available || status.LatestVersion != "1.1.0" || !status.HeldBack() {
		t.Fatalf("nightly status = %+v, want stable 1.1.0 held back", status)
	}
}

func TestSelectStableMustExceedNightlyBase(t *testing.T) {
	for _, channel := range []Channel{ChannelStable, ChannelNightly} {
		for _, tc := range []struct {
			version   string
			available bool
		}{
			{"1.0.9", false}, {"1.1.0", false}, {"1.1.0+rebuilt", false},
			{"1.1.1", true}, {"1.2.0", true}, {"2.0.0", true},
		} {
			t.Run(string(channel)+"/"+tc.version, func(t *testing.T) {
				status, err := Select("1.1.0-nightly.20260911.1.gaaaaaaaa", channel, []Release{{Version: tc.version}})
				if err != nil || status.Available != tc.available {
					t.Fatalf("Select = %+v, %v; want available=%v", status, err, tc.available)
				}
			})
		}
	}
}

// An old-style nightly carries the number of the stable release before it, a new-style one
// the next patch version. Every step forward is offered and no step back, on both channels.
func TestSelectAcrossTheNightlyNumberingChange(t *testing.T) {
	const oldStyle, newStyle, later = "1.1.0-nightly.20261208.144.gaaaaaaaa", "1.1.1-nightly.20270102.150.gbbbbbbbb", "1.1.2-nightly.20270203.180.gcccccccc"
	const oldLater, newLater = "1.1.0-nightly.20261209.145.gdddddddd", "1.1.1-nightly.20270103.151.geeeeeeee"
	for _, tc := range []struct {
		installed string
		channel   Channel
		published []string
		latest    string
		available bool
		heldBack  bool
	}{
		{oldStyle, ChannelNightly, []string{"1.1.0", oldStyle, oldLater}, oldLater, true, false},
		{oldStyle, ChannelNightly, []string{"1.1.0", oldStyle, newStyle}, newStyle, true, false},
		{newStyle, ChannelNightly, []string{newStyle, oldStyle, "1.1.0"}, newStyle, false, false},
		{newStyle, ChannelNightly, []string{oldStyle}, oldStyle, false, false},
		{newStyle, ChannelNightly, []string{newStyle, newLater, "1.1.1"}, newLater, true, false},
		{newStyle, ChannelNightly, []string{newStyle, "1.1.1"}, "1.1.1", false, true},
		{newStyle, ChannelNightly, []string{newStyle, "1.1.1", later}, later, true, false},
		{newStyle, ChannelNightly, []string{newStyle, "1.2.0"}, "1.2.0", true, false},
		{"1.1.0", ChannelNightly, []string{"1.1.0", oldStyle, newStyle}, newStyle, true, false},
		{"1.1.0", ChannelNightly, []string{"1.1.0", newStyle, "1.1.1"}, "1.1.1", true, false},
		{"1.1.1", ChannelNightly, []string{newStyle, "1.1.1"}, "1.1.1", false, false},
		{"1.1.1", ChannelNightly, []string{"1.1.1", newStyle, later}, later, true, false},
		{oldStyle, ChannelStable, []string{newStyle, "1.1.0"}, "1.1.0", false, true},
		{oldStyle, ChannelStable, []string{"1.1.0", "1.1.1"}, "1.1.1", true, false},
		{newStyle, ChannelStable, []string{"1.1.0"}, "1.1.0", false, true},
		{newStyle, ChannelStable, []string{"1.1.0", "1.1.1"}, "1.1.1", false, true},
		{newStyle, ChannelStable, []string{"1.1.1", "1.1.2"}, "1.1.2", true, false},
		{newStyle, ChannelStable, []string{"1.1.1", "1.2.0"}, "1.2.0", true, false},
		{newStyle, ChannelNightly, []string{newStyle, "1.2.0-rc.1"}, newStyle, false, false},
		{newStyle, ChannelStable, []string{"1.2.1"}, "1.2.1", true, false},
		{newStyle, ChannelStable, []string{"2.1.1"}, "2.1.1", true, false},
	} {
		var releases []Release
		for _, version := range tc.published {
			releases = append(releases, Release{Version: version, Prerelease: strings.Contains(version, "-")})
		}
		status, err := Select(tc.installed, tc.channel, releases)
		if err != nil || status.LatestVersion != tc.latest || status.Available != tc.available || status.HeldBack() != tc.heldBack {
			t.Errorf("%s on %s with %v: latest %s, available %t, held back %t, %v; want %s, %t, %t", tc.installed, tc.channel, tc.published,
				status.LatestVersion, status.Available, status.HeldBack(), err, tc.latest, tc.available, tc.heldBack)
		}
	}
}

func TestSelectOffAndCurrentReleaseProduceNoNotice(t *testing.T) {
	releases := []Release{{Version: "1.0.1", PublishedAt: time.Date(2026, 8, 24, 2, 0, 0, 0, time.UTC)}}

	off, err := Select("dev", ChannelOff, releases)
	if err != nil {
		t.Fatal(err)
	}
	if off.Available {
		t.Fatalf("off status = %+v, want no update", off)
	}

	current, err := Select("1.0.1", ChannelStable, releases)
	if err != nil {
		t.Fatal(err)
	}
	if current.Available {
		t.Fatalf("current status = %+v, want no update", current)
	}
}

func TestSelectDevelopmentBuildProducesNoNotice(t *testing.T) {
	status, err := Select("dev", ChannelStable, []Release{{Version: "1.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if status.Available || status.CurrentVersion != "dev" {
		t.Fatalf("development status = %+v, want no update", status)
	}
}

func TestParseChannelRefusesUnknownValue(t *testing.T) {
	if _, err := ParseChannel("preview"); err == nil {
		t.Fatal("ParseChannel(preview) accepted an unknown channel")
	}
}
