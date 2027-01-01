// Package upgradegate composes release verification, durable migration state,
// public backup evidence and bounded candidate health before runtime admission.
// It never imports the runtime datastore or application wiring.
package upgradegate

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/buildcompat"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

type Mode string

const (
	Boot    Mode = "boot"
	Migrate Mode = "migrate"
	// PrepareBackup authenticates a route and freezes its source before export.
	PrepareBackup Mode = "prepare-backup"
	// PrepareRoute attaches verified recovery evidence without running SQL.
	// The final target coordinator can then launch an older first-hop binary.
	PrepareRoute Mode = "prepare-route"
	// MaintenanceConfiguration opens only the authenticated managed transport
	// projection during a resumed maintenance operation. It never migrates.
	MaintenanceConfiguration Mode = "maintenance-configuration"
	// ReleasePreparation lets the exact frozen source lift its own backup fence.
	ReleasePreparation Mode = "release-preparation"
)

var (
	ErrRestoreRequired = errors.New("upgrade requires an explicit verified restore")
	ErrNextBinary      = errors.New("upgrade route requires its next exact binary; maintenance retained")
	// ErrNeverStarted is ErrRestoreRequired for a first installation that was
	// refused before any release served it, so no backup of it exists.
	ErrNeverStarted = fmt.Errorf("%w: this first installation never started, so there is no backup to restore. Do not delete anything before reading \"A first start that was refused\" in the container upgrades guide", ErrRestoreRequired)
)

type Request struct {
	afterBoundary func(durableBoundary)
	// CheckConfiguration performs only bounded local configuration validation.
	// It must start no listeners, workers or provider requests and receives no
	// datastore capability. Application wiring supplies its candidate checks.
	CheckConfiguration ConfigurationCheck
	AllowMigrations    bool
	Store              upgrade.Config
	BundleDirectory    string
	Pinned             releasetrust.PinnedTrust
	Migrations         embed.FS
	MigrationDirectory string
	Mode               Mode
	// Target optionally names the final route target. This process may execute
	// only the hop whose authenticated target matches its embedded build.
	Target                   releaseidentity.Identity
	Operator                 backupreceipt.PinnedOperator
	Ciphertext               *backupreceipt.Ciphertext
	Evidence                 backupreceipt.EvidenceMaterial
	LegacyWritersStopped     bool
	RootKey                  []byte
	StateDirectory           string
	InitialOperatorPublicKey []byte
	// BridgeRevocation returns the recovery bridge statements a verified
	// revocation list withdrew, or an error that refuses every bridge route.
	// It is called at most once per run, and only for a route that uses a
	// bridge. A nil hook refuses bridge routes; callers with nothing to check
	// pass an explicit no-op.
	BridgeRevocation func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error)
	// Clock, when set, is the time new admissions are judged at (a bridge's
	// not_after). It exists so tests cross the expiry without sleeping; nil is the wall clock.
	Clock func() time.Time
	// ReleaseTrust is the operator's local posture (DEC-14). The zero value
	// keeps classical admission.
	ReleaseTrust releasetrust.ReleaseTrustSettings
}

// bridgeRevocations is the lookup Bundle.Plan runs for routes that use a
// recovery bridge. Without a configured lookup a bridge route is refused: a
// missing check is never a silent skip.
func (r Request) bridgeRevocations(ctx context.Context, snapshot releasetrust.Snapshot) func() ([]releaseidentity.Digest, error) {
	return func() ([]releaseidentity.Digest, error) {
		if r.BridgeRevocation == nil {
			return nil, errors.New("no revocation check is configured")
		}
		return r.BridgeRevocation(ctx, snapshot)
	}
}

// Result is operational evidence, not permission to open a datastore. F3's
// opaque admission is minted under the same Session after successful health.
type Result struct {
	Admission  upgrade.Admission
	State      upgrade.State
	SchemaOnly bool
}

// Run binds production execution to source-owned immutable build claims.
func Run(ctx context.Context, request Request) (Result, error) {
	if request.StateDirectory == "" || len(request.InitialOperatorPublicKey) == 0 {
		return Result{}, errors.New("production requires durable installation state and operator public key")
	}
	raw, _, err := buildcompat.Current()
	if err != nil {
		return Result{}, err
	}
	return run(ctx, request, raw, upgrade.Production, buildcompat.Verify)
}

// RunDevelopment uses the same gate with a distinct durable trust domain.
// A development root or signed bundle cannot adopt a production datastore.
func RunDevelopment(ctx context.Context, request Request) (Result, error) {
	raw, _, err := buildcompat.Development()
	if err != nil {
		return Result{}, err
	}
	return run(ctx, request, raw, upgrade.LocalDevelopment, buildcompat.VerifyDevelopment)
}

func run(ctx context.Context, request Request, build []byte, domain upgrade.TrustDomain, verifyBuild func(upgradecompat.VerifiedNode) error) (Result, error) {
	if request.Mode != Boot && request.Mode != Migrate && request.Mode != PrepareBackup && request.Mode != PrepareRoute && request.Mode != MaintenanceConfiguration && request.Mode != ReleasePreparation {
		return Result{}, errors.New("unknown upgrade gate operation")
	}
	if request.Store.Engine.Validate() != nil || domain.Validate() != nil {
		return Result{}, errors.New("invalid upgrade datastore or trust domain")
	}
	if (request.Mode == Boot || request.Mode == MaintenanceConfiguration) && len(request.RootKey) != crypto.KeySize {
		return Result{}, crypto.ErrRootKeyFormat
	}
	diagnostics.Printf(ctx, 1, "Inspecting installed schema and release trust")
	diagnostics.Printf(ctx, 2, "Datastore admission: engine=%s mode=%s auto_migrate=%t", request.Store.Engine, request.Mode, request.AllowMigrations)
	defer diagnostics.Time(ctx, "verify schema and release admission")()
	root := bytes.Clone(request.RootKey)
	defer crypto.Zero(root)
	control, err := upgrade.InspectControl(ctx, request.Store)
	absent := errors.Is(err, upgrade.ErrAbsent)
	if err != nil && !absent {
		return Result{}, err
	}
	if absent && (request.Mode == PrepareBackup || request.Mode == PrepareRoute || request.Mode == MaintenanceConfiguration || request.Mode == ReleasePreparation) {
		return Result{}, errors.New("unattended preparation requires an enrolled released source")
	}
	rootDigest := releaseidentity.Hash(request.Pinned.Root)
	floor := releaseidentity.SnapshotFloor{}
	if !absent {
		if control.TrustDomain != domain || (control.ReleaseRootDigest != rootDigest && !mayCrossRoot(request.Mode, control)) {
			return Result{}, errors.New("installation trust domain or release root differs")
		}
		floor = control.Floor
	}
	// crossing: the installation records another release root than this build pins. Only the
	// fresh-upgrade branch below may go on, and only on a recovery-signed root transition.
	crossing := !absent && control.ReleaseRootDigest != rootDigest
	diagnostics.Printf(ctx, 1, "Verifying signed release bundle and embedded migrations")
	bundle, err := upgradebundle.Load(ctx, request.BundleDirectory, request.Pinned, floor)
	if err != nil {
		return Result{}, err
	}
	bundle = bundle.WithBridgeRevocations(request.bridgeRevocations(ctx, bundle.Snapshot()))
	if request.Clock != nil {
		bundle = bundle.WithClock(request.Clock)
	}
	if crossing {
		bundle = bundle.WithInstalledRoot(control.ReleaseRootDigest)
	}
	node, err := bundle.MatchBuild(build)
	if err != nil {
		return Result{}, err
	}
	if err := verifyBuild(node); err != nil {
		return Result{}, err
	}
	// control is zero when the datastore has no enrolled release yet.
	if err := admitRelease(request, bundle, node.Identity(), control.Applied, false); err != nil {
		return Result{}, err
	}
	manifest, err := releaseidentity.BuildMigrationManifest(request.Migrations, request.MigrationDirectory, request.Store.Engine)
	if err != nil {
		return Result{}, err
	}
	embeddedDigest, _ := manifest.Digest()
	declared, err := node.Manifest(request.Store.Engine)
	if err != nil {
		return Result{}, err
	}
	declaredDigest, _ := declared.Digest()
	if embeddedDigest != declaredDigest {
		return Result{}, errors.New("embedded migration bytes differ from verified build")
	}
	// Authenticity and exact embedded SQL are established before WithLock can
	// create a missing SQLite file or perform any control/migration write.
	var custody *operatorFile
	if request.StateDirectory != "" {
		custody, err = openOperatorFile(ctx, request.StateDirectory, request.InitialOperatorPublicKey, absent)
		if err != nil {
			return Result{}, err
		}
		defer custody.close()
		if custody.value.Journal != nil {
			return Result{}, errors.New("operator rotation incomplete; resume the exact local operator command")
		}
		if request.Mode == MaintenanceConfiguration && custody.value.InstanceID == "" {
			return Result{}, errors.New("maintenance configuration requires bound installation custody")
		}
	}
	var result Result
	diagnostics.Printf(ctx, 2, "Acquiring exclusive migration lock")
	err = upgrade.WithLock(ctx, request.Store, func(session *upgrade.Session) error {
		current, readErr := session.Read(ctx)
		if absent {
			if request.Mode == Boot && !request.AllowMigrations {
				return errors.New("migration required; auto-migrate disabled")
			}
			if readErr == nil {
				return upgrade.ErrConflict
			}
			// Bootstrap repeats complete genesis inspection in its transaction.
			observed, source, err := inspectSource(ctx, request.Store, bundle)
			if err != nil {
				return err
			}
			plan, err := bundle.Plan(source, desiredTarget(request, node))
			if err != nil {
				return err
			}
			if len(plan.Steps()) == 0 || plan.Steps()[0].Target != node.Identity() {
				return ErrNextBinary
			}
			if custody != nil && custody.value.InstanceID != "" {
				if observed.InstanceID != custody.value.InstanceID || observed.RestoreEpoch < custody.value.EpochFloor {
					return errors.New("source predates or differs from durable operator installation")
				}
			}
			// After the custody comparison: a bound installation whose datastore is
			// missing must say so, not look like a first start.
			if source.Identity.Genesis == releaseidentity.FreshGenesisV1 {
				if err := checkFreshConfiguration(ctx, request.CheckConfiguration); err != nil {
					return err
				}
			}
			if custody != nil && observed.InstanceID != "" {
				request.Operator, err = custody.value.pin(observed.InstanceID)
				if err != nil {
					return err
				}
			}
			acceptance, incarnation, backup, err := verifyNewEvidence(ctx, request, observed, plan, bundle.Snapshot().Floor(), rootDigest)
			if err != nil {
				return err
			}
			operation := operationFor(plan, 0, 1, incarnation, backup, acceptance)
			request.saveRoute(ctx, plan)
			current, err = session.Bootstrap(ctx, source.Migrations, operation, domain)
			if err != nil {
				return err
			}
			if custody != nil {
				custody.value.InstanceID = current.InstanceID
				custody.value.EpochFloor = current.RestoreEpoch
				if err := custody.save(); err != nil {
					return err
				}
			}
			return execute(ctx, session, request, node, plan, current, root, &result)
		}
		if readErr != nil {
			return readErr
		}
		if custody != nil {
			if custody.value.InstanceID == "" {
				if current.Generation != 1 || current.Pending.Phase != upgrade.Prepared {
					return errors.New("unbound operator installation pin cannot adopt an existing database")
				}
				custody.value.InstanceID = current.InstanceID
				custody.value.EpochFloor = current.RestoreEpoch
				if err := custody.save(); err != nil {
					return err
				}
			}
			if err := custody.value.check(current); err != nil {
				return err
			}
			request.Operator, err = custody.value.pin(current.InstanceID)
			if err != nil {
				return err
			}
		}
		if current.TrustDomain != domain || current.ReleaseRootDigest != control.ReleaseRootDigest || current.Floor != control.Floor || (crossing && !mayCrossRoot(request.Mode, current)) {
			return upgrade.ErrConflict
		}
		if current.Pending == nil {
			return ErrRestoreRequired
		}
		if request.Mode == MaintenanceConfiguration {
			result, err = inspectMaintenanceConfiguration(ctx, session, request, bundle, node, current)
			return err
		}
		if request.Mode == ReleasePreparation {
			result, err = releaseUnattendedPreparation(ctx, session, request, node, current)
			return err
		}
		if request.Mode == PrepareBackup || request.Mode == PrepareRoute {
			result, err = prepareUnattendedRoute(ctx, session, request, bundle, node, current, rootDigest)
			return err
		}
		if current.Pending.Phase == upgrade.BackupPreparing {
			return ErrNextBinary
		}
		if current.Pending.Invalidated {
			observed, source, err := inspectSource(ctx, request.Store, bundle)
			if err != nil {
				return err
			}
			plan, err := bundle.Plan(source, desiredTarget(request, node))
			if err != nil {
				return err
			}
			acceptance, incarnation, backup, err := verifyNewEvidence(ctx, request, observed, plan, bundle.Snapshot().Floor(), rootDigest)
			if err != nil {
				return err
			}
			if len(plan.Steps()) == 0 {
				if current.Applied != (releaseidentity.Source{Release: node.Identity()}) {
					return upgrade.ErrConflict
				}
				operation := recoveryOperation(plan, current, incarnation, backup, acceptance)
				current, err = session.PrepareRecovery(ctx, current, operation)
				if err != nil {
					return err
				}
				return executeRecovery(ctx, session, request, node, current, root, &result)
			}
			if plan.Steps()[0].Target != node.Identity() {
				return ErrNextBinary
			}
			request.saveRoute(ctx, plan)
			current, err = session.PrepareAfterRestore(ctx, current, operationFor(plan, 0, current.Generation+1, incarnation, backup, acceptance))
			if err != nil {
				return err
			}
			return execute(ctx, session, request, node, plan, current, root, &result)
		}
		if current.Pending.Phase == upgrade.RestoreRequired {
			if NeverStarted(current) {
				return ErrNeverStarted
			}
			return ErrRestoreRequired
		}
		if current.Pending.Kind == upgrade.RecoveryOperation && current.Pending.Phase != upgrade.Healthy {
			plan, err := planJournaled(bundle, current.Pending.RouteSource, request.Store.Engine, desiredTarget(request, node), current.Pending.RouteDigest, request.savedRoute(ctx))
			if errors.Is(err, upgradecompat.ErrJournaledRoute) {
				return fmt.Errorf("%w: %w", upgrade.ErrConflict, err)
			}
			if err != nil {
				return err
			}
			if len(plan.Steps()) != 0 {
				return upgrade.ErrConflict
			}
			return executeRecovery(ctx, session, request, node, current, root, &result)
		}
		if !crossing && current.Applied == (releaseidentity.Source{Release: node.Identity()}) && !current.Maintenance {
			if err := verifyCatalog(ctx, session, node, request.Store.Engine); err != nil {
				return err
			}
			if err := checkRestartHealth(ctx, session, current, root, request.Mode, request.CheckConfiguration); err != nil {
				return err
			}
			current, err = session.RefreshTrust(ctx, current, bundle.Snapshot().Floor(), rootDigest)
			if err != nil {
				return err
			}
			result = Result{State: current, SchemaOnly: request.Mode == Migrate}
			if request.Mode == Boot {
				result.Admission, err = session.Admit(ctx, current, node)
			}
			return err
		}
		if current.Pending.Phase == upgrade.Healthy && !current.Maintenance {
			if request.Mode == Boot && !request.AllowMigrations {
				return errors.New("migration required; auto-migrate disabled")
			}
			observed, source, err := inspectSource(ctx, request.Store, bundle)
			if err != nil {
				return err
			}
			plan, err := bundle.Plan(source, desiredTarget(request, node))
			if err != nil {
				return err
			}
			if len(plan.Steps()) == 0 || plan.Steps()[0].Target != node.Identity() {
				return ErrNextBinary
			}
			if err := session.CheckConfigurationApplied(ctx, current); err != nil {
				return err
			}
			acceptance, incarnation, backup, err := verifyNewEvidence(ctx, request, observed, plan, bundle.Snapshot().Floor(), rootDigest)
			if err != nil {
				return err
			}
			request.saveRoute(ctx, plan)
			current, err = session.Prepare(ctx, current, operationFor(plan, 0, current.Generation+1, incarnation, backup, acceptance))
			if err != nil {
				return err
			}
			return execute(ctx, session, request, node, plan, current, root, &result)
		}
		// Resume derives the original complete route from authenticated source
		// declarations; current post-write schema is checked against this hop.
		plan, err := planJournaled(bundle, current.Pending.RouteSource, request.Store.Engine, desiredTarget(request, node), current.Pending.RouteDigest, request.savedRoute(ctx))
		if errors.Is(err, upgradecompat.ErrJournaledRoute) {
			return fmt.Errorf("%w: %w", upgrade.ErrConflict, err)
		}
		if err != nil {
			return err
		}
		if int64(len(plan.Steps())) != current.Pending.RouteLength {
			return upgrade.ErrConflict
		}
		if current.Pending.Phase == upgrade.Healthy {
			hop := current.Pending.Hop + 1
			if hop >= int64(len(plan.Steps())) || plan.Steps()[hop].Target != node.Identity() {
				return ErrNextBinary
			}
			current, err = session.Prepare(ctx, current, operationFor(plan, hop, current.Generation, current.RecoveryIncarnation, current.Pending.BackupID, current.Pending.Acceptance))
			if err != nil {
				return err
			}
		}
		return execute(ctx, session, request, node, plan, current, root, &result)
	})
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

// mayCrossRoot reports whether this run may move the installation to the root this build
// pins: only a normal start or migration of a completed release. Unattended preparation,
// maintenance, restore, recovery and resume all keep the recorded root.
func mayCrossRoot(mode Mode, state upgrade.State) bool {
	return (mode == Boot || mode == Migrate) && state.RootTransitionSource()
}

func desiredTarget(request Request, node upgradecompat.VerifiedNode) releaseidentity.Identity {
	if request.Target == (releaseidentity.Identity{}) {
		return node.Identity()
	}
	return request.Target
}

func inspectSource(ctx context.Context, cfg upgrade.Config, bundle upgradebundle.Bundle) (upgrade.InstalledSource, upgradecompat.InstalledSource, error) {
	var observed upgrade.InstalledSource
	var matched upgradecompat.InstalledSource
	found := false
	for _, candidate := range bundle.Sources(cfg.Engine) {
		actual, err := upgrade.InspectInstalled(ctx, cfg, candidate.Migrations)
		if err != nil {
			continue
		}
		if actual.Source != candidate.Identity || actual.SchemaDigest != candidate.SchemaSHA256 {
			continue
		}
		if found && matched.Identity != candidate.Identity {
			return observed, matched, errors.New("ambiguous authenticated source")
		}
		observed, matched, found = actual, candidate, true
	}
	if !found {
		return observed, matched, errors.New("datastore does not match any authenticated source")
	}
	return observed, matched, nil
}

// errRouteSourceAbsent: no authenticated source has the journaled identity.
var errRouteSourceAbsent = errors.New("original route source absent from authenticated bundle")

// planJournaled re-derives an admitted route from its journaled source identity and digest.
// Authenticated sources can share an identity and differ in schema or migrations, so each one
// is tried: only the journaled route's own source reproduces its digest. The revocation lookup
// runs once per run, so the extra tries are cheap.
func planJournaled(bundle upgradebundle.Bundle, identity releaseidentity.Source, engine releaseidentity.Engine, target releaseidentity.Identity, digest releaseidentity.Digest, saved *upgradecompat.SavedRoute) (upgradecompat.Plan, error) {
	var plan upgradecompat.Plan
	var refusals []error
	found := false
	for _, candidate := range bundle.Sources(engine) {
		if candidate.Identity != identity {
			continue
		}
		admitted, err := bundle.PlanAdmitted(candidate, target, digest, saved)
		if err != nil {
			refusals = append(refusals, err)
			continue
		}
		if found {
			return upgradecompat.Plan{}, fmt.Errorf("%w: more than one authenticated source reproduces it", upgradecompat.ErrJournaledRoute)
		}
		plan, found = admitted, true
	}
	if found {
		return plan, nil
	}
	if len(refusals) == 0 {
		return upgradecompat.Plan{}, errRouteSourceAbsent
	}
	// Every cause is kept: a revoked bridge must still read as revoked.
	return upgradecompat.Plan{}, errors.Join(refusals...)
}

func operationFor(plan upgradecompat.Plan, hop, generation int64, incarnation upgrade.Incarnation, backup string, acceptance upgrade.Acceptance) upgrade.Operation {
	step := plan.Steps()[hop]
	sourceDigest, _ := step.SourceMigrations.Digest()
	targetDigest, _ := step.TargetMigrations.Digest()
	return upgrade.Operation{Kind: upgrade.UpgradeOperation, PreviousRootDigest: step.SourceRootSHA256, Source: step.Source, RouteSource: plan.Source(), Target: step.Target, SourceSchemaDigest: step.SourceSchemaSHA256, TargetSchemaDigest: step.TargetSchemaSHA256, SourceMigrationDigest: sourceDigest, TargetMigrationDigest: targetDigest, RouteDigest: plan.Digest(), Hop: hop, RouteLength: int64(len(plan.Steps())), Generation: generation, RecoveryIncarnation: incarnation, BackupID: backup, Acceptance: acceptance, Phase: upgrade.Prepared}
}

func execute(ctx context.Context, session *upgrade.Session, request Request, node upgradecompat.VerifiedNode, plan upgradecompat.Plan, state upgrade.State, root []byte, result *Result) error {
	pending := state.Pending
	if pending == nil || pending.Invalidated || pending.Hop >= int64(len(plan.Steps())) || pending.Target != node.Identity() || pending.RouteDigest != plan.Digest() {
		return upgrade.ErrConflict
	}
	step := plan.Steps()[pending.Hop]
	if pending.Source != step.Source || pending.TargetSchemaDigest != step.TargetSchemaSHA256 || pending.PreviousRootDigest != step.SourceRootSHA256 {
		return upgrade.ErrConflict
	}
	var err error
	if (pending.Phase == upgrade.Prepared || pending.Phase == upgrade.SchemaWriteStarted) && request.Mode == Boot && !request.AllowMigrations {
		return errors.New("migration required; auto-migrate disabled")
	}
	// Checked before the next write: the same refusal after it would demand a
	// restore, and an installation that never started has no backup to restore.
	if NeverStarted(state) {
		if err := checkFreshConfiguration(ctx, request.CheckConfiguration); err != nil {
			return err
		}
	}
	if pending.Phase == upgrade.Prepared {
		request.observe(boundaryPrepared)
		catalog, err := session.DomainCatalog(ctx)
		if err != nil {
			return err
		}
		if catalog.Digest() != pending.SourceSchemaDigest {
			return upgrade.ErrConflict
		}
		state, err = session.Advance(ctx, state, upgrade.SchemaWriteStarted)
		if err != nil {
			return err
		}
		request.observe(boundaryWriteStarted)
	}
	if state.Pending.Phase == upgrade.SchemaWriteStarted {
		diagnostics.Printf(ctx, 1, "Applying schema migrations")
		applied := diagnostics.Time(ctx, "apply schema migrations")
		applyErr := session.ApplyMigrations(ctx, state, request.Migrations, request.MigrationDirectory)
		applied()
		if applyErr != nil {
			return schemaWriteFailure(state, applyErr)
		}
		diagnostics.Printf(ctx, 1, "Verifying migrated schema")
		request.observe(boundarySQLComplete)
		if err := verifyCatalog(ctx, session, node, request.Store.Engine); err != nil {
			return schemaWriteFailure(state, err)
		}
		advanced, err := session.Advance(ctx, state, upgrade.SchemaApplied)
		if err != nil {
			return schemaWriteFailure(state, err)
		}
		state = advanced
		request.observe(boundarySchemaApplied)
	}
	if state.Pending.Phase != upgrade.SchemaApplied {
		return upgrade.ErrConflict
	}
	if err := verifyCatalog(ctx, session, node, request.Store.Engine); err != nil {
		return err
	}
	if state.Pending.Source.Genesis == releaseidentity.FreshGenesisV1 {
		if err := session.ReconcileFreshInstance(ctx, state); err != nil {
			return err
		}
	}
	if request.Mode == Migrate {
		*result = Result{State: state, SchemaOnly: true}
		return nil
	}
	if err := candidateHealth(ctx, session, state, root, request.CheckConfiguration); err != nil {
		_, markErr := session.Advance(ctx, state, upgrade.RestoreRequired)
		if markErr == nil {
			request.observe(boundaryHealthFailed)
		}
		return errors.Join(fmt.Errorf("candidate health refused: %w", err), markErr)
	}
	state, err = session.Advance(ctx, state, upgrade.Healthy)
	if err != nil {
		return err
	}
	request.observe(boundaryHealthy)
	if state.Maintenance {
		return ErrNextBinary
	}
	*result = Result{State: state}
	result.Admission, err = session.Admit(ctx, state, node)
	return err
}

// NeverStarted reports a first installation that no release has served: the
// first hop from an empty datastore, untouched by restore or recovery. It is
// not proof that the datastore holds no rows.
func NeverStarted(state upgrade.State) bool {
	pending := state.Pending
	return pending != nil && !pending.Invalidated && pending.Kind == upgrade.UpgradeOperation && pending.Hop == 0 && state.RestoreEpoch == 0 &&
		state.Applied.Genesis == releaseidentity.FreshGenesisV1 && pending.Source.Genesis == releaseidentity.FreshGenesisV1
}

// checkFreshConfiguration judges the inputs of an empty installation, which has
// no managed configuration yet. A nil check (schema-only runs) judges nothing.
func checkFreshConfiguration(ctx context.Context, check ConfigurationCheck) error {
	if check == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := check(ctx, nil, nil); err != nil {
		return fmt.Errorf("configuration refused; correct it and start again: %w", err)
	}
	return ctx.Err()
}

// schemaWriteFailure names the way on. TestFailedSchemaWriteStepsWork runs the
// repeat and the way back; a coordinator prints its own text (#1814).
func schemaWriteFailure(state upgrade.State, cause error) error {
	if NeverStarted(state) {
		return fmt.Errorf("schema write did not complete; maintenance retained. This first installation has served nothing yet: remove the cause and repeat the same step with this same binary: %w", cause)
	}
	// The copy predates the whole route, so it belongs to the release it began from.
	previous := "the release you upgraded from"
	if source := state.Pending.RouteSource; source.IsRelease() {
		previous = "Hikyo " + source.Release.Version
	}
	return fmt.Errorf("schema write did not complete; maintenance retained. Do not start %[1]s on this database, which may be partly upgraded. "+
		"(1) Remove the cause and repeat the same step with this same binary. "+
		"(2) If it still fails, stop Hikyo and put back the database copy made before the upgrade, owned by the service user (SQLite: move the upgraded file and its -wal and -shm files away first; PostgreSQL: restore the copy under the old name; under a new name, point HIKYO_DB, and HIKYO_DB_RUNTIME if you use it, at the copy, each with its own login). "+
		"Keep HIKYO_UPGRADE_STATE_DIR as it is. Put HIKYO_UPGRADE_BUNDLE and HIKYO_UPGRADE_TARGET_MANIFEST back to their values from before the upgrade, remove HIKYO_UPGRADE_EVIDENCE and HIKYO_UPGRADE_BACKUP, undo any change to a database login made for this upgrade (including a HIKYO_DB_RUNTIME added for it), and start %[1]s. "+
		"Everything written since the copy is lost, and a credential revoked since then works again: revoke it again. "+
		"If there is no such copy, or %[1]s refuses it, keep everything as it is and open an issue at https://github.com/Hikyo-Org/Hikyo/issues, without any key or secret. "+
		"If sudo hikyo upgrade or an unattended container ran this step, follow what it printed instead: %[2]w", previous, cause)
}

func verifyCatalog(ctx context.Context, session *upgrade.Session, node upgradecompat.VerifiedNode, engine releaseidentity.Engine) error {
	catalog, err := session.DomainCatalog(ctx)
	if err != nil {
		return err
	}
	expected, err := node.SchemaDigest(engine)
	if err != nil {
		return err
	}
	if catalog.Digest() != expected {
		return errors.New("candidate schema differs from signed target")
	}
	return nil
}

func candidateHealth(ctx context.Context, session *upgrade.Session, state upgrade.State, root []byte, check ConfigurationCheck) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	keys, err := session.CandidateKeys(ctx, state)
	if err != nil {
		return err
	}
	if state.Pending.Source.Genesis == releaseidentity.FreshGenesisV1 {
		masters, err := keys.ActiveMasterWrappers(ctx)
		if err != nil {
			return err
		}
		tier3, err := keys.AllOpenableTier3(ctx)
		if err != nil {
			return err
		}
		if len(masters) == 0 && len(tier3) == 0 {
			if err := session.InitializeFreshHierarchy(ctx, state, bytes.Clone(root)); err != nil {
				return err
			}
		}
	}
	if err := crypto.VerifyExistingHierarchy(ctx, keys, bytes.Clone(root)); err != nil {
		return err
	}
	if err := session.MigrateConfiguration(ctx, state, bytes.Clone(root), check); err != nil {
		return err
	}
	return checkExistingConfiguration(ctx, keys, root, check)
}

func checkRestartHealth(ctx context.Context, session *upgrade.Session, state upgrade.State, root []byte, mode Mode, check ConfigurationCheck) error {
	if mode == Migrate {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	keys, err := session.HealthyKeys(ctx, state)
	if err != nil {
		return err
	}
	if err := crypto.VerifyExistingHierarchy(ctx, keys, bytes.Clone(root)); err != nil {
		return err
	}
	return checkExistingConfiguration(ctx, keys, root, check)
}
