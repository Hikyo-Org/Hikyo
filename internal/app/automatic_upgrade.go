package app

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/buildcompat"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/disclose"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/filedurability"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/securefile"
	"github.com/Hikyo-Org/hikyo/internal/securitymaintenance"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/storagehealth"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/Hikyo-Org/hikyo/internal/upgradecustody"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
	"github.com/gofrs/flock"
)

// AutomaticHandoff asks the entrypoint to run the authenticated target's own
// coordinator. The current service executable has not been changed at this point.
type AutomaticHandoff struct {
	Executable string
	Arguments  []string
}

func (e *AutomaticHandoff) Error() string {
	return "continue upgrade with the verified target coordinator"
}

type automaticJournal struct {
	Format   string                        `json:"format"`
	Phase    string                        `json:"phase"`
	Target   releaseidentity.Identity      `json:"target"`
	Source   upgradecompat.InstalledSource `json:"source"`
	Instance string                        `json:"instance"`
	Route    releaseidentity.Digest        `json:"route"`
	Hop      int                           `json:"hop"`
	Runtime  hostupgrade.RuntimeEvidence   `json:"runtime"`
	// Aborted records why preparation ended before the live database was written.
	// It is evidence for the coordinator and never permission: every reader
	// rechecks the control row and the "preparing" phase.
	Aborted string `json:"aborted,omitempty"`
	// RollbackDatabase is the database identity recorded on entering "rolling-back".
	// Only that phase carries it; the final rewrite to "preparing" drops it so the
	// source image, which does not know the field, can still read the journal.
	RollbackDatabase string `json:"rollback_database,omitempty"`

	// saved is the route hint beside the journal. It is not part of the journal, which older programs
	// read strictly.
	saved *upgradecompat.SavedRoute
}

// RunAutomaticUpgrade is the root operator entrypoint. It is deliberately
// separate from the retired remotely callable updater and server boot path.
// confirm asks a yes/no question on the operator's terminal; it is nil without one.
func RunAutomaticUpgrade(ctx context.Context, args []string, out io.Writer, readPassword func(string) (string, error), confirm func(string) (bool, error)) (err error) {
	fs := flag.NewFlagSet("hikyo upgrade", flag.ContinueOnError)
	fs.SetOutput(out)
	configuration := fs.String("config", hostupgrade.ConfigPath, "root-owned deployment configuration")
	version := fs.String("target", "", "exact stable or nightly version; default is latest signed nightly")
	releaseIdentity := fs.String("release-identity", "", "independently selected exact stable or nightly release identity JSON")
	routeSHA256 := fs.String("route-sha256", "", "exact independently staged route digest; requires --release-identity")
	eligibilityUntil := fs.String("eligibility-until", "", "verified security selection expiry (RFC3339); requires --release-identity")
	maintenancePolicyFile := fs.String("maintenance-policy-file", "", "local maintenance policy guarded through target handoff")
	maintenancePolicySHA256 := fs.String("maintenance-policy-sha256", "", "SHA-256 of the guarded local policy file bytes")
	maintenanceSource := fs.String("maintenance-source", "", "original native source and local authority guard through target handoff")
	handoff := fs.Bool("handoff", false, "continue in the independently verified target executable")
	securityRollback := fs.Bool("security-rollback", false, "roll an unfinished guarded security update back to its fenced snapshot; requires --release-identity")
	fs.Usage = func() {
		fmt.Fprintln(out, "Usage: sudo hikyo [-v|-vv|-vvv] upgrade [--target VERSION | --release-identity JSON] [--config FILE]")
		fmt.Fprintln(out, "Verbosity: -v phases, -vv artifacts and requests, -vvv timings. Diagnostics go to stderr.")
		fs.PrintDefaults()
	}
	// Armed before any parsing: the security coordinator treats an unclassified
	// exit as a possible mutation and pins the operation. Scanned from args
	// because a parse failure can precede the flag.
	sourceSupplied := slices.ContainsFunc(args, func(arg string) bool {
		name := strings.TrimLeft(arg, "-")
		return name != arg && (name == "maintenance-source" || strings.HasPrefix(name, "maintenance-source="))
	})
	maintenanceStarted := false
	defer func() {
		var handoff *AutomaticHandoff
		// maintenanceStarted is cleared again only after the source service is
		// proven serving, so an unfinished stop is never classified as a refusal.
		if sourceSupplied && err != nil && !maintenanceStarted && !errors.As(err, &handoff) {
			err = errors.Join(securitymaintenance.ErrNotStarted, err)
		}
	}()
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: sudo hikyo upgrade [--target VERSION | --release-identity JSON] [--config FILE]")
	}
	var identitySupplied, targetSupplied, routeSupplied, eligibilitySupplied, policySupplied bool
	fs.Visit(func(f *flag.Flag) {
		identitySupplied = identitySupplied || f.Name == "release-identity"
		targetSupplied = targetSupplied || f.Name == "target"
		routeSupplied = routeSupplied || f.Name == "route-sha256"
		eligibilitySupplied = eligibilitySupplied || f.Name == "eligibility-until"
		policySupplied = policySupplied || f.Name == "maintenance-policy-file" || f.Name == "maintenance-policy-sha256"
	})
	if *securityRollback && (!identitySupplied || sourceSupplied) {
		return errors.New("--security-rollback requires --release-identity and refuses --maintenance-source")
	}
	expected, err := parseAutomaticReleaseIdentity(*releaseIdentity, identitySupplied, targetSupplied)
	if err != nil {
		return err
	}
	expectedRoute, err := parseAutomaticRouteDigest(*routeSHA256, routeSupplied, expected)
	if err != nil {
		return err
	}
	eligibleUntil, err := parseAutomaticEligibility(*eligibilityUntil, eligibilitySupplied, expected)
	if err != nil {
		return err
	}
	policyFile, policyDigest, err := parseAutomaticSecurityPolicy(*maintenancePolicyFile, *maintenancePolicySHA256, policySupplied, expected)
	if err != nil {
		return err
	}
	sourceGuard, err := parseAutomaticSecuritySource(*maintenanceSource, sourceSupplied, expected)
	if err != nil {
		return err
	}
	var authorizeSource func() error
	authorizeMutation := func() error {
		return authorizeAutomaticMutation(eligibleUntil, time.Now, func() error {
			if authorizeSource != nil {
				if err := authorizeSource(); err != nil {
					return err
				}
			}
			if policyFile != "" {
				return verifySecurityPolicyFingerprint(policyFile, policyDigest)
			}
			return nil
		})
	}
	if err := requireAutomaticEligibility(eligibleUntil, time.Now()); err != nil {
		return err
	}
	defer diagnostics.Time(ctx, "automatic upgrade")()
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return errors.New("automatic upgrades require sudo hikyo upgrade on the Linux systemd server")
	}
	if err := authorizeMutation(); err != nil {
		return err
	}
	pinned, err := buildcompat.ProductionTrust()
	if err != nil {
		return err
	}
	c, err := hostupgrade.InitializeConfig(*configuration)
	if err != nil {
		return err
	}
	diagnostics.Printf(ctx, 1, "Checking deployment configuration and systemd prerequisites")
	host, err := hostupgrade.New(c)
	if err != nil {
		return err
	}
	if err := preflightNativeHost(ctx, host, c.StateDirectory); err != nil {
		return err
	}
	if err := host.PrepareDirectories(); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(c.StateDirectory, "upgrade.lock"))
	locked, err := lock.TryLock()
	if err != nil {
		return err
	}
	if !locked {
		return errors.New("another operator is already upgrading this installation")
	}
	defer func() {
		if unlockErr := lock.Unlock(); unlockErr != nil {
			unlockErr = fmt.Errorf("release operator upgrade lock: %w", unlockErr)
			// A handoff is control flow: the entrypoint must not execute it
			// after a failed unlock. Any other outcome stays visible.
			var handoff *AutomaticHandoff
			if errors.As(err, &handoff) {
				err = unlockErr
			} else {
				err = errors.Join(err, unlockErr)
			}
		}
	}()
	journalPath := filepath.Join(c.StateDirectory, "operation.json")
	previous, err := readAutomaticJournal(journalPath)
	if err != nil {
		return err
	}
	if sourceGuard != nil && previous != nil && previous.Phase != "complete" {
		return errors.Join(securitymaintenance.ErrNotStarted, errors.New("guarded native security application cannot adopt an unfinished host operation"))
	}
	if *securityRollback {
		return runNativeSecurityRollback(ctx, host, c, *configuration, journalPath, previous, expected, *handoff)
	}
	prepareSource := func(ctx context.Context, identity releaseidentity.Identity) (selfupdate.PreparedNightly, error) {
		trust, err := hostReleaseTrust(host)
		if err != nil {
			return selfupdate.PreparedNightly{}, err
		}
		installer, err := newSecurityImageInstaller(downloadCache(c.StateDirectory), pinned, trust)
		if err != nil {
			return selfupdate.PreparedNightly{}, err
		}
		installer.RetainProof(ctx, identity)
		source, err := newAutomaticReleaseSource()
		if err != nil {
			return selfupdate.PreparedNightly{}, err
		}
		return prepareExactAutomaticRelease(ctx, source, installer, identity)
	}
	if previous != nil && previous.Phase == "rolling-back" {
		return refetchNativeRollbackSource(ctx, c.StateDirectory, expected, func(ctx context.Context, identity releaseidentity.Identity) error {
			_, err := prepareSource(ctx, identity)
			return err
		}, out)
	}
	defer func() {
		var next *AutomaticHandoff
		if err == nil || sourceGuard != nil || errors.As(err, &next) {
			return
		}
		// A configuration that cannot be read is in err already, and could not start the service.
		if database, configErr := nativeDatabase(c, host.Environment()); configErr == nil {
			err = offerInstalledRelease(ctx, host, automaticStore{database}, journalPath, prepareSource, confirm, out, err)
		}
	}()
	if previous != nil && previous.Phase == "restore-required" {
		if err := authorizeMutation(); err != nil {
			return err
		}
		maintenanceStarted = true
		return errors.Join(errors.New("previous candidate failed post-write health; explicit operator recovery is required"), host.FenceAndStop(ctx))
	}
	*version, expected, err = resolveAutomaticReleaseIdentity(*version, expected, previous)
	if err != nil {
		return err
	}
	if expectedRoute != "" && previous != nil && previous.Phase != "complete" && previous.Route != expectedRoute {
		return errors.New("unfinished upgrade pins a different exact route")
	}
	cfg, err := applyConfiguration(host, sourceGuard, confirm)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(cfg.Store.Path) {
		cfg.Store.Path = filepath.Join(c.WorkingDirectory, cfg.Store.Path)
	}
	database := upgrade.Config{Engine: releaseidentity.SQLite, Path: cfg.Store.Path}
	if sourceGuard != nil {
		authorizeSource = func() error { return verifyNativeSecurityMutation(ctx, *configuration, host, database, *sourceGuard) }
		if err := authorizeMutation(); err != nil {
			return err
		}
	}
	cache := downloadCache(c.StateDirectory)
	trust := releasetrust.ReleaseTrustSettings(cfg.ReleaseTrust)
	installer, err := newSecurityImageInstaller(cache, pinned, trust)
	if err != nil {
		return err
	}
	// Reclaim abandoned work before the first download, while the operator
	// lock is held. Recovery artifacts referenced by the journal stay public.
	diagnostics.Printf(ctx, 1, "Cleaning obsolete private download artifacts in %s", cache)
	if err := reclaimDownloads(ctx, automaticStore{database}, installer, journalPath, previous, sourceGuard); err != nil {
		return err
	}
	capacity, err := storagehealth.Read(c.StateDirectory)
	if err != nil {
		return fmt.Errorf("inspect upgrade storage: %w", err)
	}
	diagnostics.Printf(ctx, 1, "Upgrade filesystem has %.0f MiB available after cleanup", float64(capacity.AvailableBytes)/(1<<20))
	if previous == nil || previous.Phase == "complete" {
		if err := host.PruneCandidates(); err != nil {
			return err
		}
		if previous != nil {
			if err := host.PrunePublic(previous.Runtime); err != nil {
				return err
			}
		}
	}
	defer func() {
		var next *AutomaticHandoff
		if err != nil && !errors.As(err, &next) {
			err = errors.Join(err, reclaimDownloads(ctx, automaticStore{database}, installer, journalPath, previous, sourceGuard))
		}
	}()
	source, err := newAutomaticReleaseSource()
	if err != nil {
		return err
	}
	target, err := prepareAutomaticTarget(ctx, source, installer, out, *version, expected, previous)
	if err != nil {
		return err
	}
	diagnostics.Printf(ctx, 1, "  Selected release %s.", target.Identity.Version)
	current, _, err := buildcompat.Current()
	if err != nil {
		return err
	}
	targetBundle, err := upgradebundle.Load(ctx, target.BundleDirectory, pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		return err
	}
	if node, matchErr := targetBundle.MatchBuild(current); matchErr != nil || node.Identity() != target.Identity {
		if *handoff {
			return errors.New("verified target binary does not match its signed compatibility declaration")
		}
		diagnostics.Printf(ctx, 1, "  Handing off to the verified %s executable; it restarts the five steps.", target.Identity.Version)
		next, err := automaticReleaseHandoffWithAuthorization(target, *configuration, expected, nativeSecurityAuthorization{Route: expectedRoute, Until: eligibleUntil, PolicyFile: policyFile, PolicySHA256: policyDigest, Source: sourceGuard})
		if err != nil {
			return err
		}
		return next
	}
	diagnostics.Printf(ctx, 1, "  Resolving the migration route from the installed release.")
	previous.readSavedRoute(ctx, journalPath)
	route, err := discoverConfirmedRoute(ctx, cfg, installer, source, target, pinned, automaticStore{database}, database.Engine, previous, expected, expectedRoute, confirm)
	if err != nil {
		return err
	}
	record := func() error { return recordUpgradeInstall(trust, targetBundle, target.Identity) }
	// Assigned once the lock is held; released only after the replacement.
	unlockInstall := noUnlock
	defer func() {
		if unlockErr := unlockInstall(); unlockErr != nil {
			err = errors.Join(err, unlockErr)
		}
	}()
	if len(route.Plan.Steps()) == 0 {
		// Also gives a host upgraded before this command recorded releases its mark.
		unlockInstall, err = lockAndRecord(trust, record)
		if err != nil {
			return err
		}
		// The service keeps its own bundle, which this run may have made too old.
		installer.RetainProof(ctx, target.Identity)
		if err := errors.Join(installer.PruneNightlyCache(ctx, target.Identity), host.PruneCandidates()); err != nil {
			return fmt.Errorf("Hikyo %s is already installed; temporary artifact cleanup failed: %w", target.Identity.Version, err)
		}
		fmt.Fprintf(out, "Hikyo %s is already installed.\n", target.Identity.Version)
		return nil
	}
	diagnostics.Printf(ctx, 1, "  Route has %d step(s). Staging the route bundle for the service.", len(route.Plan.Steps()))
	publicBundle, err := host.StagePublicBundle(route.Directory)
	if err != nil {
		return err
	}
	retainPublicBundle := false
	defer func() {
		// Journal publication can fail before rename (for example ENOSPC)
		// or after rename during directory sync. Measure its actual reference.
		if !retainPublicBundle {
			err = errors.Join(err, cleanupAutomaticUnpublishedBundle(journalPath, publicBundle))
		}
	}()
	if _, err := upgradebundle.Load(ctx, publicBundle, pinned, route.Bundle.Snapshot().Floor()); err != nil {
		return err
	}
	staged := make(map[releaseidentity.Identity]string)
	for _, step := range route.Plan.Steps() {
		prepared, ok := route.Executables[step.Target]
		if !ok {
			return errors.New("authenticated route executable is missing")
		}
		diagnostics.Printf(ctx, 1, "  Staging candidate executable %s.", step.Target.Version)
		staged[step.Target], err = host.StageCandidate(prepared.BinaryPath, string(prepared.BinarySHA256))
		if err != nil {
			return err
		}
		if err := checkAutomaticBundleFormat(ctx, staged[step.Target]); err != nil {
			return fmt.Errorf("release %s cannot use the platform bundle: %w", step.Target.Version, err)
		}
	}
	resume := previous != nil && previous.Phase != "complete" && previous.Phase != "preparing"
	journal := previous
	if !resume {
		// Assigned, not declared: the unstarted-journal defer below reads the named result.
		var vault *upgradecustody.Vault
		vault, err = openPinnedAutomaticCustody(ctx, automaticStore{database}, c, host.RuntimeUID(), func() (*upgradecustody.Vault, error) {
			return openAutomaticCustody(c, route.Instance, readPassword)
		})
		if err != nil {
			return err
		}
		defer vault.Close()
		// Before the journal, the public evidence and the service stop.
		var root []byte
		root, err = crypto.ReadRootKey(c.RootKeyFile, "")
		if err != nil {
			return err
		}
		err = requireAutomaticCustodyMatchesPolicy(ctx, cfg, database, root, vault.Recipient())
		crypto.Zero(root)
		if err != nil {
			return err
		}
		var publicKey string
		publicKey, err = host.PublishPublicEvidence("operator.pub", vault.PublicKey())
		if err != nil {
			return err
		}
		var manifest releaseidentity.MigrationManifest
		manifest, err = route.Plan.SourceManifest(database.Engine)
		if err != nil {
			return err
		}
		journal = &automaticJournal{Format: hostJournalFormat, Phase: "preparing", Target: target.Identity, Source: upgradecompat.InstalledSource{Identity: route.Plan.Source(), Migrations: manifest, SchemaSHA256: route.Plan.SourceSchemaDigest()}, Instance: route.Instance, Route: route.Plan.Digest(), Runtime: hostupgrade.RuntimeEvidence{BundleDirectory: publicBundle, OperatorPublicKey: publicKey, TargetManifest: string(target.Identity.ManifestSHA256), LegacyWritersStopped: route.Plan.Source().Genesis == releaseidentity.LegacyGenesisV1}}
		if err := saveOperationRoute(journalPath, route.Plan); err != nil {
			return err
		}
		var sourceEvidence hostupgrade.RuntimeEvidence
		sourceAttempt := false
		defer func() {
			if sourceAttempt && err != nil && !maintenanceStarted {
				err = errors.Join(err, clearNativeAttempt(journalPath, previous, c.StateDirectory))
				retainPublicBundle = false
			}
		}()
		unlockInstall, err = lockRecordAndFence(ctx, host, trust, record, func() error {
			if sourceGuard != nil {
				evidence, err := nativeSourceEvidence(host, previous)
				if err != nil {
					return err
				}
				sourceEvidence, sourceAttempt = evidence, true
				// Durable before the journal: a journal past "preparing" without it can never be rolled back.
				if err := recordNativeSource(c.StateDirectory, journal, *sourceGuard, sourceEvidence); err != nil {
					return err
				}
			}
			if err := writeAutomaticJournal(journalPath, journal); err != nil {
				return err
			}
			if sourceGuard == nil {
				// A manual upgrade must not bind to an earlier guarded attempt's kept record. Only now:
				// until its own journal replaced it, that record was still the earlier journal's.
				if err := removeNativeSourceRecord(c.StateDirectory); err != nil {
					return err
				}
			}
			retainPublicBundle = true
			_, _ = fmt.Fprintln(out, "2/5 Stopping writers and creating the encrypted backup.")
			if err := authorizeMutation(); err != nil {
				return err
			}
			maintenanceStarted = true
			return nil
		})
		if err != nil {
			return err
		}
		// Every error after the full stop leaves the durable startup fence. A
		// later command reconciles it; no old executable is silently restarted.
		// The security coordinator is the exception before any database write:
		// its refusal repeats on every run, so a stopped service would stay down.
		if err := prepareAutomaticEvidence(ctx, host, database, route, staged[target.Identity], vault, journal, out); err != nil {
			if sourceGuard == nil {
				return err
			}
			restored, restoreErr := restoreNativeSource(ctx, host, automaticStore{database}, journal, c.StateDirectory, sourceGuard.BinarySHA256, err)
			if restored {
				// Classified as a refusal: the source is serving and no database write happened.
				maintenanceStarted, retainPublicBundle = false, false
				restoreErr = errors.Join(securitymaintenance.ErrSourceRestored, restoreErr, host.PrunePublic(sourceEvidence))
			}
			return restoreErr
		}
		journal.Phase = "proved"
		if err := writeAutomaticJournal(journalPath, journal); err != nil {
			return err
		}
	} else {
		journal.Runtime.BundleDirectory = publicBundle
		unlockInstall, err = lockRecordAndFence(ctx, host, trust, record, func() error {
			if err := authorizeMutation(); err != nil {
				return err
			}
			maintenanceStarted = true
			return nil
		})
		if err != nil {
			return err
		}
	}
	retainPublicBundle = true
	if err := applyAutomaticRoute(ctx, host, automaticStore{database}, route, staged, journal, journalPath, out); err != nil {
		if sourceGuard == nil {
			return err
		}
		// This process is the target's own executable, the one that wrote the archive.
		_, _ = fmt.Fprintln(out, "The update did not complete; checking whether the database must be rolled back to the fenced snapshot.")
		served, snapshotRestored, rollbackErr := newNativeRollback(host, c, database, journalPath).run(ctx)
		if !served {
			return errors.Join(err, rollbackErr)
		}
		// The deferred journal restore and bundle cleanup above run now: the source is serving.
		maintenanceStarted, retainPublicBundle = false, false
		return errors.Join(nativeRestoredOutcome(snapshotRestored), rollbackErr, err)
	}
	if sourceGuard != nil {
		if err := removeNativeSourceRecord(c.StateDirectory); err != nil {
			return err
		}
	}
	// The installed binary and public bundle are copies; the download cache
	// and staged candidates behind them are now dead weight. Keep the target
	// nightly so an immediate rerun reports "already installed" without a
	// fresh multi-hundred-MiB download. The public bundle proves it.
	installer.RetainProof(ctx, releaseidentity.Identity{})
	if err := errors.Join(installer.PruneNightlyCache(ctx, target.Identity), host.PruneCandidates()); err != nil {
		return fmt.Errorf("Hikyo %s is upgraded and ready; temporary artifact cleanup failed: %w", target.Identity.Version, err)
	}
	fmt.Fprintf(out, "Hikyo %s is upgraded and ready. Encrypted backup retained at %s.\n", target.Identity.Version, journal.Runtime.CiphertextPath)
	return nil
}

// prepareAutomaticTarget is apart from RunAutomaticUpgrade, which only runs as
// root on Linux, so that tests reach the choice of preparation.
func prepareAutomaticTarget(ctx context.Context, source automaticReleaseSource, installer unattendedInstaller, out io.Writer, version string, expected *releaseidentity.Identity, previous *automaticJournal) (selfupdate.PreparedNightly, error) {
	if expected != nil {
		_, _ = fmt.Fprintln(out, "1/5 Verifying the selected signed release and migration route.")
		return prepareExactAutomaticRelease(ctx, source, installer, *expected)
	}
	_, _ = fmt.Fprintln(out, "1/5 Verifying the signed release and migration route.")
	status, err := selectAutomaticRelease(ctx, source, version)
	if err != nil {
		return selfupdate.PreparedNightly{}, err
	}
	if previous != nil && previous.Phase != "complete" {
		// The unfinished operation pins its exact authenticated target.
		return installer.PrepareReleaseSource(ctx, status, previous.Target)
	}
	return installer.PrepareRelease(ctx, status)
}

// discoverConfirmedRoute finds the route and settles every refusal and question
// about it, before anything is staged. Apart for the same reason as above.
func discoverConfirmedRoute(ctx context.Context, cfg *config.Config, installer unattendedInstaller, source automaticReleaseSource, target selfupdate.PreparedNightly, pinned releasetrust.PinnedTrust, database automaticInspection, engine releaseidentity.Engine, previous *automaticJournal, expected *releaseidentity.Identity, expectedRoute releaseidentity.Digest, confirm func(string) (bool, error)) (automaticRoute, error) {
	route, err := discoverReleaseRoute(ctx, cfg, unattendedRouteInstaller{installer}, source, target, pinned, database, engine, previous)
	if err != nil {
		return route, err
	}
	if err := requireAutomaticRouteDigest(route, expectedRoute); err != nil {
		return route, err
	}
	if len(route.Plan.Steps()) == 0 {
		return route, nil
	}
	if previous != nil && previous.Phase != "complete" && previous.Route != route.Plan.Digest() {
		return route, errors.New("unfinished upgrade route differs from current authenticated evidence")
	}
	// A selected exact identity and an unfinished operation were already decided.
	if expected == nil && (previous == nil || previous.Phase == "complete") {
		if err := confirmStableToNightly(route.Plan.Source(), target.Identity, confirm); err != nil {
			return route, err
		}
	}
	return route, nil
}

// confirmStableToNightly asks before a stable installation moves to a development
// build, which only a stable release with a higher version number can replace.
func confirmStableToNightly(installed releaseidentity.Source, target releaseidentity.Identity, confirm func(string) (bool, error)) error {
	if !installed.IsRelease() || installed.Release.Profile != releaseidentity.StableV1 || target.Profile != releaseidentity.NightlyV1 {
		return nil
	}
	noTerminal := errors.New("changing from a stable release to a nightly needs your answer, and nothing changed: run sudo hikyo upgrade from a terminal, or choose a stable release with --target")
	if confirm == nil {
		return noTerminal
	}
	yes, err := confirm(fmt.Sprintf("The server runs stable %s. Nightly %s is a development build. After this upgrade, you can go back to a stable release only with one that has a higher version number than the nightly. Upgrade to the nightly?", installed.Release.Version, target.Version))
	if errors.Is(err, disclose.ErrNoDestination) {
		return noTerminal
	}
	if err != nil {
		return err
	}
	if !yes {
		return errors.New("upgrade to the nightly declined: nothing changed")
	}
	return nil
}

func noUnlock() error { return nil }

// lockAndRecord excludes `hikyo update` and install.sh, then records the
// target. The caller releases the lock once the executable is replaced. On
// failure the returned unlock is a no-op, never nil: the caller has deferred it.
func lockAndRecord(settings releasetrust.ReleaseTrustSettings, record func() error) (func() error, error) {
	policy, statePath, err := upgradeInstallTrust(settings)
	if err != nil {
		return noUnlock, err
	}
	unlock, err := policy.LockInstall(statePath)
	if err != nil {
		return noUnlock, fmt.Errorf("release trust: %w", err)
	}
	if err := record(); err != nil {
		return noUnlock, errors.Join(err, unlock())
	}
	return unlock, nil
}

// lockRecordAndFence is the only way an upgrade stops the service: the target
// is recorded under the install lock first, as `hikyo update` records before it
// replaces the executable. prepare runs between the record and the stop.
func lockRecordAndFence(ctx context.Context, host interface{ FenceAndStop(context.Context) error }, settings releasetrust.ReleaseTrustSettings, record, prepare func() error) (func() error, error) {
	unlock, err := lockAndRecord(settings, record)
	if err != nil {
		return noUnlock, err
	}
	err = prepare()
	if err == nil {
		err = host.FenceAndStop(ctx)
	}
	if err != nil {
		return noUnlock, errors.Join(err, unlock())
	}
	return unlock, nil
}

// recordUpgradeInstall gates replacing the server executable with target and
// remembers it under strict release trust, like `hikyo update`.
func recordUpgradeInstall(settings releasetrust.ReleaseTrustSettings, bundle upgradebundle.Bundle, target releaseidentity.Identity) error {
	if !settings.Strict() {
		return nil
	}
	policy, statePath, err := upgradeInstallTrust(settings)
	if err != nil {
		return err
	}
	admission, err := bundle.Admission(target)
	if err != nil {
		return err
	}
	if err := policy.RecordAdmittedInstall(admission, statePath); err != nil {
		return fmt.Errorf("release trust: %w", err)
	}
	return nil
}

func upgradeInstallTrust(settings releasetrust.ReleaseTrustSettings) (releasetrust.ReleasePolicy, string, error) {
	policy, err := releasetrust.LoadReleasePolicy(settings)
	if err != nil {
		return policy, "", fmt.Errorf("release trust settings: %w", err)
	}
	return policy, filepath.Join(releasetrust.RootStateDirectory, "release-trust.json"), nil
}

type nativeSourceHost interface {
	FenceAndStop(context.Context) error
	StartCandidate(context.Context, string, bool, time.Duration) error
	Complete(context.Context) error
}

// restoreNativeSource is the native counterpart of abandonUnstartedPreparation. The
// preparation steps cannot write the live database: export only reads and the proof
// runs on scratch. Even so, it restarts the source only while the journal is still
// "preparing" and the control row is the untouched source. Any doubt keeps the
// service stopped, and the deferred journal restore then runs only on success.
func restoreNativeSource(ctx context.Context, host nativeSourceHost, database automaticInspection, journal *automaticJournal, stateDirectory string, binary releaseidentity.Digest, cause error) (bool, error) {
	state, err := database.Control(ctx)
	if !journal.preparationNeverWrote(state, err) {
		return false, errors.Join(cause, err, errors.New("the service stays stopped: the database is not the untouched source"))
	}
	// StartCandidate permits this boot only and fences the service again if the source is not healthy.
	if err := host.StartCandidate(ctx, string(binary), true, 45*time.Second); err != nil {
		return false, errors.Join(cause, err)
	}
	after, err := database.Control(ctx)
	// StartCandidate succeeded, so the source is writing: only a stop keeps the promise below.
	fence := func() error {
		cleanup, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		return host.FenceAndStop(cleanup)
	}
	if err != nil || after.Applied != state.Applied || after.InstanceID != state.InstanceID || after.RestoreEpoch != state.RestoreEpoch || after.Generation != state.Generation || after.Maintenance || after.Pending == nil || after.Pending.Phase != upgrade.Healthy {
		return false, errors.Join(cause, err, errors.New("the restarted source is not the untouched source; the service stays under maintenance"), fence())
	}
	if err := host.Complete(ctx); err != nil {
		return false, errors.Join(cause, err, fence())
	}
	// The source is serving, so only the reason is left to record; the caller still
	// reports the failure as a refusal.
	return true, errors.Join(cause, recordAbandonedPreparation(stateDirectory, "the source service was restarted after its preparation failed before the live database was written", journal))
}

type installedReleaseHost interface {
	nativeSourceHost
	Maintenance() (bool, error)
	CheckInstalled(string) error
}

// offerInstalledRelease asks the person at the terminal whether to start the installed release
// again after an upgrade that ended before the live database was written (#2247). Running the
// upgrade again can refuse forever, for example at a revision that only the stopped release can
// apply. It returns cause in every case: the upgrade did not happen.
func offerInstalledRelease(ctx context.Context, host installedReleaseHost, database automaticInspection, journalPath string, prepareSource func(context.Context, releaseidentity.Identity) (selfupdate.PreparedNightly, error), confirm func(string) (bool, error), out io.Writer, cause error) error {
	journal, err := readAutomaticJournal(journalPath)
	if err != nil || journal == nil || journal.Phase != "preparing" || !journal.Source.Identity.IsRelease() {
		return cause
	}
	if stopped, err := host.Maintenance(); err != nil || !stopped {
		return errors.Join(cause, err)
	}
	// The security coordinator puts its own attempt back, and counts it.
	stateDirectory := filepath.Dir(journalPath)
	record, err := readNativeSourceRecord(stateDirectory)
	if err != nil || record != nil && record.bind(journal) == nil {
		return errors.Join(cause, err)
	}
	source := journal.Source.Identity.Release
	stays := fmt.Errorf("the service stays stopped. When the upgrade fails in a terminal, it can start Hikyo %s again: run it there and answer y", source.Version)
	if confirm == nil || ctx.Err() != nil {
		return errors.Join(cause, stays)
	}
	_, _ = fmt.Fprintf(out, "The upgrade did not start its database change: %v\n", cause)
	yes, err := confirm(fmt.Sprintf("The service is stopped. Start Hikyo %s again now (no keeps it stopped)?", source.Version))
	if errors.Is(err, disclose.ErrNoDestination) {
		err = nil // An earlier "no" closed the terminal session, so this is one too.
	}
	if err != nil || !yes {
		return errors.Join(cause, err, stays)
	}
	_, _ = fmt.Fprintf(out, "Checking the installed program against the signed release %s.\n", source.Version)
	signed, err := prepareSource(ctx, source)
	if err == nil {
		err = host.CheckInstalled(string(signed.BinarySHA256))
	}
	if err != nil {
		return errors.Join(cause, fmt.Errorf("the service stays stopped: the installed program is not proven to be Hikyo %s: %w", source.Version, err))
	}
	// The attempt can have been killed between its fence and its stop.
	if err := host.FenceAndStop(ctx); err != nil {
		return errors.Join(cause, err)
	}
	restored, err := restoreNativeSource(ctx, host, database, journal, stateDirectory, signed.BinarySHA256, cause)
	if !restored {
		return err
	}
	_, _ = fmt.Fprintf(out, "Hikyo %s is running again and nothing was migrated. Remove the cause of the failure, then run sudo hikyo upgrade again.\n", source.Version)
	// shortcut: the attempt's public bundle and backup stay on disk until an upgrade completes, because runtime.env can name evidence of an earlier one; prune them here if that disk space matters.
	return errors.Join(err, clearNativeAttempt(journalPath, nil, stateDirectory))
}

// nativeSourceEvidence is what the source boots from. A host enrolled from nothing
// has no completed journal, so its bundle exists only as the runtime.env entry.
func nativeSourceEvidence(host interface{ LocalBundleDirectory() (string, error) }, previous *automaticJournal) (hostupgrade.RuntimeEvidence, error) {
	if previous != nil {
		return previous.Runtime, nil
	}
	bundle, err := host.LocalBundleDirectory()
	return hostupgrade.RuntimeEvidence{BundleDirectory: bundle}, err
}

// newAutomaticReleaseSource is the signed-release source both the upgrade and the rollback refetch use.
func newAutomaticReleaseSource() (*updatecheck.GitHubSource, error) {
	client, err := updatecheck.NewHTTPClient(60 * time.Second)
	if err != nil {
		return nil, err
	}
	client.Transport = diagnostics.Transport{Base: client.Transport}
	return updatecheck.NewGitHubSource(client), nil
}

func restoreAutomaticUnstartedJournal(path string, previous *automaticJournal) error {
	if previous != nil {
		return writeAutomaticJournal(path, previous)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return filedurability.SyncDirectory(filepath.Dir(path))
}

// reclaimDownloads removes reproducible private cache work before the first download and after an
// ordinary error, which can happen before a journal exists. It preserves all public recovery material.
func reclaimDownloads(ctx context.Context, database automaticInspection, installer interface {
	RetainProof(context.Context, releaseidentity.Identity)
	PruneNightlyScratch(context.Context) error
	PruneNightlyCache(context.Context, ...releaseidentity.Identity) error
}, journalPath string, previous *automaticJournal, sourceGuard *nativeSecuritySourceGuard) error {
	// The security coordinator proves the release in the database again after a failure. Without
	// a network, a bundle in the cache can be the only proof under the trust list that this run
	// or an earlier one brought. A cancelled run must not lose it either.
	proofCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	state, _ := database.Control(proofCtx)
	installed := state.Applied.Release
	journal, err := readAutomaticJournal(journalPath)
	if journal != nil && journal.Phase != "complete" && journal.Source.Identity.IsRelease() {
		// A rollback puts the source back, also after it removed the database.
		installed = journal.Source.Identity.Release
	}
	installer.RetainProof(proofCtx, installed)
	if err != nil || (journal != nil && journal.Phase != "complete") {
		return errors.Join(err, installer.PruneNightlyScratch(ctx))
	}
	keep := automaticRetainedReleases(previous, sourceGuard)
	if journal != nil {
		// A target started again completed its journal although the run failed.
		keep = append(keep, journal.Target)
	}
	if installed.Validate() == nil {
		// Its bundle proves nothing without its archive. Enrollment and a rollback leave no journal.
		keep = append(keep, installed)
	}
	return installer.PruneNightlyCache(ctx, keep...)
}

func automaticRetainedReleases(previous *automaticJournal, sourceGuard *nativeSecuritySourceGuard) []releaseidentity.Identity {
	keep := []releaseidentity.Identity{}
	if sourceGuard != nil {
		keep = append(keep, sourceGuard.Source.Identity)
	}
	if previous != nil {
		keep = append(keep, previous.Target)
	}
	return keep
}

// errUnlockedByNeitherSecret names both causes of an ErrUnlock: the vault cannot
// tell a passphrase vault from one wrapped under a retired root key.
var errUnlockedByNeitherSecret = fmt.Errorf("%w: upgrade custody did not open under the root key in use; either it still uses a passphrase (run sudo hikyo upgrade once from a terminal to migrate it to root-key wrapping) or the root key was rotated after it was sealed (a host vault is root-only and is not re-sealed by rotate-root-key)", upgradecustody.ErrUnlock)

// openPinnedAutomaticCustody refuses, while the service still runs, a key that the
// export would refuse only after it stopped: an installation accepts recovery
// proof only from the operator key pinned in its state directory. Only a source
// without an upgrade ledger can lack that pin; its export records the vault's key.
func openPinnedAutomaticCustody(ctx context.Context, database automaticInspection, c hostupgrade.Config, owner int, open func() (*upgradecustody.Vault, error)) (*upgradecustody.Vault, error) {
	state, err := database.Control(ctx)
	legacy := errors.Is(err, upgrade.ErrAbsent)
	if err != nil && !legacy {
		return nil, err
	}
	if legacy {
		if _, err := os.Lstat(filepath.Join(c.InstallationDirectory, "operator-custody.json")); errors.Is(err, os.ErrNotExist) {
			return open()
		} else if err != nil {
			return nil, err
		}
	}
	refusal := errors.New("this installation accepts only an operator key that is not in " + c.CustodyDirectory + ", so this command cannot sign its upgrade; use the manual procedure in docs/operations/manual-upgrades.md")
	if _, err := os.Lstat(filepath.Join(c.CustodyDirectory, "operator.age")); errors.Is(err, os.ErrNotExist) {
		// A new vault would hold a new key, which the existing pin can never match.
		return nil, refusal
	} else if err != nil {
		return nil, err
	}
	vault, err := open()
	if err != nil {
		return nil, err
	}
	err = upgradegate.WithInstalledOperatorOwnedBy(ctx, c.InstallationDirectory, owner, vault.PublicKey(), func(custody upgradegate.OperatorCustody) error {
		if legacy {
			return nil
		}
		return custody.Check(state)
	})
	// An export of such a source that was interrupted before it bound the pin binds it on its next run.
	if err == nil || legacy && errors.Is(err, upgradegate.ErrOperatorUnbound) {
		return vault, nil
	}
	vault.Close()
	if errors.Is(err, upgradegate.ErrOperatorKeyDiffers) {
		return nil, refusal
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("check installation_directory in the upgrade configuration: %w", err)
	}
	return nil, err
}

// openAutomaticCustody unlocks the operator vault with a secret derived from
// the installation's root key, so an upgrade needs no human at a terminal.
// A vault created under the earlier passphrase design is migrated once: the
// passphrase is asked for a last time, the same record is rewrapped, and the
// backup identity that decrypts earlier upgrade backups is preserved.
func openAutomaticCustody(c hostupgrade.Config, instance string, readPassword func(string) (string, error)) (*upgradecustody.Vault, error) {
	root, err := crypto.ReadRootKey(c.RootKeyFile, "")
	if err != nil {
		return nil, err
	}
	defer crypto.Zero(root)
	secret, err := upgradecustody.RootKeySecret(root)
	if err != nil {
		return nil, err
	}
	defer clear(secret)
	_, err = os.Lstat(filepath.Join(c.CustodyDirectory, "operator.age"))
	if errors.Is(err, os.ErrNotExist) {
		return upgradecustody.Create(c.CustodyDirectory, secret, root, instance)
	}
	if err != nil {
		return nil, err
	}
	vault, err := upgradecustody.Open(c.CustodyDirectory, secret, instance)
	if err == nil {
		return vault, nil
	}
	if !errors.Is(err, upgradecustody.ErrUnlock) {
		return nil, err
	}
	if readPassword == nil {
		return nil, errUnlockedByNeitherSecret
	}
	password, err := readPassword("Enter the upgrade recovery passphrase once more to migrate the keys to root-key wrapping: ")
	if err != nil {
		return nil, err
	}
	previous := []byte(password)
	defer clear(previous)
	if err := upgradecustody.Rewrap(c.CustodyDirectory, previous, secret, instance); err != nil {
		if errors.Is(err, upgradecustody.ErrUnlock) {
			return nil, fmt.Errorf("%w: the passphrase did not open it either", errUnlockedByNeitherSecret)
		}
		return nil, err
	}
	return upgradecustody.Open(c.CustodyDirectory, secret, instance)
}

func prepareAutomaticEvidence(ctx context.Context, host *hostupgrade.Host, database upgrade.Config, route automaticRoute, candidate string, vault *upgradecustody.Vault, journal *automaticJournal, out io.Writer) error {
	nonce, err := backupreceipt.NewNonce()
	if err != nil {
		return err
	}
	output, err := host.PreparePublicOutput("backup-" + string(nonce))
	if err != nil {
		return err
	}
	raw, err := host.Export(ctx, candidate, hostupgrade.ExportRequest{OutputDirectory: output, Recipient: vault.Recipient(), Runtime: journal.Runtime})
	if err != nil {
		return err
	}
	var exported struct {
		Ciphertext string `json:"ciphertext"`
		Receipt    string `json:"receipt"`
	}
	if definitions.DecodeStrict(raw, &exported) != nil || filepath.Dir(exported.Ciphertext) != output || filepath.Dir(exported.Receipt) != output {
		return errors.New("backup export returned invalid artifact paths")
	}
	receipt, err := backupreceipt.ReadPublicArtifact(exported.Receipt, backupreceipt.MaxArtifactBytes)
	if err != nil {
		return err
	}
	ciphertext, err := backupreceipt.PinCiphertext(ctx, exported.Ciphertext, host.Config().StateDirectory)
	if err != nil {
		return err
	}
	defer ciphertext.Close()
	work, err := os.MkdirTemp(host.Config().StateDirectory, ".restore-drill-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	fmt.Fprintln(out, "3/5 Restoring the backup to scratch and proving recovery.")
	scope := domain.Scope{}
	if host.Config().Project != "" {
		scope, err = parseDrillProject(host.Config().Project)
		if err != nil {
			return err
		}
	}
	result, err := DrillUpgrade(ctx, UpgradeDrillRequest{Scratch: store.Config{Engine: store.EngineSQLite, Path: filepath.Join(work, "scratch.db")}, Ciphertext: ciphertext, Receipt: receipt, Plan: route.Plan, Operator: vault.Pin(), Unlock: vault.BackupUnlock(), RootKey: vault.RootKey(), Principal: domain.PrincipalID(host.Config().Principal), Scope: scope, AutoCredentialProof: host.Config().Principal == "", Now: time.Now(), Lifetime: backupreceipt.MaxAttestationLifetime})
	if err != nil {
		return err
	}
	signature, err := vault.SignAttestation(result.Attestation, time.Now())
	if err != nil {
		return err
	}
	directory := filepath.Join(host.Config().PublicDirectory, "evidence-"+string(nonce))
	if err := os.Mkdir(directory, 0755); err != nil {
		return err
	}
	for name, contents := range map[string][]byte{"receipt.json": receipt, "attestation.json": result.Attestation, "attestation.sigstore.json": signature} {
		if err := writeAutomaticFile(filepath.Join(directory, name), contents, 0644); err != nil {
			return err
		}
	}
	if err := filedurability.SyncDirectory(host.Config().PublicDirectory); err != nil {
		return err
	}
	journal.Runtime.EvidenceDirectory, journal.Runtime.CiphertextPath = directory, exported.Ciphertext
	return nil
}

// writeAutomaticFile is securefile.WriteAtomic: the mode is applied before any
// byte lands, and the rename plus directory sync make the publication durable.
func writeAutomaticFile(path string, raw []byte, mode os.FileMode) error {
	return securefile.WriteAtomic(path, raw, mode)
}

// cleanupAutomaticUnpublishedBundle receives only this invocation's newly
// staged path. An unreadable journal leaves ownership uncertain, so preserve
// the bundle and report the error rather than deleting potential recovery data.
func cleanupAutomaticUnpublishedBundle(journalPath, bundlePath string) error {
	journal, err := readAutomaticJournal(journalPath)
	if err != nil {
		return fmt.Errorf("check staged bundle journal before cleanup: %w", err)
	}
	if journal != nil && journal.Runtime.BundleDirectory == bundlePath {
		return nil
	}
	return os.RemoveAll(bundlePath)
}

func writeAutomaticJournal(path string, journal *automaticJournal) error {
	raw, err := json.Marshal(journal, jsonwire.Stable)
	if err != nil {
		return err
	}
	return writeAutomaticFile(path, raw, 0600)
}

// saveOperationRoute writes the admitted route beside the journal, so that a resume and a rollback can
// follow it. Both coordinators call it while a refusal still leaves everything as it was.
func saveOperationRoute(journalPath string, plan upgradecompat.Plan) error {
	if err := upgradegate.WriteSavedRoute(operationRoutePath(journalPath), plan); err != nil {
		return fmt.Errorf("save the upgrade route: %w", err)
	}
	return nil
}

func operationRoutePath(journalPath string) string {
	return filepath.Join(filepath.Dir(journalPath), "operation-route.json")
}

// readSavedRoute looks up the route of an unfinished upgrade.
func (j *automaticJournal) readSavedRoute(ctx context.Context, journalPath string) {
	if j != nil && j.Phase != "complete" {
		j.saved = upgradegate.ReadSavedRoute(ctx, operationRoutePath(journalPath))
	}
}

func readAutomaticJournal(path string) (*automaticJournal, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 1<<20 {
		return nil, errors.New("invalid private upgrade journal")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var journal automaticJournal
	if definitions.DecodeStrict(raw, &journal) != nil || (journal.Format != hostJournalFormat && journal.Format != containerJournalFormat) || journal.Target.Validate() != nil || journal.Source.Identity.Validate() != nil || journal.Source.Migrations.Validate() != nil || journal.Source.SchemaSHA256.Validate() != nil || journal.Route.Validate() != nil || journal.Hop < 0 || journal.Hop > upgradecompat.MaxHops {
		return nil, errors.New("invalid private upgrade journal")
	}
	switch journal.Phase {
	case "preparing", "proved", "write-intent", "schema-applied", "hop-healthy", "restore-required", "rolling-back", "complete":
	default:
		return nil, errors.New("unknown upgrade journal phase")
	}
	return &journal, nil
}

// applyConfiguration is the configuration RunAutomaticUpgrade applies with, for a manual `sudo
// hikyo upgrade` and for native security maintenance alike: the host's own, with what root does
// with its revocation files left in the service folder. A run with a source guard
// (--maintenance-source) is unattended and repairs them; a manual run asks through confirm, and
// without a terminal (no confirm) prints the steps and stops.
func applyConfiguration(host revocationHost, sourceGuard *nativeSecuritySourceGuard, confirm func(string) (bool, error)) (*config.Config, error) {
	cfg, err := loadAutomaticConfiguration(host)
	if err != nil {
		return nil, err
	}
	cfg.Upgrade.RevocationPeer.Repair = serviceFileRepair(sourceGuard != nil, confirm, cfg.Upgrade.RevocationPeer.Owner)
	return cfg, nil
}

// loadAutomaticConfiguration reads the host's own configuration file. The revocation check
// follows hostRevocationState: the caller's environment has no effect on it.
func loadAutomaticConfiguration(host revocationHost) (*config.Config, error) {
	environment := host.Environment()
	cfg, _, err := config.Load("upgrade", nil, func(key string) string { return environment[key] }, nil)
	if err != nil {
		return nil, err
	}
	hostRevocationState(&cfg.Upgrade, host)
	// What the service will size its sign-in memory from. Its stored budget is
	// kept under its node name, which only the server subcommand loads. Only a
	// limit on this whole system, such as an LXC guest's, is visible here; a unit
	// with its own cgroup namespace can see a lower one. The lowest allowed cost is also the default. An unusable value
	// is the server's to refuse: stored configuration can have replaced it.
	cost, _ := strconv.ParseUint(strings.TrimSpace(environment["HIKYO_ARGON2_MEMORY_KIB"]), 10, 32)
	cfg.Argon2MemoryKiB = max(uint32(cost), crypto.PasswordFloor.MemoryKiB)
	cfg.NodeID = strings.TrimSpace(environment["HIKYO_NODE_ID"])
	cfg.ContainerMemoryBytes, _ = cgroupMemoryCeiling()
	return cfg, nil
}
