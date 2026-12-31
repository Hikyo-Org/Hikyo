package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/gofrs/flock"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/Hikyo-Org/hikyo/internal/upgradecustody"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// restoredUnproved reports a database that `restore run` wrote and that no
// evidence has admitted since. An operator key rotation leaves the same state.
func restoredUnproved(state upgrade.State) bool {
	return state.Maintenance && state.Pending != nil && state.Pending.Invalidated && state.Pending.Phase == upgrade.RestoreRequired
}

// restoreUnfinished reports a database between `restore run` and the end of its
// proof. An upgrade in one of the later phases has a journal that is not complete.
func restoreUnfinished(state upgrade.State, journal *automaticJournal) bool {
	if restoredUnproved(state) {
		return true
	}
	if !state.Maintenance || state.Pending == nil || state.Pending.Invalidated || (journal != nil && journal.Phase != "complete") {
		return false
	}
	switch state.Pending.Phase {
	case upgrade.Prepared, upgrade.SchemaWriteStarted, upgrade.SchemaApplied, upgrade.RestoreRequired:
		return true
	}
	return false
}

// restoredRefusal says which command a restored database waits for. Only the recorded
// image can run it, and another one may have been started.
func restoredRefusal(state upgrade.State, directory string) error {
	image := "the image that was installed"
	if recorded, err := readUnattendedImage(directory); err == nil {
		image = "the image of release " + recorded.Identity.Version
	}
	if state.Pending.Phase == upgrade.RestoreRequired && !state.Pending.Invalidated {
		return fmt.Errorf("%w: the proof of this restored database failed. Stop this container, put an empty database in its place, and run hikyo restore run and hikyo restore prove again with %s", upgradegate.ErrRestoreRequired, image)
	}
	return fmt.Errorf("%w: this database was restored from a backup, or its operator key was rotated. After a restore, stop this container, run hikyo restore prove with %s, then start that image. After a rotation, keep this database and go on as a manual installation: see \"Restore an unattended container\" in the guide Backup and restore", upgradegate.ErrRestoreRequired, image)
}

// errRestoredProofFailed is the end of a restored database: the gate recorded it.
var errRestoredProofFailed = errors.New("the proof of this restored database failed, so it cannot be used any more; put an empty database in its place and run hikyo restore run")

// lockUnattended keeps the server and the security coordinator out while a restore
// command works, and refuses a rollback that began before the lock was held.
func lockUnattended(cfg *config.Config) (*automaticJournal, func(), error) {
	directory := filepath.Join(cfg.Upgrade.StateDirectory, "unattended")
	lock := flock.New(filepath.Join(directory, "coordinator.lock"))
	if held, err := lock.TryLock(); err != nil || !held {
		return nil, nil, errors.Join(err, errors.New("another process uses the upgrade state; stop the server container first"))
	}
	release := func() { _ = lock.Unlock() }
	journal, err := readAutomaticJournal(filepath.Join(directory, "operation.json"))
	if err == nil {
		err = refuseRollingBack(journal)
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	return journal, release, nil
}

func refuseRollingBack(journal *automaticJournal) error {
	if journal != nil && journal.Phase == "rolling-back" {
		return fmt.Errorf("an unattended upgrade is unfinished (phase %q); let the security coordinator finish its rollback first", journal.Phase)
	}
	return nil
}

// requireOneStep refuses a backup that the proof cannot bring to this release: a
// signed proof covers one release after the restored one.
func requireOneStep(plan upgradecompat.Plan, applied releaseidentity.Source, installed releaseidentity.Identity) error {
	if steps := plan.Steps(); len(steps) > 0 && steps[0].Target != installed {
		return fmt.Errorf("the backup is from release %s, which release %s cannot upgrade in one step", applied.Release.Version, installed.Version)
	}
	return nil
}

func runRestoreProve(ctx context.Context, cfg *config.Config, args []string, stderr io.Writer) error {
	if len(args) > 1 {
		return errors.New("hikyo restore prove takes no arguments")
	}
	return proveRestore(ctx, cfg, stderr, upgradegate.Boot)
}

// proveRestore lets an unattended installation start on the database that
// `restore run` wrote. It does what the operator of a manual installation does by
// hand: a new backup, a restore of it into a scratch database, and evidence signed
// with the operator key, which only the custody vault holds here. The gate checks
// that evidence as it always does. The server never does this by itself.
func proveRestore(ctx context.Context, cfg *config.Config, stderr io.Writer, mode upgradegate.Mode) error {
	if !cfg.Upgrade.Unattended {
		return errors.New("hikyo restore prove is for a container with HIKYO_UPGRADE_UNATTENDED=true; a manual installation signs the evidence with its own operator key")
	}
	if err := crypto.HardenProcess(); err != nil {
		return err
	}
	directory := filepath.Join(cfg.Upgrade.StateDirectory, "unattended")
	journal, release, err := lockUnattended(cfg)
	if err != nil {
		return err
	}
	defer release()
	root, err := resolveRootKey(cfg, Logger(false))
	if err != nil {
		return err
	}
	defer crypto.Zero(root)
	database := backupGateConfig(storeConfig(cfg))
	state, err := upgrade.InspectControl(ctx, database)
	if errors.Is(err, upgrade.ErrAbsent) {
		return errors.New("there is no database yet; run hikyo restore run first")
	}
	if err != nil {
		return err
	}
	journalPath := filepath.Join(directory, "operation.json")
	admit := *cfg
	admit.AutoMigrate = true
	if state.Pending != nil && !state.Pending.Invalidated && state.Pending.Phase == upgrade.RestoreRequired {
		if journal != nil && journal.Phase != "complete" {
			return errors.New("an upgrade failed on this database, and no backup was restored into it. Keep it and the upgrade state directory. To restore a backup from `hikyo backup export`, put an empty database in its place and run hikyo restore run first; the backup that the upgrade made itself is not accepted")
		}
		return errRestoredProofFailed
	}
	if (journal == nil || journal.Phase == "complete") && requireHealthyAdmittedState(state) == nil {
		return errors.New("this database does not wait for a proof: it is admitted, and the container can start; nothing was changed")
	}
	if !restoreUnfinished(state, journal) {
		return errors.New("this database does not wait for a proof after a restore; nothing was changed")
	}
	if !restoredUnproved(state) {
		// The gate accepted the evidence and stopped. It goes on with what it recorded.
		return admitRestored(ctx, &admit, root, mode, directory, journal, stderr)
	}
	// Before the backup: the gate would refuse the vault's key only after it.
	err = withBackupOperatorCustody(ctx, cfg, func(custody *upgradegate.OperatorCustody) error { return custody.Check(state) })
	if errors.Is(err, upgradegate.ErrOperatorKeyDiffers) {
		return fmt.Errorf("the operator key was rotated to one that is not in this container's vault, so the container cannot sign; go on as a manual installation, see \"Restore an unattended container\" in the guide Backup and restore: %w", err)
	}
	if err != nil {
		return err
	}
	bundle, node, err := backupPublicBundle(ctx, cfg)
	if err != nil {
		return err
	}
	plan, err := inspectDataRecoveryPlan(ctx, database, bundle, node.Identity())
	if err != nil {
		return fmt.Errorf("the backup is from release %s: %w", state.Applied.Release.Version, err)
	}
	if err := requireOneStep(plan, state.Applied, node.Identity()); err != nil {
		return err
	}
	vault, err := upgradecustody.OpenLocal(filepath.Join(directory, "custody"), root, state.InstanceID)
	if err != nil {
		return err
	}
	defer vault.Close()
	err = upgradegate.CheckRestoredConfiguration(ctx, database, root, unattendedPolicyCheck(cfg, vault.Recipient()))
	if errors.Is(err, ErrHybridPolicyClassicalCustody) {
		return fmt.Errorf("a container cannot prove a restore under a hybrid backup policy; restore it as a manual installation, see \"Restore an unattended container\" in the guide Backup and restore: %w", err)
	}
	if err != nil {
		return err
	}
	// The restore ended the upgrade that this journal describes. Its backup stays,
	// and after a crash only this journal may name it.
	if journal != nil && journal.Phase != "complete" {
		if journal.namesBackup() {
			if err := retainLastBackup(directory, journal.Runtime); err != nil {
				return err
			}
		}
		if err := restoreAutomaticUnstartedJournal(journalPath, nil); err != nil {
			return err
		}
		journal = nil
	}
	if err := sweepUnattendedAttempts(directory, journal); err != nil {
		return err
	}
	scratch, cleanupScratch, err := prepareUnattendedScratch(ctx, cfg, directory, plan.SourceSchemaDigest())
	if err != nil {
		return err
	}
	defer func() { _ = cleanupScratch() }() // the next preparation clears what stays
	progress := func(step string) { _, _ = fmt.Fprintf(stderr, "restore prove: %s\n", step) }
	proof := &automaticJournal{}
	if err := prepareUnattendedEvidence(ctx, cfg, UnattendedUpgradeOptions{Progress: progress}, directory, automaticRoute{Plan: plan}, vault, proof, scratch); err != nil {
		return err
	}
	admit.Upgrade.EvidenceDirectory, admit.Upgrade.CiphertextPath = proof.Runtime.EvidenceDirectory, proof.Runtime.CiphertextPath
	return admitRestored(ctx, &admit, root, mode, directory, journal, stderr)
}

func admitRestored(ctx context.Context, cfg *config.Config, root []byte, mode upgradegate.Mode, directory string, journal *automaticJournal, stderr io.Writer) error {
	if _, err := databaseGate(ctx, cfg, root, mode); err != nil {
		if state, stateErr := upgrade.InspectControl(ctx, backupGateConfig(storeConfig(cfg))); stateErr == nil && state.Pending != nil && state.Pending.Phase == upgrade.RestoreRequired && !state.Pending.Invalidated {
			return errors.Join(errRestoredProofFailed, err)
		}
		return fmt.Errorf("the restored database was not admitted; remove the reason and run hikyo restore prove again, and if it stops at the same point, put an empty database in its place and run hikyo restore run: %w", err)
	}
	_, _ = fmt.Fprintln(stderr, "restore prove: the restored database is admitted; start the container")
	if err := sweepUnattendedAttempts(directory, journal); err != nil {
		return fmt.Errorf("the restored database is admitted, but the proof's own backup could not be removed: %w", err)
	}
	return nil
}
