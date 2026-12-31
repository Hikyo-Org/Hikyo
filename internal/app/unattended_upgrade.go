package app

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/buildcompat"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/Hikyo-Org/hikyo/internal/upgradecustody"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
	"github.com/gofrs/flock"
)

type UnattendedUpgradeOptions struct {
	Progress func(string)
	// PreparedConfiguration runs outside the migration lock. It may start the
	// public maintenance listener using only authenticated effective transport.
	PreparedConfiguration func(*config.Config) error
}

type unattendedEnrollment struct {
	Format   string                   `json:"format"`
	Target   releaseidentity.Identity `json:"initial_target"`
	Instance string                   `json:"instance"`
	Operator releaseidentity.Digest   `json:"operator"`
}

type unattendedInstaller interface {
	PrepareRelease(context.Context, updatecheck.Status) (selfupdate.PreparedNightly, error)
	PrepareReleaseSource(context.Context, updatecheck.Status, releaseidentity.Identity) (selfupdate.PreparedNightly, error)
	AssembleReleaseRoute(context.Context, selfupdate.PreparedNightly, []selfupdate.PreparedNightly) (string, error)
}

// unattendedImageInstaller is what finding the running image's own release needs.
type unattendedImageInstaller interface {
	unattendedInstaller
	VerifyCachedRelease(context.Context, selfupdate.PreparedNightly, releaseidentity.SnapshotFloor) (selfupdate.PreparedNightly, error)
	RetainBundle(directory string)
}

// runningImage is what this process says about itself. Its signed release proves it.
type runningImage struct {
	claim   []byte
	version string
	sha256  releaseidentity.Digest
}

type unattendedRouteInstaller struct{ unattendedInstaller }

func (i unattendedRouteInstaller) PrepareNightlySource(ctx context.Context, status updatecheck.Status, expected releaseidentity.Identity) (selfupdate.PreparedNightly, error) {
	return i.PrepareReleaseSource(ctx, status, expected)
}
func (i unattendedRouteInstaller) AssembleNightlyRoute(ctx context.Context, target selfupdate.PreparedNightly, sources []selfupdate.PreparedNightly) (string, error) {
	return i.AssembleReleaseRoute(ctx, target, sources)
}

// RunUnattendedUpgrade prepares the exact running image before ordinary Boot.
// It never selects latest, replaces the image executable or contacts Docker.
// The caller retains cleanup until server shutdown to serialize replacements
// sharing the installation's persistent upgrade directory.
func RunUnattendedUpgrade(ctx context.Context, cfg *config.Config, options UnattendedUpgradeOptions) (cleanup func() error, err error) {
	cleanup = func() error { return nil }
	if !cfg.Upgrade.Unattended {
		return cleanup, nil
	}
	if cfg.Dev || cfg.HA || !cfg.AutoMigrate || cfg.ConfigRolloutEnrollment != "" || !filepath.IsAbs(cfg.Upgrade.StateDirectory) {
		return cleanup, errors.New("unattended upgrades require a signed singleton with persistent custody and automatic migrations")
	}
	if err := crypto.HardenProcess(); err != nil {
		return cleanup, err
	}
	claim, declaration, err := buildcompat.Current()
	if err != nil {
		return cleanup, err
	}
	pinned, err := buildcompat.ProductionTrust()
	if err != nil {
		return cleanup, err
	}
	log := Logger(cfg.Dev)
	root, err := resolveRootKey(cfg, log)
	if err != nil {
		return cleanup, err
	}
	defer crypto.Zero(root)
	log.Info("unattended upgrade: checking the running release before serving", "version", declaration.Version)
	if options.Progress != nil {
		options.Progress("preparing")
	}
	directory := filepath.Join(cfg.Upgrade.StateDirectory, "unattended")
	if err := os.Mkdir(directory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return cleanup, err
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return cleanup, errors.New("unattended state directory must be a private real directory")
	}
	lock := flock.New(filepath.Join(directory, "coordinator.lock"))
	held, err := lock.TryLockContext(ctx, 100*time.Millisecond)
	if err != nil {
		return cleanup, err
	}
	if !held {
		return cleanup, errors.New("unattended coordinator lock unavailable")
	}
	cleanup = lock.Unlock
	installer, err := newSecurityImageInstaller(downloadCache(directory), pinned, releasetrust.ReleaseTrustSettings(cfg.ReleaseTrust))
	if err != nil {
		return cleanup, err
	}
	client, err := updatecheck.NewHTTPClient(60 * time.Second)
	if err != nil {
		return cleanup, err
	}
	executable, err := os.Executable()
	if err != nil {
		return cleanup, err
	}
	digest, err := fileDigest(executable)
	if err != nil {
		return cleanup, err
	}
	running := runningImage{claim: claim, version: declaration.Version, sha256: releaseidentity.Digest(strings.TrimPrefix(digest, "sha256:"))}
	return cleanup, runUnattendedImage(ctx, cfg, options, directory, root, pinned, running, installer, updatecheck.NewGitHubSource(client))
}

// runUnattendedImage finds the signed release of the running image, upgrades the
// installation to it when needed, and then records the image as the installed one.
func runUnattendedImage(ctx context.Context, cfg *config.Config, options UnattendedUpgradeOptions, directory string, root []byte, pinned releasetrust.PinnedTrust, running runningImage, installer unattendedImageInstaller, source automaticReleaseSource) error {
	log := Logger(cfg.Dev)
	// Before the download, which already removes other bundles.
	installed, keep, err := installedUnattendedImage(ctx, cfg, directory)
	if err != nil {
		return err
	}
	if keep {
		installer.RetainBundle(installed.BundleDirectory)
	}
	journal, err := readAutomaticJournal(filepath.Join(directory, "operation.json"))
	if err != nil {
		return err
	}
	// Also at "complete": a target from before the record came first can have left it on the source.
	if journal != nil {
		installer.RetainBundle(journal.Runtime.BundleDirectory)
	}
	recorded, err := readUnattendedImage(directory)
	target, cached := selfupdate.PreparedNightly{}, false
	if err == nil {
		target, cached = cachedUnattendedImage(ctx, cfg, recorded, running.claim, pinned, installer)
	}
	// The record stays on the installed image until this one is admitted, but the
	// source may not start after "write-intent". So the target of an unfinished
	// upgrade starts again from what its journal names, without a download. While
	// it is "preparing" the source may start, so the target asks for the current
	// revocations first, unless it was aborted: then it only idles.
	if !cached && journal != nil && (journal.Phase != "preparing" || journal.Aborted != "") {
		target, cached = cachedUnattendedImage(ctx, cfg, selfupdate.PreparedNightly{
			Identity:        journal.Target,
			Directory:       selfupdate.CachedReleaseDirectory(downloadCache(directory), journal.Target),
			BundleDirectory: journal.Runtime.BundleDirectory,
		}, running.claim, pinned, installer)
	}
	if !cached {
		target, cached = cachedSecurityStageImage(ctx, cfg, directory, running.claim, pinned, installer)
	}
	if !cached {
		log.Info("unattended upgrade: downloading and verifying the signed release of the running image; the server starts after this", "version", running.version)
		release, err := source.ReleaseByVersion(ctx, running.version)
		if err != nil {
			return err
		}
		channel := updatecheck.ChannelStable
		if release.Prerelease {
			channel = updatecheck.ChannelNightly
		}
		status := updatecheck.Status{Available: true, Channel: channel, LatestVersion: release.Version, Prerelease: release.Prerelease, Immutable: release.Immutable, Assets: release.Assets, URL: release.URL}
		// Another image may have recorded a newer release since. As on the host path, that
		// does not stop the installed release or the exact target of an unfinished upgrade or
		// first start; they are verified again under the current release trust.
		switch {
		case journal != nil && journal.Phase != "complete" && journal.Target.Version == running.version:
			target, err = installer.PrepareReleaseSource(ctx, status, journal.Target)
		case keep && installed.Identity.Version == running.version:
			target, err = installer.PrepareReleaseSource(ctx, status, installed.Identity)
		default:
			target, err = installer.PrepareRelease(ctx, status)
		}
		if err != nil {
			return err
		}
	}
	bundle, err := upgradebundle.Load(ctx, target.BundleDirectory, pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		return err
	}
	node, err := bundle.MatchBuild(running.claim)
	if err != nil || node.Identity() != target.Identity {
		return errors.New("downloaded release differs from exact running image")
	}
	if err := buildcompat.Verify(node); err != nil {
		return err
	}
	if running.sha256 != target.BinarySHA256 {
		return errors.New("running image payload differs from authenticated release executable")
	}
	if !cached && !keep {
		if err := recordUnattendedImage(directory, target); err != nil {
			return err
		}
	}
	log.Info("unattended upgrade: running image matches its signed release; preparing the database", "version", running.version)
	if err := runPreparedUnattended(ctx, cfg, options, directory, root, pinned, installer, source, target); err != nil {
		return err
	}
	target.BundleDirectory = cfg.Upgrade.BundleDirectory
	return recordUnattendedImage(directory, target)
}

// recordUnattendedImage persists the exact admitted image and its bundle. Operator
// commands in the same container read it back (ResolveUnattendedOperator).
func recordUnattendedImage(directory string, target selfupdate.PreparedNightly) error {
	raw, err := json.Marshal(target, jsonwire.Stable)
	if err != nil {
		return err
	}
	return writeAutomaticFile(filepath.Join(directory, "image.json"), raw, 0600)
}

func runPreparedUnattended(ctx context.Context, cfg *config.Config, options UnattendedUpgradeOptions, directory string, root []byte, pinned releasetrust.PinnedTrust, installer unattendedInstaller, source automaticReleaseSource, target selfupdate.PreparedNightly) error {
	// A rollback is rewriting the live database. Before anything reads or writes
	// it, a restarted target idles until the coordinator replaces it, exactly as
	// after an abort: the database may not exist yet, and a retry could race the restore.
	rolling, err := readAutomaticJournal(filepath.Join(directory, "operation.json"))
	if err != nil {
		return err
	}
	if rolling != nil && rolling.Phase == "rolling-back" && rolling.Target == target.Identity {
		return fmt.Errorf("%w: rolling back to the fenced snapshot", ErrPreparationAborted)
	}
	database := upgrade.Config{Engine: releaseidentity.Engine(cfg.Store.Engine), Path: cfg.Store.Path, DSN: cfg.Store.DSN}
	state, stateErr := upgrade.InspectControl(ctx, database)
	if stateErr != nil && !errors.Is(stateErr, upgrade.ErrAbsent) {
		return stateErr
	}
	path := filepath.Join(directory, "enrollment.json")
	enrollment, enrolled, err := readUnattendedEnrollment(directory)
	if err != nil {
		return err
	}
	custody := filepath.Join(directory, "custody")
	publicPath := filepath.Join(directory, "operator.pub")
	cfg.Upgrade.BundleDirectory, cfg.Upgrade.OperatorPublicKeyFile = target.BundleDirectory, publicPath
	cfg.Upgrade.TargetManifestSHA256 = string(target.Identity.ManifestSHA256)
	if !enrolled {
		if stateErr == nil {
			return errors.New("existing installation is not enrolled for unattended upgrades; explicit enrollment is required")
		}
		empty := releaseidentity.MigrationManifest{Engine: database.Engine, Entries: []releaseidentity.Migration{}}
		inspection, err := upgrade.Inspect(ctx, database, empty)
		if err != nil || inspection.Genesis != releaseidentity.FreshGenesisV1 {
			return errors.New("unattended enrollment requires a fresh database; legacy adoption is unsupported")
		}
		// Before the first write: a refused input then leaves nothing behind that
		// ties the operator to this image.
		if err := checkCandidateConfiguration(ctx, cfg, nil, nil); err != nil {
			return fmt.Errorf("configuration refused; correct it and start again: %w", err)
		}
		if cfg.Store.Engine == config.EnginePostgres {
			_, cleanup, err := prepareUnattendedScratch(ctx, cfg, directory, inspection.CatalogDigest)
			if err != nil {
				return err
			}
			if err := cleanup(); err != nil {
				return err
			}
		}
		public, err := upgradecustody.PrepareLocalEnrollment(custody, root)
		if err != nil {
			return err
		}
		if err := writeAutomaticFile(publicPath, public, 0644); err != nil {
			return err
		}
		enrollment = unattendedEnrollment{Format: "hikyo.unattended-enrollment/v1", Target: target.Identity, Operator: releaseidentity.Hash(public)}
		if err := writeUnattendedEnrollment(path, enrollment); err != nil {
			return err
		}
	}
	public, err := backupreceipt.ReadPublicArtifact(publicPath, 1<<20)
	if err != nil || releaseidentity.Hash(public) != enrollment.Operator {
		return errors.New("unattended operator pin differs from enrolled custody")
	}
	if enrollment.Instance == "" {
		if enrollment.Target != target.Identity {
			// Only for this enrollment's own datastore; another one keeps the refusal below.
			if stateErr == nil && upgradegate.NeverStarted(state) && state.Pending.Phase == upgrade.RestoreRequired && state.Pending.Target == enrollment.Target {
				return upgradegate.ErrNeverStarted
			}
			return errors.New("unfinished fresh enrollment requires its original exact image")
		}
		if stateErr == nil && (state.Generation != 1 || state.Pending.RouteSource.Genesis != releaseidentity.FreshGenesisV1 || state.Pending.Target != target.Identity || state.Pending.Invalidated) {
			return errors.New("existing database does not match unfinished fresh enrollment")
		}
		booted, err := databaseGate(ctx, cfg, root, upgradegate.Boot)
		if err != nil {
			return err
		}
		vault, err := upgradecustody.BindLocalEnrollment(custody, root, booted.State.InstanceID, public)
		if err != nil {
			return err
		}
		vault.Close()
		enrollment.Instance = booted.State.InstanceID
		return writeUnattendedEnrollment(path, enrollment)
	}
	if stateErr != nil || state.InstanceID != enrollment.Instance {
		return errors.New("unattended enrollment differs from installed database")
	}
	vault, err := upgradecustody.OpenLocal(custody, root, state.InstanceID)
	if err != nil {
		return err
	}
	defer vault.Close()
	journalPath := filepath.Join(directory, "operation.json")
	previous, err := readAutomaticJournal(journalPath)
	if err != nil {
		return err
	}
	restored := restoreUnfinished(state, previous)
	if restored || previous != nil && (previous.Phase == "restore-required" || state.Pending.Phase == upgrade.RestoreRequired) {
		refusal := fmt.Errorf("%w: the upgrade failed. Keep this database and the upgrade state directory. %s", upgradegate.ErrRestoreRequired, containerRestoreAdvice)
		if restored {
			refusal = restoredRefusal(state, directory)
		}
		if previous != nil && state.Maintenance && options.PreparedConfiguration != nil {
			applyUnattendedEvidence(cfg, previous.Runtime)
			refusal = errors.Join(refusal, prepareUnattendedMaintenance(ctx, cfg, root, options))
		}
		return refusal
	}
	if previous != nil && previous.Phase != "complete" && previous.Target != target.Identity {
		if !previous.sourceIs(target.Identity) || !previous.preparationNeverWrote(state, stateErr) {
			return errors.New("unfinished unattended upgrade requires its original exact image")
		}
		// Without the journal only the record names the installed image.
		if err := recordUnattendedImage(directory, target); err != nil {
			return err
		}
		return abandonUnstartedPreparation(ctx, cfg, root, directory, journalPath, previous, state)
	}
	if previous != nil && previous.Phase == "preparing" && previous.Aborted != "" && previous.Target == target.Identity {
		// The stale marker survives a process restart. Retrying here would race the
		// coordinator's restore of the source: if this run crossed "write-intent" first,
		// the source image would refuse to start.
		applyUnattendedEvidence(cfg, previous.Runtime)
		var maintenanceErr error
		if state.Maintenance && options.PreparedConfiguration != nil {
			maintenanceErr = prepareUnattendedMaintenance(ctx, cfg, root, options)
		}
		return errors.Join(fmt.Errorf("%w: %s", ErrPreparationAborted, previous.Aborted), maintenanceErr)
	}
	previous.readSavedRoute(ctx, journalPath)
	var route automaticRoute
	if images, ok := installer.(unattendedImageInstaller); ok {
		var staged bool
		route, staged, err = preparedSecurityImageRoute(ctx, cfg, directory, pinned, images, source, target, previous)
		if err != nil {
			return err
		}
		if !staged {
			route, err = discoverReleaseRoute(ctx, cfg, unattendedRouteInstaller{installer}, source, target, pinned, automaticStore{database}, database.Engine, previous, true)
		}
	} else {
		route, err = discoverReleaseRoute(ctx, cfg, unattendedRouteInstaller{installer}, source, target, pinned, automaticStore{database}, database.Engine, previous, true)
	}
	if err != nil {
		return err
	}
	cfg.Upgrade.BundleDirectory = route.Directory
	if len(route.Plan.Steps()) == 0 {
		return nil
	}
	// As on the host path: a journal that names another route cannot carry this one through
	// the gate. A "preparing" journal is planned afresh, so a replaced bridge differs here.
	if previous != nil && previous.Phase != "complete" && previous.Route != route.Plan.Digest() {
		return errors.New("unfinished upgrade route differs from current authenticated evidence")
	}
	if err := preflightUnattendedRoute(ctx, route); err != nil {
		return err
	}
	// Refuse before ANY state is written, and only where this run would export:
	// the journal pins the target image, so a refusal after it would leave the
	// previous image unable to start ("requires its original exact image"). A
	// source already frozen for backup (backup-preparing) cannot be undone here
	// and is the one case that keeps refusing; see the operator guide.
	exports := (state.Pending.Phase == upgrade.Healthy && !state.Maintenance || state.Pending.Phase == upgrade.BackupPreparing) &&
		(previous == nil || previous.Phase == "complete" || previous.Phase == "preparing" || state.Pending.Phase == upgrade.BackupPreparing)
	if exports {
		if err := requireUnattendedCustodyMatchesPolicy(ctx, cfg, database, root, vault.Recipient()); err != nil {
			return err
		}
	}
	journal := previous
	if journal == nil || journal.Phase == "complete" {
		manifest, err := route.Plan.SourceManifest(database.Engine)
		if err != nil {
			return err
		}
		if err := saveOperationRoute(journalPath, route.Plan); err != nil {
			return err
		}
		// The record must exist before the journal that names the completed run's backup is replaced.
		if previous != nil {
			if err := retainLastBackup(directory, previous.Runtime); err != nil {
				return err
			}
		}
		journal = &automaticJournal{Format: containerJournalFormat, Phase: "preparing", Target: target.Identity, Source: upgradecompat.InstalledSource{Identity: route.Plan.Source(), Migrations: manifest, SchemaSHA256: route.Plan.SourceSchemaDigest()}, Instance: state.InstanceID, Route: route.Plan.Digest(), Runtime: hostupgrade.RuntimeEvidence{BundleDirectory: route.Directory, OperatorPublicKey: publicPath, TargetManifest: string(target.Identity.ManifestSHA256)}}
		if err := writeAutomaticJournal(journalPath, journal); err != nil {
			return err
		}
	} else {
		journal.Runtime.BundleDirectory = route.Directory
	}
	preparedTransport := false
	if state.Pending.Phase == upgrade.Healthy || state.Pending.Phase == upgrade.BackupPreparing {
		if journal.Phase == "preparing" || state.Pending.Phase == upgrade.BackupPreparing {
			// Before "write-intent" only the backup fence reached the live database.
			abort := func(cause error) error { return abortUnattendedPreparation(journalPath, journal, cause) }
			// A failed sweep must not turn into a failed preparation.
			if err := sweepUnattendedAttempts(directory, journal); err != nil {
				slog.Warn("could not remove earlier unattended preparation copies", "err", err)
			}
			scratch, cleanupScratch, err := prepareUnattendedScratch(ctx, cfg, directory, route.Plan.SourceSchemaDigest())
			if err != nil {
				return abort(err)
			}
			defer cleanupScratch()
			request, closeRequest, err := upgradeRequest(ctx, cfg, root, upgradegate.PrepareBackup)
			if err != nil {
				return abort(err)
			}
			defer closeRequest()
			var preparedConfig *config.Config
			request.CheckConfiguration = func(ctx context.Context, projection *upgrade.CandidateConfiguration, values map[string]string) error {
				var err error
				preparedConfig, err = resolveCandidateConfiguration(ctx, cfg, projection, values)
				if err != nil {
					return err
				}
				// The effective managed policy, compared before the gate fences the
				// source and so before any export. Only runs that export reach here,
				// so a start with nothing pending still boots under a hybrid policy.
				return requireCustodyMatchesBackupPolicy(preparedConfig.BackupRecipients, vault.Recipient())
			}
			// A rollback must be able to rebuild the schema; learn that before the fence.
			if err := upgrade.PreflightPostgresRollback(ctx, database); err != nil {
				return abort(err)
			}
			if _, err := upgradegate.Run(ctx, request); err != nil {
				return abort(err)
			}
			if options.PreparedConfiguration != nil && preparedConfig != nil {
				if err := options.PreparedConfiguration(preparedConfig); err != nil {
					return abort(err)
				}
			}
			preparedTransport = true
			// A retry on a frozen source makes fresh bounded proof, including
			// after an earlier attestation expired while the container was down.
			if err := prepareUnattendedEvidence(ctx, cfg, options, directory, route, vault, journal, scratch); err != nil {
				return abort(err)
			}
			// Output saved for an earlier operation must not be named for this one.
			if err := os.Remove(filepath.Join(directory, migrationErrorFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return abort(err)
			}
			journal.Phase, journal.Aborted = "write-intent", ""
			if err := writeAutomaticJournal(journalPath, journal); err != nil {
				return err
			}
			// The journal now names the replacement, so the completed run's backup can go.
			if err := errors.Join(retainLastBackup(directory, journal.Runtime), sweepUnattendedAttempts(directory, journal)); err != nil {
				slog.Warn("could not remove the earlier backup", "err", err)
			}
			applyUnattendedEvidence(cfg, journal.Runtime)
			if _, err := databaseGate(ctx, cfg, root, upgradegate.PrepareRoute); err != nil {
				return err
			}
		}
	}
	applyUnattendedEvidence(cfg, journal.Runtime)
	if !preparedTransport && state.Maintenance && options.PreparedConfiguration != nil {
		if err := prepareUnattendedMaintenance(ctx, cfg, root, options); err != nil {
			return err
		}
	}
	host := &unattendedProcessHost{cfg: cfg, root: root, directory: directory, target: target, options: options}
	defer host.FenceAndStop(context.Background())
	staged := make(map[releaseidentity.Identity]string)
	for identity, prepared := range route.Executables {
		staged[identity] = prepared.BinaryPath
	}
	return applyAutomaticRoute(ctx, host, automaticStore{database}, route, staged, journal, journalPath, io.Discard)
}

// Every selected executable must understand the platform bundle before the
// coordinator creates recovery scratch or changes durable source admission.
func preflightUnattendedRoute(ctx context.Context, route automaticRoute) error {
	for _, step := range route.Plan.Steps() {
		prepared, ok := route.Executables[step.Target]
		if !ok || prepared.Identity != step.Target || prepared.BinaryPath == "" || prepared.BinarySHA256.Validate() != nil {
			return errors.New("authenticated route executable is missing or mismatched")
		}
		digest, err := fileDigest(prepared.BinaryPath)
		if err != nil || strings.TrimPrefix(digest, "sha256:") != string(prepared.BinarySHA256) {
			return errors.New("candidate executable differs from authenticated payload")
		}
		if err := checkAutomaticBundleFormat(ctx, prepared.BinaryPath); err != nil {
			return fmt.Errorf("release %s cannot use the platform bundle: %w", step.Target.Version, err)
		}
	}
	return nil
}

func writeUnattendedEnrollment(path string, enrollment unattendedEnrollment) error {
	raw, err := json.Marshal(enrollment, jsonwire.Stable)
	if err != nil {
		return err
	}
	return writeAutomaticFile(path, raw, 0600)
}

// readUnattendedEnrollment reports an absent enrollment as not enrolled. Any
// other unreadable or malformed record is an error, never a fresh start.
func readUnattendedEnrollment(directory string) (enrollment unattendedEnrollment, enrolled bool, err error) {
	raw, err := readUnattendedPrivate(filepath.Join(directory, "enrollment.json"))
	if errors.Is(err, os.ErrNotExist) {
		return enrollment, false, nil
	}
	if err != nil {
		return enrollment, false, err
	}
	if definitions.DecodeStrict(raw, &enrollment) != nil || enrollment.Format != "hikyo.unattended-enrollment/v1" || enrollment.Target.Validate() != nil || enrollment.Operator.Validate() != nil {
		return unattendedEnrollment{}, false, errors.New("invalid unattended enrollment")
	}
	return enrollment, true, nil
}

func readUnattendedPrivate(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 1<<20 {
		return nil, errors.New("invalid private unattended state artifact")
	}
	return os.ReadFile(path)
}

// readUnattendedImage returns the image record this installation's server wrote
// after its last admitted start (or the one seeded for it).
func readUnattendedImage(directory string) (selfupdate.PreparedNightly, error) {
	var prepared selfupdate.PreparedNightly
	raw, err := readUnattendedPrivate(filepath.Join(directory, "image.json"))
	if err != nil {
		return prepared, err
	}
	if definitions.DecodeStrict(raw, &prepared) != nil || prepared.Identity.Validate() != nil || prepared.BinarySHA256.Validate() != nil {
		return selfupdate.PreparedNightly{}, errors.New("invalid unattended image record")
	}
	return prepared, nil
}

// installedUnattendedImage returns the image that runs this installation, or whose first
// start is unfinished, when that is known. A new image leaves that record and bundle
// alone until it was admitted itself. When the new one refuses to upgrade, the installed
// image starts from them. It downloads its exact release again when strict release trust
// refuses the older trust list in that bundle, or when only the journal of the next
// target still names it.
//
// The database decides, not the record: an image from before this rule recorded
// itself before it was admitted. Only a restore, or an upgrade that began to write,
// leaves the record in charge (installedImageStays). Without this installation's own database the image
// cannot go on, so it stops before anything is recorded. Only the security
// coordinator may be replacing that database, and its journal names the image that
// it puts back.
func installedUnattendedImage(ctx context.Context, cfg *config.Config, directory string) (selfupdate.PreparedNightly, bool, error) {
	image, err := readUnattendedImage(directory)
	if err != nil {
		return image, false, nil
	}
	enrollment, enrolled, err := readUnattendedEnrollment(directory)
	if err != nil {
		return image, false, err
	}
	if !enrolled {
		return image, false, nil
	}
	// Only its exact image can finish a first start.
	if enrollment.Instance == "" {
		return image, enrollment.Target == image.Identity, nil
	}
	journal, err := readAutomaticJournal(filepath.Join(directory, "operation.json"))
	if err != nil {
		return image, false, err
	}
	if journal != nil && journal.Phase == "rolling-back" {
		return image, journal.sourceIs(image.Identity), nil
	}
	state, err := upgrade.InspectControl(ctx, upgrade.Config{Engine: releaseidentity.Engine(cfg.Store.Engine), Path: cfg.Store.Path, DSN: cfg.Store.DSN})
	if err != nil {
		return image, false, fmt.Errorf("read the database of this unattended installation: %w", err)
	}
	if state.InstanceID != enrollment.Instance {
		return image, false, errors.New("unattended enrollment differs from installed database")
	}
	if installedImageStays(state, journal, image.Identity) {
		return image, true, nil
	}
	// A target from before the record came first can have left it behind. The journal still names the
	// installed image: as its target, or as the source of the next upgrade.
	if journal != nil && journal.Phase == "complete" && state.Applied == (releaseidentity.Source{Release: journal.Target}) {
		return selfupdate.PreparedNightly{Identity: journal.Target, BundleDirectory: journal.Runtime.BundleDirectory}, true, nil
	}
	if journal != nil && journal.Phase != "complete" && journal.Source.Identity.IsRelease() && (journal.Phase != "preparing" || state.Applied == journal.Source.Identity) {
		return selfupdate.PreparedNightly{Identity: journal.Source.Identity.Release}, true, nil
	}
	return image, false, nil
}

// installedImageStays also holds in the middle of an upgrade of several steps and of
// a restore: the database then names another release, but only this image can restore
// or prove, and the target has not finished. A "preparing" journal has not changed the
// applied release, so without a restore the database alone decides there.
func installedImageStays(state upgrade.State, journal *automaticJournal, image releaseidentity.Identity) bool {
	return state.Applied == (releaseidentity.Source{Release: image}) || restoreUnfinished(state, journal) || journal != nil && journal.Phase != "complete" && journal.Phase != "preparing" && journal.sourceIs(image)
}

// cachedUnattendedImage reports whether prepared is the running image. prepared
// comes from a state file and is only a hint: the signed release proves it again.
func cachedUnattendedImage(ctx context.Context, cfg *config.Config, prepared selfupdate.PreparedNightly, claim []byte, pinned releasetrust.PinnedTrust, installer unattendedImageInstaller) (selfupdate.PreparedNightly, bool) {
	floor := releaseidentity.SnapshotFloor{}
	state, err := upgrade.InspectControl(ctx, upgrade.Config{Engine: releaseidentity.Engine(cfg.Store.Engine), Path: cfg.Store.Path, DSN: cfg.Store.DSN})
	if err == nil {
		floor = state.Floor
	} else if !errors.Is(err, upgrade.ErrAbsent) {
		return prepared, false
	}
	bundle, err := upgradebundle.Load(ctx, prepared.BundleDirectory, pinned, floor)
	if err != nil {
		return prepared, false
	}
	node, err := bundle.MatchBuild(claim)
	if err != nil || node.Identity() != prepared.Identity || buildcompat.Verify(node) != nil {
		return prepared, false
	}
	verified, err := installer.VerifyCachedRelease(ctx, prepared, floor)
	return verified, err == nil
}

func applyUnattendedEvidence(cfg *config.Config, evidence hostupgrade.RuntimeEvidence) {
	cfg.Upgrade.BundleDirectory, cfg.Upgrade.OperatorPublicKeyFile = evidence.BundleDirectory, evidence.OperatorPublicKey
	cfg.Upgrade.EvidenceDirectory, cfg.Upgrade.CiphertextPath = evidence.EvidenceDirectory, evidence.CiphertextPath
	cfg.Upgrade.TargetManifestSHA256 = evidence.TargetManifest
	cfg.Upgrade.LegacyWritersStopped = false
}

func prepareUnattendedMaintenance(ctx context.Context, cfg *config.Config, root []byte, options UnattendedUpgradeOptions) error {
	request, closeRequest, err := upgradeRequest(ctx, cfg, root, upgradegate.MaintenanceConfiguration)
	if err != nil {
		return err
	}
	defer closeRequest()
	var preparedConfig *config.Config
	request.CheckConfiguration = func(ctx context.Context, projection *upgrade.CandidateConfiguration, values map[string]string) error {
		var err error
		preparedConfig, err = resolveCandidateConfiguration(ctx, cfg, projection, values)
		return err
	}
	if _, err := upgradegate.Run(ctx, request); errors.Is(err, upgradegate.ErrNoSavedConfiguration) {
		// Without the listener the restart can still resume or name the way back.
		Logger(cfg.Dev).Info("unattended upgrade: no saved configuration; continuing without the maintenance page")
		return nil
	} else if err != nil {
		return err
	}
	if preparedConfig == nil {
		return errors.New("maintenance transport configuration unavailable")
	}
	return options.PreparedConfiguration(preparedConfig)
}

func (j *automaticJournal) sourceIs(running releaseidentity.Identity) bool {
	return j.Source.Identity == (releaseidentity.Source{Release: running})
}

// preparationNeverWrote holds only while the journal is still "preparing" and the
// control row is the untouched source, fenced for this journal's route or not
// fenced at all. "write-intent" is written before the first step that can start a
// migration, so any later journal phase or control phase never qualifies.
func (j *automaticJournal) preparationNeverWrote(state upgrade.State, stateErr error) bool {
	if stateErr != nil || j.Phase != "preparing" || state.Pending == nil || state.Pending.Invalidated || state.Applied != j.Source.Identity || state.InstanceID != j.Instance || state.SchemaDigest != j.Source.SchemaSHA256 {
		return false
	}
	if digest, err := j.Source.Migrations.Digest(); err != nil || digest != state.MigrationDigest {
		return false
	}
	switch state.Pending.Phase {
	case upgrade.Healthy:
		return !state.Maintenance
	case upgrade.BackupPreparing:
		return state.Pending.Preparation != nil && state.Pending.Preparation.Target == j.Target && state.Pending.Preparation.RouteDigest == j.Route
	}
	return false
}

// ErrPreparationAborted marks a target whose journal says it stopped before the
// live database was written. The process stays up and idle, so the coordinator can
// ask it and put the source back; a retry here could cross "write-intent" first.
var ErrPreparationAborted = errors.New("unattended preparation aborted before the live database was written")

// abortUnattendedPreparation lets the coordinator see that this target stopped
// before the live database was written. A journal past "preparing" is left alone.
func abortUnattendedPreparation(path string, journal *automaticJournal, cause error) error {
	if journal.Phase != "preparing" {
		return cause
	}
	journal.Aborted = strings.ToValidUTF8(cause.Error()[:min(len(cause.Error()), 512)], "")
	if err := writeAutomaticJournal(path, journal); err != nil {
		return errors.Join(cause, err)
	}
	// A journal at "preparing" references none of this attempt's copies.
	return errors.Join(cause, ErrPreparationAborted, sweepUnattendedAttempts(filepath.Dir(path), journal))
}

// recordAbandonedPreparation keeps the reason beside the journal it replaces.
func recordAbandonedPreparation(directory, reason string, journal *automaticJournal) error {
	raw, err := json.Marshal(struct {
		Format  string            `json:"format"`
		Reason  string            `json:"reason"`
		Journal *automaticJournal `json:"journal"`
	}{"hikyo.unattended-abandoned/v1", reason, journal}, jsonwire.Stable)
	if err != nil {
		return err
	}
	return writeAutomaticFile(filepath.Join(directory, "preparation-abandoned.json"), raw, 0600)
}

// abandonUnstartedPreparation is the source image's exit from a target that never
// wrote the live database. The reason is kept beside the journal it replaces. The
// fence is lifted under the gate's own lock and compare-and-swap, so a state that
// moved since it was read refuses instead of being released.
func abandonUnstartedPreparation(ctx context.Context, cfg *config.Config, root []byte, directory, journalPath string, previous *automaticJournal, state upgrade.State) error {
	if err := recordAbandonedPreparation(directory, "the source image resumed after its target ended before the live database was written", previous); err != nil {
		return err
	}
	if state.Pending.Phase == upgrade.BackupPreparing {
		if _, err := databaseGate(ctx, cfg, root, upgradegate.ReleasePreparation); err != nil {
			return err
		}
	}
	if err := restoreAutomaticUnstartedJournal(journalPath, nil); err != nil {
		return err
	}
	// The source is already free to serve, so a leftover copy only costs disk.
	if err := sweepUnattendedAttempts(directory, nil); err != nil {
		slog.Warn("could not remove the abandoned preparation's copies", "err", err)
	}
	return nil
}
