//go:build darwin || linux

package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/buildcompat"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/securitymaintenance"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/keyring"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecustody"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

type unattendedChildFixture struct {
	Config    config.Config
	Directory string
	Root      []byte
	Pinned    releasetrust.PinnedTrust
	Target    selfupdate.PreparedNightly
	Releases  []selfupdate.PreparedNightly
	// Inspect names a file that receives this image's own security observation.
	Inspect string
	// Operator selects an operator-command step: "record" starts the target as
	// the server does and records its image; "resolve" only resolves its
	// installed inputs and passes the gate; "lost-host" and
	// "lost-unattended-host" also restore the installation on an empty host, the
	// second one without a usable operator key; "restore-previous" and
	// "restore-older" restore it in the container. The first administrator is created by the
	// container acceptance script, which runs a real server first.
	Operator string
	// Image starts Target the way a container does, from finding its own release on.
	Image bool
	// Offline is a container start that cannot reach the release source.
	Offline bool
	// StaleList is a container start after another image recorded a newer trust list.
	StaleList bool
}

type unattendedFixtureInstaller struct{ releases []selfupdate.PreparedNightly }

func (f unattendedFixtureInstaller) Releases(context.Context) ([]updatecheck.Release, error) {
	return nil, errors.New("fixture cannot select latest")
}
func (f unattendedFixtureInstaller) ReleaseByVersion(_ context.Context, version string) (updatecheck.Release, error) {
	for _, release := range f.releases {
		if release.Identity.Version == version {
			return updatecheck.Release{Version: version, Prerelease: true, Immutable: true, Assets: []updatecheck.Asset{{Name: "release-manifest.sigstore.json"}}}, nil
		}
	}
	return updatecheck.Release{}, errors.New("exact fixture release missing")
}
func (f unattendedFixtureInstaller) PrepareRelease(context.Context, updatecheck.Status) (selfupdate.PreparedNightly, error) {
	return selfupdate.PreparedNightly{}, errors.New("fixture cannot select target")
}
func (f unattendedFixtureInstaller) PrepareReleaseSource(_ context.Context, status updatecheck.Status, identity releaseidentity.Identity) (selfupdate.PreparedNightly, error) {
	for _, release := range f.releases {
		if release.Identity == identity && status.LatestVersion == identity.Version {
			return release, nil
		}
	}
	return selfupdate.PreparedNightly{}, errors.New("exact prepared fixture missing")
}
func (f unattendedFixtureInstaller) AssembleReleaseRoute(_ context.Context, target selfupdate.PreparedNightly, sources []selfupdate.PreparedNightly) (string, error) {
	for _, source := range sources {
		return source.BundleDirectory, nil
	}
	return target.BundleDirectory, nil
}

// This child is linked to the exact signed release claim. Only artifact fetch
// uses a local fixture; gate, custody, backup, restore and migration are real.
func TestUnattendedCoordinatorChild(t *testing.T) {
	path := os.Getenv("HIKYO_UNATTENDED_TEST_CHILD")
	if path == "" {
		t.Skip("parent-only fixture")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture unattendedChildFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Inspect != "" {
		observed, err := inspectSecurityImage(t.Context(), &fixture.Config)
		if err != nil {
			observed = securitymaintenance.Observation{}
		}
		if err := os.WriteFile(fixture.Inspect, mustJSON(t, observed), 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if fixture.Operator != "" {
		unattendedOperatorChild(t, fixture)
		return
	}
	installer := unattendedFixtureInstaller{fixture.Releases}
	// As the server does. This installation never saved a managed configuration.
	options := UnattendedUpgradeOptions{PreparedConfiguration: func(*config.Config) error { return nil }}
	if fixture.Image {
		claim, declaration, err := buildcompat.Current()
		if err != nil {
			t.Fatal(err)
		}
		running := runningImage{claim: claim, version: declaration.Version, sha256: fixture.Target.BinarySHA256}
		images := unattendedFixtureImages{installer, filepath.Join(filepath.Dir(fixture.Directory), "newest.json"), fixture.Offline, fixture.StaleList}
		if err := runUnattendedImage(t.Context(), &fixture.Config, options, fixture.Directory, fixture.Root, fixture.Pinned, running, images, images); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := runPreparedUnattended(t.Context(), &fixture.Config, options, fixture.Directory, fixture.Root, fixture.Pinned, installer, installer, fixture.Target); err != nil {
		t.Fatal(err)
	}
}

// unattendedOperatorChild runs inside a binary linked to the exact signed claim.
// The packaged binary's own digest stands in for the downloaded executable's, as
// the production server checks it before recording the image.
func unattendedOperatorChild(t *testing.T, fixture unattendedChildFixture) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if fixture.Operator == "record" {
		installer := unattendedFixtureInstaller{fixture.Releases}
		if err := runPreparedUnattended(t.Context(), &fixture.Config, UnattendedUpgradeOptions{}, fixture.Directory, fixture.Root, fixture.Pinned, installer, installer, fixture.Target); err != nil {
			t.Fatal(err)
		}
		digest, err := fileDigest(executable)
		if err != nil {
			t.Fatal(err)
		}
		target := fixture.Target
		target.BundleDirectory, target.BinarySHA256 = fixture.Config.Upgrade.BundleDirectory, releaseidentity.Digest(strings.TrimPrefix(digest, "sha256:"))
		if err := recordUnattendedImage(fixture.Directory, target); err != nil {
			t.Fatal(err)
		}
		return
	}
	if fixture.Operator == "restore-previous" || fixture.Operator == "restore-older" {
		restoreProveChild(t, fixture, executable)
		return
	}
	cfg := fixture.Config
	if err := resolveUnattendedOperator(t.Context(), &cfg, executable, false); err != nil {
		t.Fatal(err)
	}
	if cfg.AutoMigrate || cfg.Upgrade.OperatorPublicKeyFile != filepath.Join(fixture.Directory, "operator.pub") || cfg.Upgrade.TargetManifestSHA256 != string(fixture.Target.Identity.ManifestSHA256) {
		t.Fatalf("resolution applied the wrong inputs: %+v", cfg.Upgrade)
	}
	// The same gate every admin and backup command passes first, with its real
	// bundle, operator pin and custody directory.
	if _, err := databaseGate(t.Context(), &cfg, fixture.Root, upgradegate.Boot); err != nil {
		t.Fatalf("an admitted installation refused its own operator command: %v", err)
	}
	if fixture.Operator == "lost-host" || fixture.Operator == "lost-unattended-host" {
		lostHostChild(t, cfg, fixture)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestUnattendedPackagedEnrollmentUpgradeAndIntermediateCredential(t *testing.T) {
	t.Parallel()
	legacy := newUpgradeDrillFixture(t, store.EngineSQLite, true, true)
	route, claims, pinned := automaticProcessRoute(t, legacy)
	identities := []releaseidentity.Identity{route.Plan.Steps()[0].Target, route.Plan.Target()}
	// Exercise the production child adapter's anonymous descriptor using an
	// actual intermediate server after its authenticated migration.
	host, _ := automaticProcessProof(t, legacy, route)
	first := route.Executables[identities[0]]
	if _, err := host.Migrate(t.Context(), first.BinaryPath, host.evidence); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, entry := range host.environment(host.evidence) {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}
	cfg, _, err := config.Load("server", nil, func(key string) string { return values[key] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RootKeyFile = filepath.Join(host.work, "root.key")
	adapter := &unattendedProcessHost{cfg: cfg, root: legacy.root, directory: host.work}
	if err := adapter.InstallBinary(t.Context(), first.BinaryPath, string(first.BinarySHA256)); err != nil {
		t.Fatal(err)
	}
	if err := adapter.StartCandidate(t.Context(), string(first.BinarySHA256), false, 30*time.Second); err != nil {
		raw, _ := os.ReadFile(adapter.logPath)
		t.Fatalf("%v: %s", err, raw)
	}
	if err := adapter.FenceAndStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, err := upgrade.InspectControl(t.Context(), upgrade.Config{Engine: releaseidentity.SQLite, Path: legacy.cfg.Path})
	if err != nil || state.Pending.Phase != upgrade.Healthy || !state.Maintenance {
		t.Fatalf("intermediate did not stay fenced: %v", err)
	}

	children := make([]string, len(identities))
	for index := range identities {
		children[index] = filepath.Join(t.TempDir(), "coordinator.test")
		flags := "-w -X github.com/Hikyo-Org/hikyo/internal/buildcompat.encodedTrustRoot=" + base64.StdEncoding.EncodeToString(pinned.Root) +
			" -X github.com/Hikyo-Org/hikyo/internal/buildcompat.encodedRecoveryPublicKey=" + base64.StdEncoding.EncodeToString(pinned.RecoveryPublicKey) +
			" -X github.com/Hikyo-Org/hikyo/internal/buildcompat.encodedDeclaration=" + base64.StdEncoding.EncodeToString(claims[index]) +
			" -X github.com/Hikyo-Org/hikyo/internal/buildcompat.declarationSHA256=" + string(releaseidentity.Hash(claims[index]))
		command := exec.CommandContext(t.Context(), "go", "test", "-c", "-ldflags", flags, "-o", children[index], ".")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("build signed coordinator: %v\n%s", err, output)
		}
	}
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			live := upgradeDrillDatabase(t, engine)
			stateDir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(stateDir, 0700); err != nil {
				t.Fatal(err)
			}
			directory := filepath.Join(stateDir, "unattended")
			if err := os.Mkdir(directory, 0700); err != nil {
				t.Fatal(err)
			}
			rootPath := filepath.Join(stateDir, "root.key")
			if err := os.WriteFile(rootPath, []byte(crypto.EncodeRootKey(legacy.root)), 0600); err != nil {
				t.Fatal(err)
			}
			values := map[string]string{"HIKYO_DB": "sqlite:" + live.Path, "HIKYO_UPGRADE_STATE_DIR": stateDir, "HIKYO_UPGRADE_UNATTENDED": "true", "HIKYO_ROOT_KEY_FILE": rootPath}
			if engine == store.EnginePostgres {
				values["HIKYO_DB"] = live.DSN
				values["HIKYO_UPGRADE_SCRATCH_POSTGRES_DSN"] = upgradeDrillDatabase(t, engine).DSN
			}
			cfg, _, err := config.Load("server", nil, func(key string) string { return values[key] }, nil)
			if err != nil {
				t.Fatal(err)
			}
			fixture := unattendedChildFixture{Config: *cfg, Directory: directory, Root: legacy.root, Pinned: pinned}
			for _, identity := range identities {
				release := route.Executables[identity]
				release.Directory = filepath.Join(stateDir, "release-"+identity.Version)
				route.Executables[identity] = release
				fixture.Releases = append(fixture.Releases, release)
			}
			runChild := func(index int) error {
				fixture.Target = route.Executables[identities[index]]
				raw, err := json.Marshal(fixture)
				if err != nil {
					return err
				}
				path := filepath.Join(stateDir, "child.json")
				if err := os.WriteFile(path, raw, 0600); err != nil {
					return err
				}
				command := exec.CommandContext(t.Context(), children[index], "-test.run=^TestUnattendedCoordinatorChild$", "-test.timeout=90s")
				command.Env = append(os.Environ(), "HIKYO_UNATTENDED_TEST_CHILD="+path)
				output, err := command.CombinedOutput()
				if err != nil {
					return errors.New(string(output))
				}
				return nil
			}
			if err := runChild(0); err != nil {
				t.Fatal(err)
			}
			// Simulate process loss after the gate and custody binding, before
			// the final enrollment journal write. The exact image must resume.
			enrollmentPath := filepath.Join(directory, "enrollment.json")
			enrollmentRaw, err := readUnattendedPrivate(enrollmentPath)
			if err != nil {
				t.Fatal(err)
			}
			var enrollment unattendedEnrollment
			if err := json.Unmarshal(enrollmentRaw, &enrollment); err != nil {
				t.Fatal(err)
			}
			enrollment.Instance = ""
			if err := writeUnattendedEnrollment(enrollmentPath, enrollment); err != nil {
				t.Fatal(err)
			}
			if err := runChild(0); err != nil {
				t.Fatalf("interrupted enrollment restart: %v", err)
			}
			if err := runChild(0); err != nil {
				t.Fatalf("enrolled restart: %v", err)
			}
			fixture.Operator = "restore-previous"
			if err := runChild(0); err != nil {
				t.Fatalf("restore on the image from before a failed upgrade: %v", err)
			}
			fixture.Operator = ""
			// A signed historical candidate may still predate platform bundles.
			// The fixture installer supplies that candidate; refusal must happen
			// before creating a journal, scratch backup, or durable maintenance.
			original := route.Executables[identities[1]]
			historical := original
			historical.BinaryPath = filepath.Join(stateDir, "historical-candidate")
			script := []byte("#!/bin/sh\nprintf '" + upgradebundle.IndexFormat + "\\n'\n")
			if err := os.WriteFile(historical.BinaryPath, script, 0700); err != nil {
				t.Fatal(err)
			}
			historical.BinarySHA256 = releaseidentity.Hash(script)
			route.Executables[identities[1]] = historical
			refusal := runChild(1)
			route.Executables[identities[1]] = original
			if refusal == nil || !strings.Contains(refusal.Error(), "lacks platform-specific bundle support") {
				t.Fatalf("historical candidate did not refuse in preflight: %v", refusal)
			}
			before, err := upgrade.InspectControl(t.Context(), upgrade.Config{Engine: releaseidentity.Engine(engine), Path: live.Path, DSN: live.DSN})
			if err != nil || before.Applied.Release != identities[0] || before.Pending.Phase != upgrade.Healthy || before.Maintenance {
				t.Fatalf("preflight refusal changed healthy source: %v", err)
			}
			if _, err := os.Stat(filepath.Join(directory, "operation.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("preflight refusal created upgrade journal: %v", err)
			}
			// A hybrid MANAGED backup policy with the X25519 custody identity must
			// refuse before the journal fence, the scratch and any export. The
			// config comes from LoadBootstrap, which moves owner settings into
			// ManagedInputs and leaves BackupRecipients empty, as in production.
			// The same child, started with nothing pending, must still boot.
			_, hybridRecipient, genErr := backup.GenerateHybridIdentity()
			if genErr != nil {
				t.Fatal(genErr)
			}
			hybridValues := map[string]string{"HIKYO_BACKUP_RECIPIENTS": hybridRecipient, "HIKYO_BACKUP_DIR": t.TempDir()}
			for key, value := range values {
				hybridValues[key] = value
			}
			hybridConfig, _, loadErr := config.LoadBootstrap("server", nil, func(key string) string { return hybridValues[key] }, nil)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if len(hybridConfig.BackupRecipients) != 0 || hybridConfig.ManagedInputs["HIKYO_BACKUP_RECIPIENTS"] != hybridRecipient {
				t.Fatal("fixture is not the production LoadBootstrap shape")
			}
			plain := fixture.Config
			fixture.Config = *hybridConfig
			policyRefusal := runChild(1)
			fixture.Config = plain
			if policyRefusal == nil || !strings.Contains(policyRefusal.Error(), "refusing before any backup") {
				t.Fatalf("hybrid policy with X25519 custody did not refuse the upgrade: %v", policyRefusal)
			}
			// The refusal precedes every write: no journal pins the target image,
			// so nothing is left behind.
			if _, err := os.Stat(filepath.Join(directory, "operation.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("policy refusal left an upgrade journal: %v", err)
			}
			if exports, _ := filepath.Glob(filepath.Join(directory, "backup-*")); len(exports) != 0 {
				t.Fatalf("policy refusal exported a backup: %v", exports)
			}
			if after, err := upgrade.InspectControl(t.Context(), upgrade.Config{Engine: releaseidentity.Engine(engine), Path: live.Path, DSN: live.DSN}); err != nil || after.Applied.Release != identities[0] || after.Pending.Phase != upgrade.Healthy || after.Maintenance {
				t.Fatalf("policy refusal changed the healthy source: %v", err)
			}
			previousImage := unattendedPreviousImage{directory: directory, record: filepath.Join(stateDir, "newest.json"), offline: &fixture.Offline, staleList: &fixture.StaleList, start: func(index int) error {
				fixture.Image = true
				defer func() { fixture.Image = false }()
				return runChild(index)
			}}
			previousImage.startsAgainAfterARefusal(t, identities, func(refused func() error) error {
				fixture.Config = *hybridConfig
				defer func() { fixture.Config = plain }()
				return refused()
			})
			// A refused host still starts on its CURRENT image, under the hybrid
			// policy and under the plain one, because nothing was written.
			fixture.Config = *hybridConfig
			currentHybrid := runChild(0)
			fixture.Config = plain
			if currentHybrid != nil {
				t.Fatalf("refused host did not start on its current image under the hybrid policy: %v", currentHybrid)
			}
			if err := runChild(0); err != nil {
				t.Fatalf("refused host did not start on its current image: %v", err)
			}
			if _, err := os.Stat(filepath.Join(directory, "operation.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("starting the current image created an upgrade journal: %v", err)
			}
			// A route that cannot be saved refuses before the journal, the scratch and any export.
			routePath := filepath.Join(directory, "operation-route.json")
			if err := os.MkdirAll(filepath.Join(routePath, "blocked"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := runChild(1); err == nil || !strings.Contains(err.Error(), "save the upgrade route") {
				t.Fatalf("unsaved route: %v", err)
			}
			if _, err := os.Stat(filepath.Join(directory, "operation.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unsaved route left an upgrade journal: %v", err)
			}
			if exports, _ := filepath.Glob(filepath.Join(directory, "backup-*")); len(exports) != 0 {
				t.Fatalf("unsaved route exported a backup: %v", exports)
			}
			if after, err := upgrade.InspectControl(t.Context(), upgrade.Config{Engine: releaseidentity.Engine(engine), Path: live.Path, DSN: live.DSN}); err != nil || after.Applied.Release != identities[0] || after.Pending.Phase != upgrade.Healthy || after.Maintenance {
				t.Fatalf("unsaved route changed the healthy source: %v", err)
			}
			if err := os.RemoveAll(routePath); err != nil {
				t.Fatal(err)
			}
			// A file left by a crash before the journal, or by an earlier upgrade, is replaced.
			if err := os.WriteFile(routePath, []byte("stale"), 0600); err != nil {
				t.Fatal(err)
			}
			// Reverting the policy (the plain config) lets the upgrade proceed.
			if engine == store.EngineSQLite {
				unattendedTargetFailsBeforeWritingAndSourceResumes(t, live, directory, identities, children, fixture, runChild, previousImage)
			}
			// An interrupted upgrade leaves maintenance on. The restarted image must
			// get past the maintenance page to resume it.
			runCandidate := func(migrate string) error {
				script := []byte("#!/bin/sh\n[ \"$1\" = --upgrade-bundle-formats ] && echo '" + upgradebundle.PlatformIndexFormat + "' && exit 0\n" + migrate + "\n")
				candidate := original
				candidate.BinaryPath, candidate.BinarySHA256 = filepath.Join(stateDir, "interrupted-candidate"), releaseidentity.Hash(script)
				if err := os.WriteFile(candidate.BinaryPath, script, 0700); err != nil {
					t.Fatal(err)
				}
				route.Executables[identities[1]], fixture.Releases[1] = candidate, candidate
				defer func() { route.Executables[identities[1]], fixture.Releases[1] = original, original }()
				return runChild(1)
			}
			interruptedAt := func(phase upgrade.Phase) {
				t.Helper()
				state, err := upgrade.InspectControl(t.Context(), upgrade.Config{Engine: releaseidentity.Engine(engine), Path: live.Path, DSN: live.DSN})
				if err != nil || state.Pending.Phase != phase || !state.Maintenance {
					t.Fatalf("interrupted upgrade, want %s: %+v %v", phase, state.Pending, err)
				}
			}
			if err := runCandidate("exit 1"); err == nil || !strings.Contains(err.Error(), "authenticated migration candidate failed") {
				t.Fatalf("stopping candidate: %v", err)
			}
			interruptedAt(upgrade.Prepared)
			if engine == store.EngineSQLite {
				unattendedRestartNamesTheRecoverySteps(t, live, directory, runChild)
			}
			// From "write-intent" on, the source may not start again, so the target must
			// finish without the release source: image.json still names the source.
			installed, record := previousImage.state(t)
			if installed.Identity != identities[0] {
				t.Fatalf("an interrupted upgrade replaced the installed image: %+v", installed)
			}
			record.Retained = ""
			if err := record.write(previousImage.record); err != nil {
				t.Fatal(err)
			}
			interrupted, err := readAutomaticJournal(filepath.Join(directory, "operation.json"))
			if err != nil || interrupted.Phase != "write-intent" {
				t.Fatalf("interrupted journal: %+v %v", interrupted, err)
			}
			// The fixture's releases share one bundle; a container's do not.
			resumed := filepath.Join(stateDir, "resumed-bundle")
			if err := os.CopyFS(resumed, os.DirFS(interrupted.Runtime.BundleDirectory)); err != nil {
				t.Fatal(err)
			}
			interrupted.Runtime.BundleDirectory = resumed
			// Before "write-intent" the source may start, so the target asks for the
			// current revocations again. An aborted one only idles, also offline.
			for aborted, want := range map[string]string{"": "release source unreachable", "stopped": ErrPreparationAborted.Error()} {
				preparing := *interrupted
				preparing.Phase, preparing.Aborted = "preparing", aborted
				if err := writeAutomaticJournal(filepath.Join(directory, "operation.json"), &preparing); err != nil {
					t.Fatal(err)
				}
				fixture.Image, fixture.Offline = true, true
				if err := runChild(1); err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("offline start while preparing, aborted %q: %v", aborted, err)
				}
			}
			// A third image started in between: it recorded a newer release and trust list,
			// and was refused. The target of the journal still goes on, in either phase.
			fixture.Image, fixture.Offline, fixture.StaleList = true, false, true
			overtaken := record
			overtaken.Newest = identities[1].Sequence + 1
			for phase, want := range map[string]string{"preparing": ErrPreparationAborted.Error(), "write-intent": "authenticated migration candidate failed"} {
				unfinished := *interrupted
				if unfinished.Phase = phase; phase == "preparing" {
					unfinished.Aborted = "stopped"
				}
				if err := errors.Join(writeAutomaticJournal(filepath.Join(directory, "operation.json"), &unfinished), overtaken.write(previousImage.record)); err != nil {
					t.Fatal(err)
				}
				if err := runCandidate("exit 1"); err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("target after a third image, journal at %s: %v", phase, err)
				}
			}
			interruptedAt(upgrade.Prepared)
			fixture.StaleList = false
			if err := writeAutomaticJournal(filepath.Join(directory, "operation.json"), interrupted); err != nil {
				t.Fatal(err)
			}
			if err := record.write(previousImage.record); err != nil {
				t.Fatal(err)
			}
			fixture.Image, fixture.Offline = true, true
			// The server is killed once the migration is complete, before its health check.
			if err := runCandidate("'" + original.BinaryPath + "' \"$@\" && kill -9 $PPID"); err == nil {
				t.Fatal("the killed server finished the upgrade")
			}
			if _, record := previousImage.state(t); record.Retained != installed.BundleDirectory+"\n"+resumed {
				t.Fatalf("bundles kept for the source and the journal: %q", record.Retained)
			}
			interruptedAt(upgrade.SchemaApplied)
			journalPath := filepath.Join(directory, "operation.json")
			killed, err := readAutomaticJournal(journalPath)
			if err != nil || killed.Phase != "write-intent" {
				t.Fatalf("killed server's journal: %+v %v", killed, err)
			}
			// As if it was killed one step later, with the result recorded.
			killed.Phase = "schema-applied"
			if err := writeAutomaticJournal(journalPath, killed); err != nil {
				t.Fatal(err)
			}
			// A complete journal always has its image record: without one, both restore
			// commands would refuse the installed image once the database is lost.
			imagePath := filepath.Join(directory, "image.json")
			if err := errors.Join(os.Remove(imagePath), os.Mkdir(imagePath, 0700)); err != nil {
				t.Fatal(err)
			}
			if err := runChild(1); err == nil {
				t.Fatal("the upgrade finished without its image record")
			}
			if stopped, err := readAutomaticJournal(journalPath); err != nil || stopped.Phase != "hop-healthy" {
				t.Fatalf("journal without an image record: %+v %v", stopped, err)
			}
			if err := errors.Join(os.Remove(imagePath), recordUnattendedImage(directory, installed)); err != nil {
				t.Fatal(err)
			}
			if err := runChild(1); err != nil {
				t.Fatalf("image replacement: %v", err)
			}
			// As if an older target was killed between the completed journal and the image record.
			if err := recordUnattendedImage(directory, installed); err != nil {
				t.Fatal(err)
			}
			if err := runChild(1); err != nil {
				t.Fatalf("offline start after the completed upgrade: %v", err)
			}
			// The same stop, and then a third image: it leaves the record alone, and the
			// installed one goes on under the newer trust list that it recorded.
			if err := errors.Join(recordUnattendedImage(directory, installed), overtaken.write(previousImage.record)); err != nil {
				t.Fatal(err)
			}
			if image, keep, err := installedUnattendedImage(t.Context(), &fixture.Config, directory); err != nil || !keep || image.Identity != identities[1] || image.BundleDirectory != resumed {
				t.Fatalf("installed image after the completed upgrade: %+v %t %v", image, keep, err)
			}
			fixture.Offline, fixture.StaleList = false, true
			if err := runChild(1); err != nil {
				t.Fatalf("start after the completed upgrade and a third image: %v", err)
			}
			fixture.Image, fixture.StaleList = false, false
			if image, _ := previousImage.state(t); image.Identity != identities[1] {
				t.Fatalf("installed image after the resumed upgrade: %+v", image)
			}
			if upgraded, err := readAutomaticJournal(filepath.Join(directory, "operation.json")); err != nil {
				t.Fatal(err)
			} else if saved := upgradegate.ReadSavedRoute(t.Context(), routePath); saved == nil || saved.Route != upgraded.Route {
				t.Fatalf("saved route: %+v, journal %s", saved, upgraded.Route)
			}
			if err := runChild(1); err != nil {
				t.Fatalf("upgraded restart: %v", err)
			}
			// With nothing pending, a hybrid policy must not stop the container
			// from starting: the refusal applies only where an export would run.
			fixture.Config = *hybridConfig
			hybridRestart := runChild(1)
			fixture.Config = plain
			if hybridRestart != nil {
				t.Fatalf("hybrid policy blocked a start with no upgrade pending: %v", hybridRestart)
			}
			state, err := upgrade.InspectControl(t.Context(), upgrade.Config{Engine: releaseidentity.Engine(engine), Path: live.Path, DSN: live.DSN})
			if err != nil || state.Applied.Release != identities[1] || state.Maintenance {
				t.Fatalf("replacement did not finish: %v", err)
			}
			previousImage.staysRefusedAfterTheUpgrade(t, identities)
			unattendedOperatorCommands(t, engine, live, directory, identities[1], &fixture, runChild)
			if err := runChild(0); err == nil {
				t.Fatal("older image silently rolled back")
			}
			// A replacement state volume cannot silently adopt an existing DB.
			orphanCfg := *cfg
			local := unattendedFixtureInstaller{fixture.Releases}
			err = runPreparedUnattended(t.Context(), &orphanCfg, UnattendedUpgradeOptions{}, t.TempDir(), legacy.root, pinned, local, local, fixture.Target)
			if err == nil || !strings.Contains(err.Error(), "not enrolled") {
				t.Fatalf("existing database silently enrolled: %v", err)
			}

		})
	}
}

// A recreated container has lost the log of the run whose schema write failed,
// so its own start must name the recovery steps. The database is put back after.
func unattendedRestartNamesTheRecoverySteps(t *testing.T, live store.Config, directory string, runChild func(int) error) {
	t.Helper()
	before, err := os.ReadFile(live.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := upgrade.WithLock(t.Context(), upgrade.Config{Engine: releaseidentity.SQLite, Path: live.Path}, func(session *upgrade.Session) error {
		state, err := session.Read(t.Context())
		if err != nil {
			return err
		}
		_, err = session.Advance(t.Context(), state, upgrade.SchemaWriteStarted)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	restarted := runChild(1)
	for _, want := range []string{"Do not start the previous release on this database", filepath.Join(directory, migrationErrorFile)} {
		if restarted == nil || !strings.Contains(restarted.Error(), want) {
			t.Fatalf("restart after a failed schema write lacks %q: %v", want, restarted)
		}
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(live.Path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(live.Path, before, 0o600); err != nil {
		t.Fatal(err)
	}
}

// unattendedOperatorCommands covers #1112: a command started later in the same
// admitted container resolves the installed public inputs and passes the real gate,
// without running a second updater or changing the selected release. Each refusal below leaves the database, the
// journal and the image record exactly as they were.
func unattendedOperatorCommands(t *testing.T, engine store.Engine, live store.Config, directory string, release releaseidentity.Identity, fixture *unattendedChildFixture, runChild func(int) error) {
	t.Helper()
	database := upgrade.Config{Engine: releaseidentity.Engine(engine), Path: live.Path, DSN: live.DSN}
	operator := func(mode string) error {
		fixture.Operator = mode
		defer func() { fixture.Operator = "" }()
		return runChild(1)
	}
	if err := operator("record"); err != nil {
		t.Fatalf("record the admitted image: %v", err)
	}
	before, err := upgrade.InspectControl(t.Context(), database)
	if err != nil || before.Applied.Release != release || before.Pending.Phase != upgrade.Healthy || before.Maintenance {
		t.Fatalf("admitted installation is not healthy: %v", err)
	}
	snapshot := func() string {
		var state []string
		for _, name := range []string{"enrollment.json", "image.json", "operator.pub", "operation.json"} {
			raw, err := os.ReadFile(filepath.Join(directory, name))
			state = append(state, name+":"+string(raw)+":"+fmt.Sprint(err))
		}
		return strings.Join(state, "\n")
	}
	admitted := snapshot()
	refuse := func(name, want string, mutate func() (restore func())) {
		t.Helper()
		restore := mutate()
		defer restore()
		err := operator("resolve")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: got %v, want %q", name, err, want)
		}
	}
	replaceFile := func(name string, raw []byte, mode os.FileMode) func() {
		path := filepath.Join(directory, name)
		original, err := os.ReadFile(path)
		existed := err == nil
		if err := os.WriteFile(path, raw, mode); err != nil {
			t.Fatal(err)
		}
		return func() {
			if existed {
				err = os.WriteFile(path, original, mode)
			} else {
				err = os.Remove(path)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	enrollment, enrolled, err := readUnattendedEnrollment(directory)
	if err != nil || !enrolled {
		t.Fatalf("read enrollment: %v", err)
	}
	refuse("replaced operator pin", "operator pin differs from enrolled custody", func() func() {
		return replaceFile("operator.pub", []byte("replaced"), 0644)
	})
	refuse("missing operator pin", "operator pin differs from enrolled custody", func() func() {
		path := filepath.Join(directory, "operator.pub")
		original, err := os.ReadFile(path)
		info, statErr := os.Stat(path)
		if err != nil || statErr != nil {
			t.Fatal(err, statErr)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := os.WriteFile(path, original, info.Mode().Perm()); err != nil {
				t.Fatal(err)
			}
		}
	})
	refuse("enrollment bound to another database", "enrollment differs from installed database", func() func() {
		other := enrollment
		other.Instance = "another-installation"
		return replaceFile("enrollment.json", mustJSON(t, other), 0600)
	})
	refuse("unfinished enrollment", "enrollment is unfinished", func() func() {
		other := enrollment
		other.Instance = ""
		return replaceFile("enrollment.json", mustJSON(t, other), 0600)
	})
	refuse("another release", "differs from the one the installation last admitted", func() func() {
		image, err := readUnattendedImage(directory)
		if err != nil {
			t.Fatal(err)
		}
		image.Identity = fixture.Releases[0].Identity
		return replaceFile("image.json", mustJSON(t, image), 0600)
	})
	refuse("another executable", "executable differs from the image the installation last admitted", func() func() {
		image, err := readUnattendedImage(directory)
		if err != nil {
			t.Fatal(err)
		}
		image.BinarySHA256 = releaseidentity.Hash([]byte("another executable"))
		return replaceFile("image.json", mustJSON(t, image), 0600)
	})
	refuse("missing bundle", "open offline upgrade bundle", func() func() {
		image, err := readUnattendedImage(directory)
		if err != nil {
			t.Fatal(err)
		}
		image.BundleDirectory = filepath.Join(directory, "absent-bundle")
		return replaceFile("image.json", mustJSON(t, image), 0600)
	})
	if snapshot() != admitted {
		t.Fatal("a refusal changed the installation's state files")
	}
	if err := operator("resolve"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if err := operator("resolve"); err != nil {
		t.Fatalf("repeated resolve: %v", err)
	}
	// Separate programs, because each one has its own time limit.
	for _, restored := range []string{"lost-host", "lost-unattended-host", "restore-older"} {
		if err := operator(restored); err != nil {
			t.Fatalf("%s: %v", restored, err)
		}
	}
	if snapshot() != admitted {
		t.Fatal("operator commands changed the installation's state files")
	}
	after, err := upgrade.InspectControl(t.Context(), database)
	if err != nil || after.Applied != before.Applied || after.Pending.Phase != upgrade.Healthy || after.Maintenance || after.InstanceID != before.InstanceID || after.Floor != before.Floor {
		t.Fatalf("operator commands changed the selected release: %+v %v", after, err)
	}
}

// A secret that the scratch restore cannot open fails the target's proof after
// the source was frozen and before anything else was written.
func unattendedTargetFailsBeforeWritingAndSourceResumes(t *testing.T, live store.Config, directory string, identities []releaseidentity.Identity, children []string, fixture unattendedChildFixture, runChild func(int) error, images unattendedPreviousImage) {
	t.Helper()
	database := upgrade.Config{Engine: releaseidentity.SQLite, Path: live.Path}
	journalPath := filepath.Join(directory, "operation.json")
	control := func() upgrade.State {
		state, err := upgrade.InspectControl(t.Context(), database)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	inspect := func(index int) securitymaintenance.Observation {
		fixture.Target, fixture.Inspect = fixture.Releases[index], filepath.Join(t.TempDir(), "inspect.json")
		raw, err := json.Marshal(fixture)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "child.json")
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(t.Context(), children[index], "-test.run=^TestUnattendedCoordinatorChild$", "-test.timeout=90s")
		command.Env = append(os.Environ(), "HIKYO_UNATTENDED_TEST_CHILD="+path)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("inspect child: %s", output)
		}
		var observed securitymaintenance.Observation
		raw, err = os.ReadFile(fixture.Inspect)
		if err != nil || json.Unmarshal(raw, &observed) != nil {
			t.Fatal("unreadable inspection", err)
		}
		return observed
	}
	sqlDB, err := sql.Open("sqlite", store.SQLiteDSN(live.Path))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	mutate := func(statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := sqlDB.ExecContext(t.Context(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	mutate(`INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('org_drill','Drill',TRUE,'{}','2026-09-05T00:00:00Z')`,
		`INSERT INTO projects (id,org_id,name,created_at) VALUES ('prj_drill','org_drill','Drill','2026-09-05T00:00:00Z')`,
		`INSERT INTO environments (id,org_id,project_id,name,note,created_at,display_order) VALUES ('env_drill','org_drill','prj_drill','drill','','2026-09-05T00:00:00Z',0)`,
		`INSERT INTO keys (id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,created_at) VALUES ('key_drill','org_drill','prj_drill','DRILL_SECRET','','secret','',FALSE,'','{}','none','none','2026-09-05T00:00:00Z')`,
		`INSERT INTO principals (id,kind,created_at) VALUES ('usr_drill','human','2026-09-05T00:00:00Z')`,
		`INSERT INTO value_entries (id,org_id,project_id,environment_id,key_id,ciphertext,updated_at,updated_by) VALUES ('val_drill','org_drill','prj_drill','env_drill','key_drill',x'0102030405','2026-09-05T00:00:00Z','usr_drill')`)
	before := control()

	if err := runChild(1); err == nil {
		t.Fatal("a stored secret the restore cannot open passed the proof")
	}
	frozen := control()
	if frozen.Pending.Phase != upgrade.BackupPreparing || !frozen.Maintenance || frozen.Generation != before.Generation || frozen.Applied != before.Applied || frozen.SchemaDigest != before.SchemaDigest {
		t.Fatalf("the failed proof left something other than the fenced source: %+v", frozen.Pending)
	}
	journal, err := readAutomaticJournal(journalPath)
	if err != nil || journal == nil || journal.Phase != "preparing" || journal.Aborted == "" {
		t.Fatalf("the target did not record that it stopped before writing: %+v %v", journal, err)
	}
	if aborted := inspect(1); !aborted.AbortedBeforeMutation || aborted.Ready || aborted.Identity != identities[0] || aborted.Generation != before.Generation {
		t.Fatalf("the coordinator would not learn the source is untouched: %+v", aborted)
	}
	// The failed attempt's encrypted backup and restore scratch are gone with it.
	if copies := attemptCopies(t, directory); len(copies) != 0 {
		t.Fatalf("the failed attempt left %v on the state volume", copies)
	}
	// A restart finds the marker and parks. Retrying could cross "write-intent"
	// before the coordinator puts the source back, leaving the Deployment on the target.
	if parked := runChild(1); parked == nil || !strings.Contains(parked.Error(), ErrPreparationAborted.Error()) {
		t.Fatalf("a target holding its own abort marker did not park: %v", parked)
	}
	if again, err := readAutomaticJournal(journalPath); err != nil || again == nil || again.Phase != "preparing" || again.Aborted == "" || control().Pending.Phase != upgrade.BackupPreparing || len(attemptCopies(t, directory)) != 0 {
		t.Fatalf("the parked target changed durable state: %+v %v", again, err)
	}

	// Only the journal's own source image may resume: another image stays refused.
	elsewhere := *journal
	elsewhere.Source.Identity = releaseidentity.Source{Release: identities[1]}
	if err := writeAutomaticJournal(journalPath, &elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := runChild(0); err == nil || !strings.Contains(err.Error(), "requires its original exact image") || control().Pending.Phase != upgrade.BackupPreparing {
		t.Fatalf("an image that is not the journal's source resumed: %v", err)
	}
	// "write-intent" is written before the first step that can start a migration.
	// A marker left over from before it can neither release the source nor be read
	// by the coordinator.
	mutated := *journal
	mutated.Phase = "write-intent"
	if err := writeAutomaticJournal(journalPath, &mutated); err != nil {
		t.Fatal(err)
	}
	if err := runChild(0); err == nil || !strings.Contains(err.Error(), "requires its original exact image") || control().Pending.Phase != upgrade.BackupPreparing {
		t.Fatalf("a journal past preparing released the source: %v", err)
	}
	if inspect(1).AbortedBeforeMutation {
		t.Fatal("a marker from a run that went on to write was believed")
	}
	// A third image recorded a newer release and trust list. A target that was killed
	// while it prepared still tries again, and the source still resumes.
	killed := *journal
	killed.Aborted = ""
	image, record := images.state(t)
	overtaken := record
	overtaken.Newest = identities[1].Sequence + 1
	if err := errors.Join(writeAutomaticJournal(journalPath, &killed), overtaken.write(images.record)); err != nil {
		t.Fatal(err)
	}
	// The security coordinator staged this target. The bundle that the target downloads
	// itself holds only the target.
	complete := fixture.Releases[1].BundleDirectory
	alone := filepath.Join(t.TempDir(), "bundle")
	if err := os.CopyFS(alone, os.DirFS(complete)); err != nil {
		t.Fatal(err)
	}
	var index upgradebundle.Index
	raw, err := os.ReadFile(filepath.Join(alone, "index.json"))
	if err != nil || json.Unmarshal(raw, &index) != nil {
		t.Fatal("unreadable bundle index", err)
	}
	index.Releases = slices.DeleteFunc(index.Releases, func(entry upgradebundle.ReleaseEntry) bool {
		return entry.ManifestSHA256 != identities[1].ManifestSHA256
	})
	observed, err := securityControlObservation(control())
	if err != nil {
		t.Fatal(err)
	}
	observed.Engine = releaseidentity.SQLite
	stage := securityImageStage{Format: securityStageFormat, Target: fixture.Releases[1], Source: observed, Route: journal.Route, Executables: slices.Clone(fixture.Releases)}
	stagePath := filepath.Join(directory, "security-stage.json")
	if err := errors.Join(os.WriteFile(filepath.Join(alone, "index.json"), mustJSON(t, index), 0600), os.WriteFile(stagePath, mustJSON(t, stage), 0600)); err != nil {
		t.Fatal(err)
	}
	fixture.Releases[1].BundleDirectory = alone
	// With a usable stage, the rest of the route comes from it, without a network.
	if err := recordUnattendedImage(directory, fixture.Releases[1]); err != nil {
		t.Fatal(err)
	}
	writeStage := func(stage securityImageStage) {
		t.Helper()
		if err := os.WriteFile(stagePath, mustJSON(t, stage), 0600); err != nil {
			t.Fatal(err)
		}
	}
	incomplete := stage
	incomplete.Executables = stage.Executables[1:]
	writeStage(incomplete)
	*images.offline = true
	if err := images.start(1); err == nil || !strings.Contains(strings.Join(strings.Fields(err.Error()), " "), "security route requires an unstaged release authenticate the installed release "+identities[0].Version+": release source unreachable") {
		t.Fatalf("an incomplete stage without a network: %v", err)
	}
	writeStage(stage)
	if err := images.start(1); err == nil || !strings.Contains(err.Error(), "stored secret readability proof failed") {
		t.Fatalf("the staged target without a network: %v", err)
	}
	*images.offline = false
	if err := errors.Join(recordUnattendedImage(directory, image), writeAutomaticJournal(journalPath, &killed)); err != nil {
		t.Fatal(err)
	}
	// With the older list in the staged bundle too, or without all its releases, the route
	// is found again, and it has to be the staged one.
	incomplete.Route = releaseidentity.Hash([]byte("another route"))
	writeStage(incomplete)
	*images.staleList = true
	if err := images.start(1); err == nil || !strings.Contains(err.Error(), "cached security route differs from staged source") {
		t.Fatalf("a staged target on another route than the staged one: %v", err)
	}
	// A target that came from the staged bundle is prepared again as well. Here only its
	// own download has the whole route.
	*images.staleList = false
	incomplete.Route, incomplete.Target.BundleDirectory = stage.Route, alone
	writeStage(incomplete)
	fixture.Releases[0].BundleDirectory, fixture.Releases[1].BundleDirectory = alone, complete
	if err := images.start(1); err == nil || !strings.Contains(err.Error(), "stored secret readability proof failed") {
		t.Fatalf("a target from an incomplete staged bundle: %v", err)
	}
	fixture.Releases[0].BundleDirectory, fixture.Releases[1].BundleDirectory = complete, alone
	if err := writeAutomaticJournal(journalPath, &killed); err != nil {
		t.Fatal(err)
	}
	writeStage(stage)
	*images.staleList = true
	if err := images.start(1); err == nil || !strings.Contains(err.Error(), "stored secret readability proof failed") {
		t.Fatalf("the killed target after a third image: %v", err)
	}
	if again, err := readAutomaticJournal(journalPath); err != nil || again == nil || again.Phase != "preparing" || again.Aborted == "" {
		t.Fatalf("the killed target did not try again: %+v %v", again, err)
	}
	fixture.Releases[1].BundleDirectory = complete
	if err := os.Remove(stagePath); err != nil {
		t.Fatal(err)
	}
	// The record can be behind: this one is of an image that is not installed. Then only
	// the journal names the source, and only when the database agrees.
	if err := recordUnattendedImage(directory, fixture.Releases[1]); err != nil {
		t.Fatal(err)
	}
	finished := *journal
	finished.Phase, finished.Aborted = "complete", ""
	for _, other := range []*automaticJournal{&finished, &elsewhere} {
		if err := writeAutomaticJournal(journalPath, other); err != nil {
			t.Fatal(err)
		}
		if image, keep, err := installedUnattendedImage(t.Context(), &fixture.Config, directory); err != nil || keep {
			t.Fatalf("a %q journal named an image that is not installed: %+v %t %v", other.Phase, image, keep, err)
		}
	}
	// Once the target may have written, the journal alone names the source: between two
	// steps the database names neither that nor the recorded image.
	source := identities[0]
	source.ManifestSHA256 = releaseidentity.Hash([]byte("a source that the database does not name"))
	for _, phase := range []string{"write-intent", "schema-applied", "hop-healthy", "restore-required"} {
		begun := *journal
		begun.Phase, begun.Aborted, begun.Source.Identity = phase, "", releaseidentity.Source{Release: source}
		if err := writeAutomaticJournal(journalPath, &begun); err != nil {
			t.Fatal(err)
		}
		if image, keep, err := installedUnattendedImage(t.Context(), &fixture.Config, directory); err != nil || !keep || image.Identity != source {
			t.Fatalf("a %q journal did not name its source: %+v %t %v", phase, image, keep, err)
		}
	}
	if err := writeAutomaticJournal(journalPath, journal); err != nil {
		t.Fatal(err)
	}
	// The source records itself before it clears the journal, so a stop in between never
	// leaves an installation that nothing names.
	reason := filepath.Join(directory, "preparation-abandoned.json")
	if err := os.Mkdir(reason, 0700); err != nil {
		t.Fatal(err)
	}
	if err := images.start(0); err == nil {
		t.Fatal("the source resumed without recording why")
	}
	if image, _ := images.state(t); image.Identity != identities[0] {
		t.Fatalf("the interrupted source did not record itself: %+v", image)
	}
	if err := os.Remove(reason); err != nil {
		t.Fatal(err)
	}
	if err := images.start(0); err != nil {
		t.Fatalf("the source did not resume: %v", err)
	}
	*images.staleList = false
	if err := record.write(images.record); err != nil {
		t.Fatal(err)
	}
	if resumed := control(); resumed.Pending.Phase != upgrade.Healthy || resumed.Maintenance || resumed.Pending.Preparation != nil || resumed.Generation != before.Generation || resumed.Applied != before.Applied {
		t.Fatalf("the source is still frozen: %+v", resumed.Pending)
	}
	if _, err := os.Stat(journalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the unfinished journal was not cleared: %v", err)
	}
	if _, err := readUnattendedPrivate(reason); err != nil {
		t.Fatalf("the reason was not recorded: %v", err)
	}
	if observed := inspect(0); observed.AbortedBeforeMutation || !observed.Ready || observed.Identity != identities[0] {
		t.Fatalf("the resumed source is not observed as an ordinary healthy release: %+v", observed)
	}
	mutate(`DELETE FROM value_entries`, `DELETE FROM keys`, `DELETE FROM environments`, `DELETE FROM projects`, `DELETE FROM orgs`, `DELETE FROM principals WHERE id='usr_drill'`)
}

func attemptCopies(t *testing.T, directory string) []string {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() && (strings.HasPrefix(name, "backup-") || strings.HasPrefix(name, "evidence-") || strings.HasPrefix(name, "scratch-") || strings.HasPrefix(name, ".hikyo-upgrade-evidence-")) {
			found = append(found, name)
		}
	}
	return found
}

// The export refuses an unapplied configuration only after `sudo hikyo upgrade`
// stopped the service, or after a container wrote its journal. Both ask first; the
// name is from before the container did, and the race shards know the test by it.
func TestOnlyTheHostUpgradeAsksForAnApplyBeforeItStarts(t *testing.T) {
	source := upgradeDrillDatabase(t, store.EngineSQLite)
	database, root := backupGateConfig(source), bytes.Repeat([]byte{61}, 32)
	admission, _ := gatefixture.PrepareWithMaterial(t, database, store.MigrationsFS, "migrations/sqlite", bytes.Clone(root))
	db, err := store.Open(t.Context(), source, admission)
	if err != nil {
		t.Fatal(err)
	}
	// Every key and no value for the newest setting, as a source from before it
	// holds. Everything else about this configuration is valid.
	const at = "'2026-09-19T00:00:00Z'"
	for _, statement := range []string{
		`INSERT INTO orgs(id,name,active,metadata,created_at) VALUES('org_config','config',TRUE,'{}',` + at + `)`,
		`INSERT INTO projects(id,org_id,name,created_at) VALUES('prj_config','org_config','self',` + at + `)`,
		`INSERT INTO environments(id,org_id,project_id,name,note,created_at,display_order) VALUES('env_config','org_config','prj_config','runtime','',` + at + `,0)`,
		`INSERT INTO project_schema_revisions VALUES('org_config','prj_config',1)`,
		`INSERT INTO snapshots(id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at) VALUES('applied','org_config','prj_config','env_config',1,1,'operator',` + at + `)`,
	} {
		drillExec(t, db, statement)
	}
	for _, key := range storedProjection(t).Catalogue {
		drillExec(t, db, `INSERT INTO keys(id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,created_at) VALUES($1,'org_config','prj_config',$1,'',$2,'',FALSE,'',$3,'none','none',`+at+`)`, key.Name, key.Classification, key.Declaration)
	}
	keys, err := crypto.LoadKeyring(t.Context(), &keyring.Store{DB: db}, bytes.Clone(root))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keys.ForProject(t.Context(), "org_config", "prj_config"); err != nil {
		t.Fatal(err)
	}
	drillExec(t, db, `INSERT INTO self_config_binding(id,owner_instance_id,adoption_key,adopted_by,org_id,project_id,environment_id,schema_version,migration_version,generation,desired_revision,desired_snapshot_id,incarnation,created_at,updated_at) SELECT 1,instance_id,'adoption','operator','org_config','prj_config','env_config',1,5,1,1,'applied',incarnation,`+at+`,`+at+` FROM upgrade_control`)
	host := func() error {
		return requireAutomaticCustodyMatchesPolicy(t.Context(), devConfig(t), database, bytes.Clone(root), "")
	}
	container := func() error {
		return requireUnattendedCustodyMatchesPolicy(t.Context(), devConfig(t), database, bytes.Clone(root), "")
	}
	// The stored policy is empty and the environment's is hybrid, which staging must not use.
	staging := bootstrapConfig(t, hybridRecipients(t, 1)[0])
	staging.Store.Path = source.Path
	staging.RootKeyFile = filepath.Join(t.TempDir(), "root-key")
	if err := os.WriteFile(staging.RootKeyFile, []byte(hex.EncodeToString(root)), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := upgrade.InspectControl(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vault, err := upgradecustody.CreateLocal(filepath.Join(directory, "custody"), bytes.Clone(root), state.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	vault.Close()
	stage := func() error {
		return requireStagedCustodyMatchesPolicy(t.Context(), staging, directory, state.InstanceID)
	}
	if err := errors.Join(host(), container(), stage()); err != nil {
		t.Fatalf("an applied configuration was refused: %v", err)
	}
	drillExec(t, db, `INSERT INTO snapshots(id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at) VALUES('ahead','org_config','prj_config','env_config',2,1,'operator',`+at+`)`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for name, check := range map[string]func() error{"host": host, "container": container, "staged": stage} {
		if err := check(); err == nil || !strings.Contains(err.Error(), "has a published revision awaiting Apply") {
			t.Fatalf("%s upgrade: %v, want a refusal", name, err)
		}
	}
}
