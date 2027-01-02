//go:build darwin || linux

package app

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gofrs/flock"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/Hikyo-Org/hikyo/internal/upgradecustody"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// The packaged test reaches only some of these states (restoreProveChild).
func TestRestoreUnfinishedStates(t *testing.T) {
	image, newer := preparationIdentity("1.0.0", 1), preparationIdentity("1.2.0", 3)
	between := releaseidentity.Source{Release: preparationIdentity("1.1.0", 2)}
	journal := func(phase string) *automaticJournal {
		return &automaticJournal{Phase: phase, Target: newer, Source: upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: image}}}
	}
	another := journal("write-intent")
	another.Source.Identity = between
	for name, test := range map[string]struct {
		phase                            upgrade.Phase
		invalidated, serving             bool
		journal                          *automaticJournal
		unproved, unfinished, imageStays bool
	}{
		"restored":                             {phase: upgrade.RestoreRequired, invalidated: true, unproved: true, unfinished: true, imageStays: true},
		"restored after an upgrade failed":     {phase: upgrade.RestoreRequired, invalidated: true, journal: journal("write-intent"), unproved: true, unfinished: true, imageStays: true},
		"restored after a stopped preparation": {phase: upgrade.RestoreRequired, invalidated: true, journal: journal("preparing"), unproved: true, unfinished: true, imageStays: true},
		"proof accepted":                       {phase: upgrade.Prepared, unfinished: true, imageStays: true},
		"proof writes the schema":              {phase: upgrade.SchemaWriteStarted, journal: journal("complete"), unfinished: true, imageStays: true},
		"proof wrote the schema":               {phase: upgrade.SchemaApplied, journal: journal("complete"), unfinished: true, imageStays: true},
		"proof failed its health check":        {phase: upgrade.RestoreRequired, journal: journal("complete"), unfinished: true, imageStays: true},
		"second step of an unfinished upgrade": {phase: upgrade.SchemaWriteStarted, journal: journal("write-intent"), imageStays: true},
		"preparation on another database":      {phase: upgrade.Healthy, serving: true, journal: journal("preparing")},
		"upgrade makes its backup":             {phase: upgrade.BackupPreparing},
		"failed upgrade":                       {phase: upgrade.RestoreRequired, journal: journal("write-intent"), imageStays: true},
		"unfinished upgrade of another image":  {phase: upgrade.SchemaWriteStarted, journal: another},
		"running after a finished upgrade":     {phase: upgrade.Healthy, serving: true, journal: journal("complete")},
		"running":                              {phase: upgrade.Healthy, serving: true},
	} {
		t.Run(name, func(t *testing.T) {
			state := upgrade.State{Maintenance: !test.serving, Applied: between, Pending: &upgrade.Operation{Phase: test.phase, Invalidated: test.invalidated}}
			if unproved, unfinished, stays := restoredUnproved(state), restoreUnfinished(state, test.journal), installedImageStays(state, test.journal, image); unproved != test.unproved || unfinished != test.unfinished || stays != test.imageStays {
				t.Fatalf("unproved = %t, unfinished = %t, image stays = %t", unproved, unfinished, stays)
			}
		})
	}
	if err := runRestoreProve(t.Context(), &config.Config{}, []string{"prove", "--from"}, io.Discard); err == nil || !strings.Contains(err.Error(), "takes no arguments") {
		t.Fatalf("restore prove with an argument: %v", err)
	}
	if err := runRestoreProve(t.Context(), &config.Config{}, []string{"prove"}, io.Discard); err == nil || !strings.Contains(err.Error(), "a manual installation signs the evidence with its own operator key") {
		t.Fatalf("restore prove on a manual installation: %v", err)
	}
}

// lockProbe notes whether the coordinator lock was free when a command wrote to it.
type lockProbe struct {
	bytes.Buffer
	path string
	free bool
}

func (p *lockProbe) Write(raw []byte) (int, error) {
	lock := flock.New(p.path)
	if held, err := lock.TryLock(); err != nil || held {
		p.free = true
		_ = lock.Unlock()
	}
	return p.Buffer.Write(raw)
}

func TestRequireOneStep(t *testing.T) {
	applied := releaseidentity.Source{Release: preparationIdentity("0.9.0", 1)}
	for hops, want := range map[int]string{1: "", 2: "the backup is from release 0.9.0, which release 1.1.0 cannot upgrade in one step"} {
		route, _, _, _ := automaticApplyFixture(t, hops)
		steps := route.Plan.Steps()
		got := ""
		if err := requireOneStep(route.Plan, applied, steps[len(steps)-1].Target); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%d steps: %q, want %q", hops, got, want)
		}
	}
}

// restoreProveChild restores a backup in an unattended container (#2394), on a copy
// of the installation's state and an empty database. It runs in a binary linked to
// the signed release claim. "restore-previous" is the image before an upgrade that
// failed: it makes the backup. "restore-older" is the newer image with that backup.
func restoreProveChild(t *testing.T, fixture unattendedChildFixture, executable string) {
	t.Helper()
	ctx, live := t.Context(), fixture.Config
	// Custody refuses a path through a symbolic link, and macOS keeps its temporary
	// directory behind one.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(base, "state")
	if output, err := exec.CommandContext(ctx, "cp", "-a", live.Upgrade.StateDirectory, copied).CombinedOutput(); err != nil {
		t.Fatalf("copy the state directory: %v %s", err, output)
	}
	directory := filepath.Join(copied, "unattended")
	// The copy gets a scratch database of its own.
	if err := os.Remove(filepath.Join(directory, "scratch-ownership.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	// Its records name the original directory, and a path outside the copy keeps nothing.
	for _, name := range []string{"operation.json", retainedBackupFile} {
		path := filepath.Join(directory, name)
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), live.Upgrade.StateDirectory, copied)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	live.Upgrade.StateDirectory = copied
	journalPath := filepath.Join(directory, "operation.json")
	start := func(cfg config.Config) error {
		installer := unattendedFixtureInstaller{fixture.Releases}
		if err := runPreparedUnattended(ctx, &cfg, UnattendedUpgradeOptions{PreparedConfiguration: func(*config.Config) error { return nil }}, directory, fixture.Root, fixture.Pinned, installer, installer, fixture.Target); err != nil {
			return err
		}
		_, err := databaseGate(ctx, &cfg, fixture.Root, upgradegate.Boot)
		return err
	}
	upgradeBackup := []string{"evidence-failed", "backup-failed"}
	archive := filepath.Join(fixture.Config.Upgrade.StateDirectory, "older-backup.age")
	state, err := upgrade.InspectControl(ctx, backupGateConfig(storeConfig(&live)))
	if err != nil {
		t.Fatal(err)
	}
	vault, err := upgradecustody.OpenLocal(filepath.Join(directory, "custody"), fixture.Root, state.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	if fixture.Operator == "restore-previous" {
		digest, err := fileDigest(executable)
		if err != nil {
			t.Fatal(err)
		}
		image := fixture.Target
		image.BinarySHA256 = releaseidentity.Digest(strings.TrimPrefix(digest, "sha256:"))
		if err := recordUnattendedImage(directory, image); err != nil {
			t.Fatal(err)
		}
		source := live
		if err := resolveUnattendedOperator(ctx, &source, executable, false); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(runRestoreExport(t, &source, "export", vault.Recipient()), archive); err != nil {
			t.Fatal(err)
		}
		// The newer image stopped after it began to write, and only its journal names
		// the backup that it made.
		for _, name := range upgradeBackup {
			if err := os.Mkdir(filepath.Join(directory, name), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		journal := &automaticJournal{Format: containerJournalFormat, Phase: "write-intent", Target: fixture.Releases[1].Identity, Instance: state.InstanceID, Route: releaseidentity.Hash([]byte("route")),
			Source:  upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: fixture.Target.Identity}, Migrations: releaseidentity.MigrationManifest{Engine: releaseidentity.Engine(live.Store.Engine), Entries: []releaseidentity.Migration{}}, SchemaSHA256: releaseidentity.Hash([]byte("schema"))},
			Runtime: hostupgrade.RuntimeEvidence{BundleDirectory: fixture.Target.BundleDirectory, EvidenceDirectory: filepath.Join(directory, upgradeBackup[0]), CiphertextPath: filepath.Join(directory, upgradeBackup[1], "archive.age")}}
		if err := writeAutomaticJournal(journalPath, journal); err != nil {
			t.Fatal(err)
		}
	}
	identity := filepath.Join(t.TempDir(), "identity")
	if err := os.WriteFile(identity, []byte(vault.BackupUnlock().Identity), 0o600); err != nil {
		t.Fatal(err)
	}
	copies := attemptCopies(t, directory)
	engine := store.Engine(live.Store.Engine)
	target := upgradeDrillDatabase(t, engine)
	live.Store.Path, live.Store.DSN = target.Path, target.DSN
	if engine == store.EnginePostgres {
		live.Upgrade.ScratchPostgresDSN = upgradeDrillDatabase(t, engine).DSN
	}
	output := lockProbe{path: filepath.Join(directory, "coordinator.lock")}
	restoring := func(change func(*config.Config), args ...string) error {
		cfg := live
		if err := resolveUnattendedOperator(ctx, &cfg, executable, true); err != nil {
			return err
		}
		if change != nil {
			change(&cfg)
		}
		output.Reset()
		output.free = false
		return RunRestore(ctx, &cfg, testLogger(), args, &output, nil, nil)
	}
	other := live
	noDatabase := "no readable database"
	if fixture.Operator == "restore-previous" {
		noDatabase = "an unattended upgrade is unfinished"
	}
	if err := resolveUnattendedOperator(ctx, &other, executable, false); err == nil || !strings.Contains(err.Error(), noDatabase) {
		t.Fatalf("another command on an installation without a database: %v", err)
	}
	if err := restoring(nil, "prove"); err == nil || !strings.Contains(err.Error(), "run hikyo restore run first") {
		t.Fatalf("a proof without a database: %v", err)
	}
	if err := restoring(nil, "run", "--from", archive, "--identity-file", identity); err != nil {
		t.Fatalf("restore run: %v", err)
	}
	if output.free {
		t.Fatal("restore run does not hold the coordinator lock while it works")
	}
	if text := output.String(); !strings.Contains(text, "next: run hikyo restore prove") || strings.Index(text, "next: ") > strings.Index(text, "principal") {
		t.Fatalf("the proof is not named before the reconciliation: %s", text)
	}
	waiting := "run hikyo restore prove with the image of release " + fixture.Target.Identity.Version
	blocked := waiting
	if fixture.Operator == "restore-previous" {
		blocked = "run hikyo restore prove first" // the open journal answers before the database is read
	}
	other = live
	if err := resolveUnattendedOperator(ctx, &other, executable, false); err == nil || !strings.Contains(err.Error(), blocked) {
		t.Fatalf("another command before the proof: %v", err)
	}
	records := func() (found [3]string) {
		for i, name := range []string{"operation.json", retainedBackupFile} {
			raw, err := os.ReadFile(filepath.Join(directory, name))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			found[i] = string(raw)
		}
		state, err := upgrade.InspectControl(ctx, backupGateConfig(target))
		if err != nil {
			t.Fatal(err)
		}
		found[2] = string(mustJSON(t, state))
		return found
	}
	untouched := records()
	refusal := start(live)
	if !errors.Is(refusal, upgradegate.ErrRestoreRequired) || !strings.Contains(refusal.Error(), waiting) || !strings.Contains(refusal.Error(), `After a rotation, keep this database and go on as a manual installation: see "Restore an unattended container"`) {
		t.Fatalf("start on the restored database without a proof: %v", refusal)
	}
	// The maintenance page is prepared beside the refusal. No journal here fits the
	// restored database, so the second line, that error, shows that it was tried.
	if untouched[0] != "" && strings.Count(refusal.Error(), "\n") != 1 {
		t.Fatalf("start with a journal did not prepare the maintenance page: %v", refusal)
	}
	// Without evidence the gate refuses, and the restored database stays usable.
	unproved := live
	if err := resolveUnattendedOperator(ctx, &unproved, executable, true); err != nil {
		t.Fatal(err)
	}
	unproved.AutoMigrate = true
	if err := admitRestored(ctx, &unproved, fixture.Root, upgradegate.Boot, directory, nil, io.Discard); err == nil || errors.Is(err, errRestoredProofFailed) || !strings.Contains(err.Error(), "run hikyo restore prove again") || records() != untouched {
		t.Fatalf("a proof that can be tried again: %v", err)
	}
	if _, stays, err := installedUnattendedImage(ctx, &live, directory); err != nil || !stays {
		t.Fatalf("another image may replace the one that can prove the restore: %t %v", stays, err)
	}
	_, hybrid, err := backup.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	err = restoring(func(cfg *config.Config) {
		cfg.ManagedInputs = maps.Clone(cfg.ManagedInputs)
		if cfg.ManagedInputs == nil {
			cfg.ManagedInputs = map[string]string{}
		}
		cfg.ManagedInputs["HIKYO_BACKUP_RECIPIENTS"], cfg.BackupDir = hybrid, t.TempDir()
	}, "prove")
	if !errors.Is(err, ErrHybridPolicyClassicalCustody) || !strings.Contains(err.Error(), `restore it as a manual installation, see "Restore an unattended container"`) || !slices.Equal(attemptCopies(t, directory), copies) || records() != untouched {
		t.Fatalf("a classical proof under a hybrid backup policy: %v", err)
	}
	rotated := filepath.Join(t.TempDir(), "rotated.pub")
	if err := os.WriteFile(rotated, trustfixture.New(t).PrimaryPublic, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoring(func(cfg *config.Config) { cfg.Upgrade.OperatorPublicKeyFile = rotated }, "prove"); !errors.Is(err, upgradegate.ErrOperatorKeyDiffers) || !strings.Contains(err.Error(), `go on as a manual installation, see "Restore an unattended container"`) || records() != untouched {
		t.Fatalf("a proof with another operator key than the vault's: %v", err)
	}
	custodyPath := filepath.Join(live.Upgrade.StateDirectory, "operator-custody.json")
	custody, err := os.ReadFile(custodyPath)
	if err != nil {
		t.Fatal(err)
	}
	raised := regexp.MustCompile(`"epoch_floor":\d+`).ReplaceAll(custody, []byte(`"epoch_floor":1000000`))
	if err := os.WriteFile(custodyPath, raised, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoring(nil, "prove"); !errors.Is(err, upgradegate.ErrBeforeOperatorRotation) || records() != untouched {
		t.Fatalf("a proof of a restore from before a rotation: %v", err)
	}
	if err := os.WriteFile(custodyPath, custody, 0o600); err != nil {
		t.Fatal(err)
	}
	if fixture.Operator == "restore-previous" {
		// Only the journal names the backup of the failed upgrade until it is recorded.
		retained := filepath.Join(directory, retainedBackupFile)
		saved, savedErr := os.ReadFile(retained)
		if err := errors.Join(os.RemoveAll(retained), os.Mkdir(retained, 0o700)); err != nil {
			t.Fatal(err)
		}
		if err := restoring(nil, "prove"); err == nil {
			t.Fatal("a proof that could not record the backup of the failed upgrade went on")
		}
		if journal, err := readAutomaticJournal(journalPath); err != nil || journal == nil || !journal.namesBackup() {
			t.Fatalf("the backup of the failed upgrade has no record: %+v %v", journal, err)
		}
		if err := os.Remove(retained); err != nil {
			t.Fatal(err)
		}
		if savedErr == nil {
			if err := os.WriteFile(retained, saved, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	server := flock.New(filepath.Join(directory, "coordinator.lock"))
	if held, err := server.TryLock(); err != nil || !held {
		t.Fatal(held, err)
	}
	if err := restoring(nil, "prove"); err == nil || !strings.Contains(err.Error(), "stop the server container first") || records() != untouched {
		t.Fatalf("a proof next to a running server: %v", err)
	}
	if err := restoring(nil, "run", "--from", archive, "--identity-file", identity); err == nil || !strings.Contains(err.Error(), "stop the server container first") {
		t.Fatalf("a restore next to a running server: %v", err)
	}
	if err := server.Unlock(); err != nil {
		t.Fatal(err)
	}
	// The process stops after the gate accepted the evidence. Migrate mode ends
	// there, before the health check.
	interrupted := live
	if err := resolveUnattendedOperator(ctx, &interrupted, executable, true); err != nil {
		t.Fatal(err)
	}
	if err := proveRestore(ctx, &interrupted, io.Discard, upgradegate.Migrate); err != nil {
		t.Fatalf("first half of the proof: %v", err)
	}
	if err := start(live); !errors.Is(err, upgradegate.ErrRestoreRequired) || !strings.Contains(err.Error(), waiting) {
		t.Fatalf("start after an interrupted proof: %v", err)
	}
	if engine == store.EngineSQLite {
		failed := live
		failed.Store.Path = filepath.Join(t.TempDir(), "failed.db")
		if output, err := exec.CommandContext(ctx, "cp", target.Path, failed.Store.Path).CombinedOutput(); err != nil {
			t.Fatalf("copy the database: %v %s", err, output)
		}
		database := backupGateConfig(storeConfig(&failed))
		if err := upgrade.WithLock(ctx, database, func(session *upgrade.Session) error {
			state, err := upgrade.InspectControl(ctx, database)
			if err != nil {
				return err
			}
			_, err = session.Advance(ctx, state, upgrade.RestoreRequired)
			return err
		}); err != nil {
			t.Fatalf("fail the health check: %v", err)
		}
		if err := start(failed); !errors.Is(err, upgradegate.ErrRestoreRequired) || !strings.Contains(err.Error(), "the proof of this restored database failed") || strings.Contains(err.Error(), waiting) {
			t.Fatalf("start after a proof that failed: %v", err)
		}
		if err := resolveUnattendedOperator(ctx, new(failed), executable, false); err == nil || !strings.Contains(err.Error(), "the proof of this restored database failed") {
			t.Fatalf("another command after a proof that failed: %v", err)
		}
		if err := restoring(func(cfg *config.Config) { cfg.Store.Path = failed.Store.Path }, "prove"); !errors.Is(err, errRestoredProofFailed) {
			t.Fatalf("a proof after one that failed: %v", err)
		}
		if err := admitRestored(ctx, &failed, fixture.Root, upgradegate.Boot, directory, nil, io.Discard); !errors.Is(err, errRestoredProofFailed) {
			t.Fatalf("a proof that the gate ended: %v", err)
		}
		// With an open journal the same database is the live one of a failed upgrade.
		failedUpgrade := &automaticJournal{Format: containerJournalFormat, Phase: "restore-required", Target: fixture.Target.Identity, Instance: state.InstanceID, Route: releaseidentity.Hash([]byte("route")),
			Source: upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: fixture.Target.Identity}, Migrations: releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{}}, SchemaSHA256: releaseidentity.Hash([]byte("schema"))}}
		saved, readErr := os.ReadFile(journalPath)
		if err := writeAutomaticJournal(journalPath, failedUpgrade); err != nil {
			t.Fatal(err)
		}
		if err := restoring(func(cfg *config.Config) { cfg.Store.Path = failed.Store.Path }, "prove"); err == nil || !strings.Contains(err.Error(), "no backup was restored into it. Keep it") {
			t.Fatalf("a proof on the database of a failed upgrade: %v", err)
		}
		if err := start(failed); !errors.Is(err, upgradegate.ErrRestoreRequired) || strings.Contains(err.Error(), "hikyo restore prove") || !strings.Contains(err.Error(), "Keep this database") {
			t.Fatalf("start on the database of a failed upgrade: %v", err)
		}
		// An upgrade that stopped half way is not a restore either.
		failedUpgrade.Phase = "write-intent"
		if err := writeAutomaticJournal(journalPath, failedUpgrade); err != nil {
			t.Fatal(err)
		}
		if err := restoring(nil, "prove"); err == nil || !strings.Contains(err.Error(), "does not wait for a proof after a restore") {
			t.Fatalf("a proof during an unfinished upgrade: %v", err)
		}
		if errors.Is(readErr, os.ErrNotExist) {
			err = os.Remove(journalPath)
		} else {
			err = os.WriteFile(journalPath, saved, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := restoring(nil, "prove"); err != nil {
		t.Fatalf("restore prove: %v", err)
	}
	if output.Len() == 0 || output.free {
		t.Fatalf("restore prove does not hold the coordinator lock while it works: %q", output.String())
	}
	if err := start(live); err != nil {
		t.Fatalf("start after the proof: %v", err)
	}
	admitted, err := upgrade.InspectControl(ctx, backupGateConfig(target))
	if err != nil || admitted.InstanceID != state.InstanceID || admitted.Applied.Release != fixture.Target.Identity || requireHealthyAdmittedState(admitted) != nil {
		t.Fatalf("restored installation: %+v %v", admitted, err)
	}
	if err := restoring(nil, "prove"); err == nil || !strings.Contains(err.Error(), "does not wait for a proof") {
		t.Fatalf("a second proof: %v", err)
	}
	if err := resolveUnattendedOperator(ctx, &live, executable, false); err != nil {
		t.Fatalf("other commands after the restore: %v", err)
	}
	if journal, err := readAutomaticJournal(journalPath); err != nil || journal != nil && journal.Phase != "complete" {
		t.Fatalf("the failed upgrade is still open: %+v %v", journal, err)
	}
	if left := attemptCopies(t, directory); !slices.Equal(left, copies) {
		t.Fatalf("backups after the proof = %v, want %v", left, copies)
	}
}
