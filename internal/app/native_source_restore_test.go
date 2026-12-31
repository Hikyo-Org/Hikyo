//go:build darwin || linux

package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/disclose"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/securitymaintenance"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

type restoreProbeHost struct {
	started, completed int
	fenced             int
	completeErr        error
	digest             string
	startErr           error
	afterStart         func()
	stopped            bool
	installed          releaseidentity.Digest
}

func (h *restoreProbeHost) Maintenance() (bool, error) { return h.stopped, nil }
func (h *restoreProbeHost) CheckInstalled(digest string) error {
	if digest != string(h.installed) {
		return errors.New("installed binary differs")
	}
	return nil
}

func (h *restoreProbeHost) StartCandidate(_ context.Context, digest string, ready bool, _ time.Duration) error {
	h.started++
	h.digest = digest
	if !ready {
		return errors.New("the restarted source must prove readiness")
	}
	if h.afterStart != nil {
		h.afterStart()
	}
	return h.startErr
}
func (h *restoreProbeHost) Complete(context.Context) error {
	h.completed++
	return h.completeErr
}
func (h *restoreProbeHost) FenceAndStop(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	h.fenced++
	return nil
}

func TestNativeSourceIsRestartedOnlyAfterAProvenPreWriteFailure(t *testing.T) {
	source, target := preparationIdentity("1.0.0", 1), preparationIdentity("1.0.1", 2)
	manifest := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{}}
	digest, err := manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	schema, route := releaseidentity.Hash([]byte("schema")), releaseidentity.Hash([]byte("route"))
	journal := func(phase string) *automaticJournal {
		return &automaticJournal{Phase: phase, Target: target, Route: route, Instance: "installation", Source: upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: source}, Migrations: manifest, SchemaSHA256: schema}}
	}
	healthy := func() upgrade.State {
		return upgrade.State{InstanceID: "installation", Applied: releaseidentity.Source{Release: source}, SchemaDigest: schema, MigrationDigest: digest, Generation: 4, Pending: &upgrade.Operation{Phase: upgrade.Healthy}}
	}
	cause := errors.New("scratch proof refused")
	binary := releaseidentity.Hash([]byte("source binary"))
	for _, test := range []struct {
		name     string
		phase    string
		change   func(*upgrade.State)
		host     restoreProbeHost
		absent   bool
		restored bool
		started  int
		fenced   int
	}{
		{name: "untouched source before write intent", phase: "preparing", restored: true, started: 1},
		{name: "journal at write-intent stays stopped", phase: "write-intent"},
		{name: "journal at schema-applied stays stopped", phase: "schema-applied"},
		{name: "journal at restore-required stays stopped", phase: "restore-required"},
		{name: "control row shows a started operation", phase: "preparing", change: func(s *upgrade.State) { s.Pending.Phase, s.Maintenance = upgrade.SchemaApplied, true }},
		{name: "control row names another source", phase: "preparing", change: func(s *upgrade.State) { s.Applied = releaseidentity.Source{Release: target} }},
		{name: "control row unreadable", phase: "preparing", absent: true},
		{name: "source does not come back healthy", phase: "preparing", host: restoreProbeHost{startErr: errors.New("source unhealthy")}, started: 1},
		{name: "source moved after it restarted", phase: "preparing", host: restoreProbeHost{afterStart: func() {}}, started: 1, fenced: 1},
		{name: "control row unreadable after it restarted", phase: "preparing", host: restoreProbeHost{afterStart: func() {}}, started: 1, fenced: 1},
		{name: "fence lift fails after it restarted", phase: "preparing", host: restoreProbeHost{completeErr: errors.New("complete failed")}, started: 1, fenced: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := healthy()
			if test.change != nil {
				test.change(&state)
			}
			inspection := &automaticTestInspection{state: state, absent: test.absent}
			host := &test.host
			switch test.name {
			case "source moved after it restarted":
				host.afterStart = func() { inspection.state.Generation++ }
			case "control row unreadable after it restarted":
				host.afterStart = func() { inspection.absent = true }
			}
			directory := t.TempDir()
			restored, err := restoreNativeSource(t.Context(), host, inspection, journal(test.phase), directory, binary, cause)
			if restored != test.restored || !errors.Is(err, cause) || host.started != test.started {
				t.Fatalf("restored=%t err=%v started=%d", restored, err, host.started)
			}
			// A source that was started and then doubted must be stopped, not left writing.
			if host.fenced != test.fenced {
				t.Fatalf("fenced %d times, want %d", host.fenced, test.fenced)
			}
			if test.restored {
				if host.completed != 1 || host.digest != string(binary) {
					t.Fatalf("the fence was not lifted around the exact source binary: %+v", host)
				}
				raw, readErr := os.ReadFile(filepath.Join(directory, "preparation-abandoned.json"))
				if readErr != nil || !strings.Contains(string(raw), "restarted after its preparation failed") {
					t.Fatalf("the reason was not recorded: %v", readErr)
				}
			} else if host.completed != 0 && host.completeErr == nil {
				t.Fatal("maintenance was lifted without a proven untouched source")
			}
		})
	}
}

// The person at the terminal decides, and only a proven untouched installation starts (#2247).
func TestAFailedUpgradeOffersToStartTheInstalledRelease(t *testing.T) {
	source, target := preparationIdentity("1.0.0", 1), preparationIdentity("1.0.1", 2)
	manifest := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{}}
	digest, err := manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	schema, binary := releaseidentity.Hash([]byte("schema")), releaseidentity.Hash([]byte("source binary"))
	cause := errors.New("a published revision was not applied")
	yes := func(string) (bool, error) { return true, nil }
	for _, test := range []struct {
		name     string
		phase    string
		running  bool
		guarded  bool
		confirm  func(string) (bool, error)
		change   func(*automaticTestInspection)
		replaced bool
		fetchErr error
		startErr error
		restored bool
		stays    bool
	}{
		{name: "yes starts the untouched release", phase: "preparing", confirm: yes, restored: true},
		{name: "no keeps it stopped", phase: "preparing", confirm: func(string) (bool, error) { return false, nil }, stays: true},
		{name: "an earlier no closed the terminal", phase: "preparing", confirm: func(string) (bool, error) { return false, disclose.ErrNoDestination }, stays: true},
		{name: "without a terminal nothing is asked", phase: "preparing", stays: true},
		{name: "a service that was never stopped is left alone", phase: "preparing", running: true, confirm: yes},
		{name: "the security coordinator owns its attempt", phase: "preparing", guarded: true, confirm: yes},
		{name: "the migration has begun", phase: "write-intent", confirm: yes},
		{name: "another installed program", phase: "preparing", confirm: yes, replaced: true, stays: true},
		{name: "the release cannot be verified", phase: "preparing", confirm: yes, fetchErr: errors.New("offline"), stays: true},
		{name: "the database cannot be read", phase: "preparing", confirm: yes, change: func(d *automaticTestInspection) { d.controlErr = errors.New("unreadable") }, stays: true},
		{name: "the database moved", phase: "preparing", confirm: yes, change: func(d *automaticTestInspection) { d.state.Applied.Release = target }, stays: true},
		{name: "the release does not come back healthy", phase: "preparing", confirm: yes, startErr: errors.New("unhealthy")},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			journalPath := filepath.Join(directory, "operation.json")
			journal := &automaticJournal{Format: hostJournalFormat, Phase: test.phase, Target: target, Route: releaseidentity.Hash([]byte("route")), Instance: "installation",
				Source: upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: source}, Migrations: manifest, SchemaSHA256: schema}}
			journal.Runtime.BundleDirectory, journal.Runtime.OperatorPublicKey = "/public/bundle-target", "/public/operator.pub"
			if err := writeAutomaticJournal(journalPath, journal); err != nil {
				t.Fatal(err)
			}
			if test.guarded {
				if err := recordNativeSource(directory, journal, nativeSecuritySourceGuard{Source: securitymaintenance.Observation{Identity: source}, BinarySHA256: binary}, journal.Runtime); err != nil {
					t.Fatal(err)
				}
			}
			inspection := &automaticTestInspection{state: upgrade.State{InstanceID: "installation", Applied: releaseidentity.Source{Release: source}, SchemaDigest: schema, MigrationDigest: digest, Generation: 4, Pending: &upgrade.Operation{Phase: upgrade.Healthy}}}
			if test.change != nil {
				test.change(inspection)
			}
			host := &restoreProbeHost{stopped: !test.running, installed: binary, startErr: test.startErr}
			if test.replaced {
				host.installed = releaseidentity.Hash([]byte("another program"))
			}
			prepare := func(_ context.Context, identity releaseidentity.Identity) (selfupdate.PreparedNightly, error) {
				if identity != source {
					t.Fatalf("verified release %s instead of the installed one", identity.Version)
				}
				return selfupdate.PreparedNightly{Identity: identity, BinarySHA256: binary}, test.fetchErr
			}
			var out strings.Builder
			err := offerInstalledRelease(t.Context(), host, inspection, journalPath, prepare, test.confirm, &out, cause)
			if !errors.Is(err, cause) {
				t.Fatalf("the reason of the failed upgrade was lost: %v", err)
			}
			if strings.Contains(err.Error(), "stays stopped") != test.stays {
				t.Fatalf("stopped service reported wrongly: %v", err)
			}
			if errors.Is(err, disclose.ErrNoDestination) {
				t.Fatalf("a closed terminal is reported as a refused disclosure: %v", err)
			}
			left, readErr := readAutomaticJournal(journalPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if test.restored {
				if host.started != 1 || host.completed != 1 || host.digest != string(binary) || left != nil || !strings.Contains(out.String(), "running again") {
					t.Fatalf("the installed release is not serving on its own: %+v journal=%v out=%q", host, left, out.String())
				}
				return
			}
			wantStarted := 0
			if test.startErr != nil {
				wantStarted = 1
			}
			if host.started != wantStarted || host.completed != 0 || left == nil || strings.Contains(out.String(), "running again") {
				t.Fatalf("an unproven release was started or its journal was cleared: %+v journal=%v", host, left)
			}
		})
	}
}

// A host enrolled from nothing has no completed journal, so the restore must retain the
// bundle runtime.env names or the source cannot boot again.
func TestNativeSourceEvidenceRetainsTheBundleRuntimeEnvironmentNames(t *testing.T) {
	completed := &automaticJournal{}
	completed.Runtime.BundleDirectory = "/public/bundle-completed"
	for name, test := range map[string]struct {
		previous *automaticJournal
		bundle   string
		want     string
	}{
		"no journal": {bundle: "/public/bundle-source", want: "/public/bundle-source"},
		"completed":  {previous: completed, bundle: "/public/bundle-source", want: "/public/bundle-completed"},
	} {
		t.Run(name, func(t *testing.T) {
			evidence, err := nativeSourceEvidence(bundleHost{test.bundle}, test.previous)
			if err != nil || evidence.BundleDirectory != test.want {
				t.Fatal(evidence, err)
			}
		})
	}
	if _, err := nativeSourceEvidence(bundleHost{}, nil); err == nil {
		t.Fatal("an unreadable source bundle was ignored")
	}
}

type bundleHost struct{ bundle string }

func (h bundleHost) LocalBundleDirectory() (string, error) {
	if h.bundle == "" {
		return "", errors.New("no local bundle")
	}
	return h.bundle, nil
}
