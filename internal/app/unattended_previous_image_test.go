//go:build darwin || linux

package app

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// unattendedFixtureImages remembers the newest release it verified, as the trust
// records of a container do, and counts what a container would download.
type unattendedFixtureImages struct {
	unattendedFixtureInstaller
	record string
	// offline refuses what a container without a network cannot reach.
	offline bool
	// staleList refuses every kept bundle, as strict trust with evidence does once
	// another image recorded a newer trust list.
	staleList bool
}

type unattendedFixtureRecord struct {
	Newest    uint64
	Downloads int
	Retained  string // one line per call
}

func (r unattendedFixtureRecord) write(path string) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0600)
}

func readFixtureRecord(path string) (record unattendedFixtureRecord, err error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return record, nil
	}
	if err != nil {
		return record, err
	}
	return record, json.Unmarshal(raw, &record)
}

func (f unattendedFixtureImages) ReleaseByVersion(ctx context.Context, version string) (updatecheck.Release, error) {
	if f.offline {
		return updatecheck.Release{}, errors.New("release source unreachable")
	}
	return f.unattendedFixtureInstaller.ReleaseByVersion(ctx, version)
}

func (f unattendedFixtureImages) PrepareRelease(_ context.Context, status updatecheck.Status) (selfupdate.PreparedNightly, error) {
	record, err := readFixtureRecord(f.record)
	if err != nil {
		return selfupdate.PreparedNightly{}, err
	}
	for _, release := range f.releases {
		if release.Identity.Version != status.LatestVersion {
			continue
		}
		if record.Newest > release.Identity.Sequence {
			return selfupdate.PreparedNightly{}, errors.New("selfupdate: stable rollback or equivocation refused")
		}
		record.Newest = release.Identity.Sequence
		record.Downloads++
		return release, record.write(f.record)
	}
	return selfupdate.PreparedNightly{}, errors.New("release not found")
}

func (f unattendedFixtureImages) VerifyCachedRelease(_ context.Context, prepared selfupdate.PreparedNightly, _ releaseidentity.SnapshotFloor) (selfupdate.PreparedNightly, error) {
	if f.staleList {
		return selfupdate.PreparedNightly{}, releasetrust.ErrPQRollback
	}
	for _, release := range f.releases {
		if release.Identity == prepared.Identity {
			// image.json holds the fixture's own directory; a journal leads to the cache.
			cache := downloadCache(filepath.Join(filepath.Dir(f.record), "unattended"))
			if prepared.Directory != release.Directory && prepared.Directory != selfupdate.CachedReleaseDirectory(cache, release.Identity) {
				return selfupdate.PreparedNightly{}, errors.New("release directory not found")
			}
			release.BundleDirectory = prepared.BundleDirectory
			return release, nil
		}
	}
	return selfupdate.PreparedNightly{}, errors.New("release not found")
}

func (f unattendedFixtureImages) RetainBundle(directory string) {
	record, err := readFixtureRecord(f.record)
	if record.Retained != "" {
		record.Retained += "\n"
	}
	record.Retained += directory
	if err := errors.Join(err, record.write(f.record)); err != nil {
		panic(err)
	}
}

// unattendedPreviousImage runs the two images of the packaged test the way a
// container starts them, on one state directory (#2245).
type unattendedPreviousImage struct {
	directory, record string
	start             func(index int) error
	offline           *bool
	staleList         *bool
}

func (p unattendedPreviousImage) state(t *testing.T) (selfupdate.PreparedNightly, unattendedFixtureRecord) {
	t.Helper()
	image, err := readUnattendedImage(p.directory)
	if err != nil {
		t.Fatal(err)
	}
	record, err := readFixtureRecord(p.record)
	if err != nil {
		t.Fatal(err)
	}
	return image, record
}

func (p unattendedPreviousImage) startsAgainAfterARefusal(t *testing.T, identities []releaseidentity.Identity, refuse func(func() error) error) {
	t.Helper()
	if err := p.start(0); err != nil {
		t.Fatalf("installed image: %v", err)
	}
	if image, record := p.state(t); image.Identity != identities[0] || record != (unattendedFixtureRecord{Newest: identities[0].Sequence, Downloads: 1}) {
		t.Fatalf("after the first start: %+v %+v", image, record)
	}
	refusedStart := func() {
		t.Helper()
		if err := refuse(func() error { return p.start(1) }); err == nil || !strings.Contains(err.Error(), "refusing before any backup") {
			t.Fatalf("new image: %v", err)
		}
	}
	refusedStart()
	if image, record := p.state(t); image.Identity != identities[0] || record != (unattendedFixtureRecord{identities[1].Sequence, 2, image.BundleDirectory}) {
		t.Fatalf("after the refusal: %+v %+v", image, record)
	}
	if err := p.start(0); err != nil {
		t.Fatalf("the previous image does not start again: %v", err)
	}
	if _, record := p.state(t); record.Downloads != 2 {
		t.Fatalf("the previous image downloaded its release again: %+v", record)
	}
	*p.staleList = true
	if err := p.start(0); err != nil {
		t.Fatalf("the previous image does not start again under a newer trust list: %v", err)
	}
	*p.staleList = false
	// With the database of another installation, the new image stops before it
	// records or downloads anything.
	enrollmentPath := filepath.Join(p.directory, "enrollment.json")
	enrollment, _, err := readUnattendedEnrollment(p.directory)
	if err != nil {
		t.Fatal(err)
	}
	other := enrollment
	other.Instance = "ins_other"
	if err := writeUnattendedEnrollment(enrollmentPath, other); err != nil {
		t.Fatal(err)
	}
	if err := p.start(1); err == nil || !strings.Contains(err.Error(), "enrollment differs from installed database") {
		t.Fatalf("new image on another database: %v", err)
	}
	if image, record := p.state(t); image.Identity != identities[0] || record.Downloads != 2 {
		t.Fatalf("after the start on another database: %+v %+v", image, record)
	}
	if err := writeUnattendedEnrollment(enrollmentPath, enrollment); err != nil {
		t.Fatal(err)
	}
	// An image from before #2245 recorded itself before it was admitted. The
	// database shows that it never ran, so its record protects nothing.
	path := filepath.Join(p.directory, "image.json")
	installed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	overtaken := identities[1]
	overtaken.Version += "-overtaken"
	raw := []byte(strings.ReplaceAll(string(installed), identities[0].Version, overtaken.Version))
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	refusedStart()
	if image, _ := p.state(t); image.Identity != identities[1] {
		t.Fatalf("a record of an image that never ran was kept: %+v", image)
	}
	if err := os.WriteFile(path, installed, 0600); err != nil {
		t.Fatal(err)
	}
}

func (p unattendedPreviousImage) staysRefusedAfterTheUpgrade(t *testing.T, identities []releaseidentity.Identity) {
	t.Helper()
	if err := p.start(1); err != nil {
		t.Fatalf("upgraded image: %v", err)
	}
	if image, _ := p.state(t); image.Identity != identities[1] {
		t.Fatalf("installed image after the upgrade: %+v", image)
	}
	if err := p.start(0); err == nil || !strings.Contains(err.Error(), "rollback or equivocation refused") {
		t.Fatalf("previous image after the upgrade: %v", err)
	}
	if image, _ := p.state(t); image.Identity != identities[1] {
		t.Fatalf("the refused image recorded itself: %+v", image)
	}
}

// The packaged test covers the two answers a readable database gives.
func TestInstalledUnattendedImageWithoutItsDatabase(t *testing.T) {
	t.Parallel()
	image := releaseidentity.Identity{
		Profile: releaseidentity.StableV1, Version: "1.0.0", Sequence: 1, Commit: strings.Repeat("a", 40),
		CompatibilitySHA256: releaseidentity.Hash([]byte("claim")), ManifestSHA256: releaseidentity.Hash([]byte("manifest")),
	}
	broken := filepath.Join(t.TempDir(), "broken.db")
	if err := os.WriteFile(broken, bytes.Repeat([]byte("not a database"), 200), 0600); err != nil {
		t.Fatal(err)
	}
	absent := filepath.Join(t.TempDir(), "absent.db")
	another := image
	another.Version, another.Sequence = "1.1.0", 2
	enrollment := unattendedEnrollment{Format: "hikyo.unattended-enrollment/v1", Target: image, Instance: "instance", Operator: releaseidentity.Hash([]byte("operator"))}
	unfinished := enrollment
	unfinished.Instance = ""
	unfinishedOther := unfinished
	unfinishedOther.Target = another
	malformed := enrollment
	malformed.Format = "another"
	for name, test := range map[string]struct {
		database      string
		enrollment    *unattendedEnrollment
		rollingBackTo *releaseidentity.Identity
		keep, fail    bool
	}{
		"not enrolled":                       {database: broken},
		"unfinished first enrollment":        {database: broken, enrollment: &unfinished, keep: true},
		"first enrollment of another image":  {database: broken, enrollment: &unfinishedOther},
		"malformed enrollment":               {database: absent, enrollment: &malformed, fail: true},
		"no database":                        {database: absent, enrollment: &enrollment, fail: true},
		"database that cannot be read":       {database: broken, enrollment: &enrollment, fail: true},
		"rolling back to the recorded image": {database: absent, enrollment: &enrollment, rollingBackTo: &image, keep: true},
		"rolling back to another image":      {database: absent, enrollment: &enrollment, rollingBackTo: &another},
	} {
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			if err := recordUnattendedImage(directory, selfupdate.PreparedNightly{Identity: image, BinarySHA256: releaseidentity.Hash([]byte("program"))}); err != nil {
				t.Fatal(err)
			}
			if test.enrollment != nil {
				if err := writeUnattendedEnrollment(filepath.Join(directory, "enrollment.json"), *test.enrollment); err != nil {
					t.Fatal(err)
				}
			}
			if test.rollingBackTo != nil {
				journal := &automaticJournal{Format: containerJournalFormat, Phase: "rolling-back", Target: another, Route: releaseidentity.Hash([]byte("route")), Source: upgradecompat.InstalledSource{
					Identity: releaseidentity.Source{Release: *test.rollingBackTo}, SchemaSHA256: releaseidentity.Hash([]byte("schema")),
					Migrations: releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{}},
				}}
				if err := writeAutomaticJournal(filepath.Join(directory, "operation.json"), journal); err != nil {
					t.Fatal(err)
				}
			}
			cfg := &config.Config{}
			cfg.Store.Engine, cfg.Store.Path = "sqlite", test.database
			_, keep, err := installedUnattendedImage(t.Context(), cfg, directory)
			if keep != test.keep || (err != nil) != test.fail {
				t.Fatalf("keep = %t, error = %v", keep, err)
			}
		})
	}
}

func TestUnattendedCompleteRecordsTheTargetWithItsRoute(t *testing.T) {
	target := selfupdate.PreparedNightly{Identity: preparationIdentity("1.1.0", 2), BundleDirectory: "own", BinarySHA256: releaseidentity.Hash([]byte("program"))}
	host := &unattendedProcessHost{cfg: &config.Config{}, directory: t.TempDir(), target: target}
	host.cfg.Upgrade.BundleDirectory = "route"
	if err := host.Complete(t.Context()); err != nil {
		t.Fatal(err)
	}
	target.BundleDirectory = "route"
	if recorded, err := readUnattendedImage(host.directory); err != nil || recorded != target {
		t.Fatalf("recorded image: %+v %v", recorded, err)
	}
}
