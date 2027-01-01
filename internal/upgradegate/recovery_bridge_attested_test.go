package upgradegate_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/app"
	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/keyring"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// bridgedFixture is a populated installation of release a, a throwaway-signed
// recovery bridge a to b and the operator's backup, drill and attestation for it.
type bridgedFixture struct {
	cfg            upgrade.Config
	request        upgradegate.Request
	f              *trustfixture.Fixture
	a, b, c        trustfixture.SignedRelease
	raw            []byte
	receipt        []byte
	drill          app.UpgradeDrillResult
	ciphertextPath string
	before         upgrade.State
	operator       backupreceipt.PinnedOperator
	pinned         *backupreceipt.Ciphertext
	manifest       releaseidentity.MigrationManifest
	schema         releaseidentity.Digest
	// installedRoot is the trust that installed a: f itself, unless the route changes the root.
	installedRoot *trustfixture.Fixture
	// installedReleases are a and b as that trust signed them.
	installedReleases []trustfixture.SignedRelease
	// installedBundle is the bundle that installed a, under installedRoot.
	installedBundle string
}

func newBridgedFixture(t *testing.T, engine releaseidentity.Engine, notAfter time.Time) bridgedFixture {
	t.Helper()
	return newBridgedRouteFixture(t, engine, notAfter, false, false)
}

// newBridgedRouteFixture with onward also signs release c, an ordinary B to C
// edge, and plans the operator's evidence for the route A to B (bridge) to C. With reroot, a
// second release root with its own recovery key signs the same releases after the install, and
// the bridge is a v3 root transition to it.
func newBridgedRouteFixture(t *testing.T, engine releaseidentity.Engine, notAfter time.Time, onward, reroot bool) bridgedFixture {
	t.Helper()
	cfg := upgradegate.GateStoreForProcessTest(t, engine)
	empty := releaseidentity.MigrationManifest{Engine: engine, Entries: []releaseidentity.Migration{}}
	inspected, err := upgrade.Inspect(t.Context(), cfg, empty)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := releaseidentity.BuildMigrationManifest(store.MigrationsFS, "migrations/"+string(engine), engine)
	if err != nil {
		t.Fatal(err)
	}
	schema := upgradegate.GateCurrentSchemaForTest(t, engine)
	declare := func(version string, sequence uint64, commit string, sources []upgradecompat.SourceEdge) []byte {
		return trustfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: sequence, Commit: commit,
			Engines: []upgradecompat.EngineDeclaration{{Migrations: manifest.Clone(), SchemaSHA256: schema, Sources: sources}}})
	}
	genesis := releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}
	sign := func(f *trustfixture.Fixture) (a, b, c trustfixture.SignedRelease) {
		a = f.AddStable(t, "1.0.1", 1, strings.Repeat("a", 40), declare("1.0.1", 1, strings.Repeat("a", 40), []upgradecompat.SourceEdge{{Source: genesis, Migrations: empty.Clone(), SchemaSHA256: inspected.CatalogDigest, Mode: upgradecompat.Maintenance}}))
		b = f.AddStable(t, "1.1.0", 2, strings.Repeat("b", 40), declare("1.1.0", 2, strings.Repeat("b", 40), []upgradecompat.SourceEdge{}))
		if onward {
			c = f.AddStable(t, "1.2.0", 3, strings.Repeat("c", 40), declare("1.2.0", 3, strings.Repeat("c", 40), []upgradecompat.SourceEdge{{Source: releaseidentity.Source{Release: b.Identity}, Migrations: manifest.Clone(), SchemaSHA256: schema, Mode: upgradecompat.Maintenance}}))
		}
		return a, b, c
	}
	f := trustfixture.New(t)
	installedRoot := f
	a, b, c := sign(f)
	releases, target := []trustfixture.SignedRelease{a, b}, b
	installedReleases := releases
	if onward {
		releases, target = append(releases, c), c
	}
	root := bytes.Repeat([]byte{37}, crypto.KeySize)
	stateDirectory := t.TempDir()
	if err := os.Chmod(stateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	request := upgradegate.Request{StateDirectory: stateDirectory, Store: cfg, BundleDirectory: upgradegate.WriteBridgeBundleForTest(t, f, []trustfixture.SignedRelease{a}, nil), Pinned: f.Pinned, Migrations: store.MigrationsFS, MigrationDirectory: "migrations/" + string(engine), Mode: upgradegate.Boot, AllowMigrations: true, RootKey: root, Target: a.Identity, InitialOperatorPublicKey: f.PrimaryPublic}
	installedBundle := request.BundleDirectory
	booted, err := upgradegate.RunSignedGateProcessFixture(t, request, a.Material.Compatibility)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), processStoreConfig(cfg), booted.Admission)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := crypto.LoadKeyring(t.Context(), &keyring.Store{DB: db}, bytes.Clone(root))
	if err != nil {
		t.Fatal(err)
	}
	populateProcessSource(t, db, keys)

	if reroot {
		f = trustfixture.New(t)
		f.Metadata.Sequence, f.Catalog.Sequence = installedRoot.Metadata.Sequence+1, installedRoot.Catalog.Sequence+1
		sameA, sameB, sameC := sign(f)
		if sameA.Identity != a.Identity || sameB.Identity != b.Identity || sameC.Identity != c.Identity {
			t.Fatal("a second root must sign the same releases")
		}
		a, b, c = sameA, sameB, sameC
		releases = []trustfixture.SignedRelease{a, b}
		if onward {
			releases = append(releases, c)
		}
		request.Pinned = f.Pinned
	}
	snapshot := f.Snapshot(t)
	verifiedA, err := releasetrust.VerifyStable(snapshot, a.Material)
	if err != nil {
		t.Fatal(err)
	}
	verifiedB, err := releasetrust.VerifyStable(snapshot, b.Material)
	if err != nil {
		t.Fatal(err)
	}
	statement := releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, Source: a.Identity, Target: b.Identity,
		SourcePolicySHA256: verifiedA.PolicyDigest(), TargetPolicySHA256: verifiedB.PolicyDigest(),
		SourceMigrations: manifest.Clone(), TargetMigrations: manifest.Clone(), SourceSchemaSHA256: schema, TargetSchemaSHA256: schema, Mode: "maintenance",
		NotAfter: notAfter.UTC().Truncate(time.Second).Format(time.RFC3339)}
	if reroot {
		statement.Schema, statement.SourceRootSHA256, statement.TargetRootSHA256 = releasetrust.BridgeSchemaV3, booted.State.ReleaseRootDigest, snapshot.RootDigest()
	}
	raw := trustfixture.JSON(t, statement)
	f.Catalog.Bridges = append(f.Catalog.Bridges, releaseidentity.Hash(raw))
	f.Catalog.Sequence++
	request.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, f, releases, []releasetrust.BridgeMaterial{{Statement: raw, Signature: trustfixture.Sign(t, f.RecoverySigner, raw)}})
	bundle, err := upgradebundle.Load(t.Context(), request.BundleDirectory, f.Pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := bundle.WithInstalledRoot(booted.State.ReleaseRootDigest).WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return nil, nil }).Plan(upgradecompat.InstalledSource{Identity: booted.State.Applied, Migrations: manifest, SchemaSHA256: schema}, target.Identity)
	if err != nil {
		t.Fatal(err)
	}
	if steps := plan.Steps(); len(steps) != len(releases)-1 || steps[0].BridgeSHA256 != releaseidentity.Hash(raw) || !plan.RequiresOperatorAttestation() {
		t.Fatalf("the route must start with the one attested bridge step, got %+v", steps)
	}

	// The operator's evidence: backup, restore drill and a signed attestation.
	identity, recipient, err := backup.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	operator, err := backupreceipt.PinOperator(booted.State.InstanceID, installedRoot.PrimaryPublic)
	if err != nil {
		t.Fatal(err)
	}
	exported, err := (&service.Backup{DB: db, Options: backup.Options{Recipients: []string{recipient}}}).ExportUpgrade(t.Context(), t.TempDir(), plan, nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := os.ReadFile(exported.ReceiptPath)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := backupreceipt.PinCiphertext(t.Context(), exported.Path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pinned.Close() })
	drill, err := app.DrillUpgrade(t.Context(), app.UpgradeDrillRequest{Scratch: processStoreConfig(upgradegate.GateStoreForProcessTest(t, engine)), Ciphertext: pinned, Receipt: receipt, Plan: plan, Operator: operator, Unlock: backup.Unlock{Identity: identity}, RootKey: bytes.Clone(root), Principal: domain.PrincipalID("usr_process"), Scope: domain.Scope{Org: "org_process", Project: "prj_process"}, Now: time.Now().UTC(), Lifetime: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := upgrade.InspectControl(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}

	request.Target, request.Operator, request.Ciphertext = target.Identity, operator, pinned
	request.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) { return nil, nil }
	return bridgedFixture{cfg: cfg, request: request, f: f, a: a, b: b, c: c, raw: raw, receipt: receipt, drill: drill, ciphertextPath: exported.Path, before: before, operator: operator, pinned: pinned, manifest: manifest, schema: schema, installedRoot: installedRoot, installedReleases: installedReleases, installedBundle: installedBundle}
}

// TestRecoveryBridgeNeedsAttestationAndThenSucceeds is the positive control for
// the refusal tests: the same valid, throwaway-signed bridge route, on a populated
// installation, is refused without the operator's backup receipt and attestation
// and runs to the target release with them. The only difference between the two
// runs is the evidence. The gate raises no attestation-specific error: the
// missing evidence surfaces as a generic invalid-artifact refusal.
func TestRecoveryBridgeNeedsAttestationAndThenSucceeds(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			x := newBridgedFixture(t, engine, time.Now().Add(24*time.Hour))
			cfg, request, f, b, raw, receipt, drill, before := x.cfg, x.request, x.f, x.b, x.raw, x.receipt, x.drill, x.before
			// Control: identical request, no operator evidence.
			if _, err := upgradegate.RunSignedGateProcessFixture(t, request, b.Material.Compatibility); err == nil {
				t.Fatal("the bridge route ran without the operator's receipt and attestation")
			} else {
				t.Logf("without evidence: %v", err)
			}
			after, err := upgrade.InspectControl(t.Context(), cfg)
			if err != nil || !after.Equal(before) {
				t.Fatalf("the refusal changed the installation: %v", err)
			}
			// With the evidence but a verified revocation of this bridge: refused,
			// installation untouched.
			request.Evidence = backupreceipt.EvidenceMaterial{Receipt: receipt, Attestation: drill.Attestation, Signature: trustfixture.Sign(t, f.PrimarySigner, drill.Attestation)}
			request.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) {
				return []releaseidentity.Digest{releaseidentity.Hash(raw)}, nil
			}
			if _, err := upgradegate.RunSignedGateProcessFixture(t, request, b.Material.Compatibility); err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") {
				t.Fatalf("a revoked bridge must be refused even with the evidence: %v", err)
			}
			if after, err := upgrade.InspectControl(t.Context(), cfg); err != nil || !after.Equal(before) {
				t.Fatalf("the revoked refusal changed the installation: %v", err)
			}
			// The serving process's startup preflight honours the same revocation;
			// with nothing revoked it gets past the route planning.
			if err := upgradegate.PreflightSignedGateProcessFixture(t, request, b.Material.Compatibility, x.ciphertextPath); err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") {
				t.Fatalf("preflight must refuse a revoked bridge: %v", err)
			}
			unrevoked := request
			unrevoked.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) { return nil, nil }
			if err := upgradegate.PreflightSignedGateProcessFixture(t, unrevoked, b.Material.Compatibility, x.ciphertextPath); err != nil {
				t.Fatalf("preflight control must pass: %v", err)
			}
			// Endpoint unreachable and nothing revoked (the expiry fallback): the
			// live bridge route runs to the target.
			request.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) { return nil, nil }
			result, err := upgradegate.RunSignedGateProcessFixture(t, request, b.Material.Compatibility)
			if err != nil || !result.Admission.Valid() || result.State.Maintenance || result.State.Applied.Release != b.Identity {
				t.Fatalf("with the attestation the bridge route must reach the target: %v %+v", err, result.State.Applied)
			}
		})
	}
}

// An upgrade admitted before the bridge's not_after finishes after it; a bridge
// revoked in the meantime refuses the forward resume. The test crosses not_after
// with an injected clock (Request.Clock), not a real-time wait.
func TestInFlightBridgedUpgradeResumesAfterNotAfterButNotWhenRevoked(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			notAfter := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
			x := newBridgedFixture(t, engine, notAfter)
			request := x.request
			request.Target, request.Evidence = x.b.Identity, backupreceipt.EvidenceMaterial{Receipt: x.receipt, Attestation: x.drill.Attestation, Signature: trustfixture.Sign(t, x.f.PrimarySigner, x.drill.Attestation)}
			request.Operator, request.Ciphertext = x.operator, x.pinned
			request.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) { return nil, nil }
			if err := upgradegate.InterruptSignedGateFixtureAfterPrepare(t, request, x.b.Material.Compatibility); !errors.Is(err, upgradegate.ErrFixtureInterrupted) {
				t.Fatalf("the upgrade must be admitted and then interrupted: %v", err)
			}
			inFlight, err := upgrade.InspectControl(t.Context(), x.cfg)
			if err != nil || inFlight.Pending == nil || inFlight.Pending.Phase != upgrade.Prepared || inFlight.Applied.Release == x.b.Identity {
				t.Fatalf("the interrupted upgrade must be prepared and unfinished: %+v %v", inFlight.Pending, err)
			}
			// It replaced the route the installation itself left there, and names its own bridge.
			if saved := upgradegate.ReadSavedRoute(t.Context(), filepath.Join(request.StateDirectory, "upgrade-route.json")); saved == nil || saved.Route != inFlight.Pending.RouteDigest || len(saved.Steps) != 1 || saved.Steps[0].Bridge != releaseidentity.Hash(x.raw) {
				t.Fatalf("saved route: %+v", saved)
			}
			// Cross not_after with an injected clock, not a real-time sleep.
			request.Clock = func() time.Time { return notAfter.Add(time.Second) }

			// The bridge is now expired: a new admission through it has no route.
			bundle, err := upgradebundle.Load(t.Context(), request.BundleDirectory, x.f.Pinned, releaseidentity.SnapshotFloor{})
			if err != nil {
				t.Fatal(err)
			}
			bundle = bundle.WithClock(request.Clock)
			source := upgradecompat.InstalledSource{Identity: inFlight.Applied, Migrations: x.manifest, SchemaSHA256: x.schema}
			if _, err := bundle.Plan(source, x.b.Identity); err == nil || !strings.Contains(err.Error(), "no authenticated upgrade route") {
				t.Fatalf("an expired bridge must not admit a new upgrade: %v", err)
			}

			// A resume whose recomputed route differs from the journaled one (here the
			// bridge was replaced by a re-signed statement) is a conflict, never a run.
			var statement releasetrust.BridgeStatement
			if err := json.Unmarshal(x.raw, &statement); err != nil {
				t.Fatal(err)
			}
			statement.NotAfter = time.Now().Add(240 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
			replacement := trustfixture.JSON(t, statement)
			x.f.Catalog.Bridges = []releaseidentity.Digest{releaseidentity.Hash(replacement)}
			x.f.Catalog.Sequence++
			replaced := request
			replaced.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, x.f, []trustfixture.SignedRelease{x.a, x.b}, []releasetrust.BridgeMaterial{{Statement: replacement, Signature: trustfixture.Sign(t, x.f.RecoverySigner, replacement)}})
			if _, err := upgradegate.RunSignedGateProcessFixture(t, replaced, x.b.Material.Compatibility); !errors.Is(err, upgrade.ErrConflict) || !errors.Is(err, upgradecompat.ErrJournaledRoute) {
				t.Fatalf("a resume over a different route must conflict: %v", err)
			}
			if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(inFlight) {
				t.Fatalf("the refused resume changed the installation: %v", err)
			}

			// The maintenance transport pins the same route: over the replaced bundle (no
			// path has the journaled digest) it is a conflict, so its route check is not redundant.
			replacedMaintenance := replaced
			replacedMaintenance.Mode = upgradegate.MaintenanceConfiguration
			replacedMaintenance.CheckConfiguration = func(context.Context, *upgrade.CandidateConfiguration, map[string]string) error { return nil }
			if _, err := upgradegate.RunSignedGateProcessFixture(t, replacedMaintenance, x.b.Material.Compatibility); !errors.Is(err, upgrade.ErrConflict) || !errors.Is(err, upgradecompat.ErrJournaledRoute) {
				t.Fatalf("maintenance over a different route must conflict: %v", err)
			}

			// A revocation published since refuses the forward resume and writes nothing.
			revoked := request
			revoked.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) {
				return []releaseidentity.Digest{releaseidentity.Hash(x.raw)}, nil
			}
			if _, err := upgradegate.RunSignedGateProcessFixture(t, revoked, x.b.Material.Compatibility); err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") {
				t.Fatalf("a revoked bridge must refuse the resume: %v", err)
			}
			if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(inFlight) {
				t.Fatalf("the refused resume changed the installation: %v", err)
			}

			// The maintenance transport re-derives the admitted route the same way: an
			// expired bridge gets past the route to the saved-configuration check (this fixture has
			// none), a revoked one is a conflict.
			maintenance := request
			maintenance.Mode = upgradegate.MaintenanceConfiguration
			maintenance.CheckConfiguration = func(context.Context, *upgrade.CandidateConfiguration, map[string]string) error { return nil }
			if _, err := upgradegate.RunSignedGateProcessFixture(t, maintenance, x.b.Material.Compatibility); err == nil || errors.Is(err, upgrade.ErrConflict) || !strings.Contains(err.Error(), "maintenance transport requires saved managed configuration") {
				t.Fatalf("an expired but unrevoked admitted bridge must not conflict in maintenance: %v", err)
			}
			maintenance.BridgeRevocation = revoked.BridgeRevocation
			if _, err := upgradegate.RunSignedGateProcessFixture(t, maintenance, x.b.Material.Compatibility); !errors.Is(err, upgrade.ErrConflict) || !strings.Contains(err.Error(), "recovery bridge revoked") {
				t.Fatalf("a revoked admitted bridge must conflict in maintenance: %v", err)
			}

			// Not revoked: the admitted upgrade finishes although not_after has passed.
			result, err := upgradegate.RunSignedGateProcessFixture(t, request, x.b.Material.Compatibility)
			if err != nil || !result.Admission.Valid() || result.State.Maintenance || result.State.Applied.Release != x.b.Identity {
				t.Fatalf("an upgrade admitted before not_after must finish after it: %v %+v", err, result.State.Applied)
			}
		})
	}
}

// A route A to B (recovery bridge) to C halted past the bridge resumes from its
// journaled route source A, not from B: re-planned from B the route would lose the
// bridge hop and its digest would not match the journaled one.
func TestBridgedRouteHaltedPastTheBridgeResumesFromItsRouteSource(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			x := newBridgedRouteFixture(t, engine, time.Now().Add(24*time.Hour), true, false)
			request := x.request
			request.Evidence = backupreceipt.EvidenceMaterial{Receipt: x.receipt, Attestation: x.drill.Attestation, Signature: trustfixture.Sign(t, x.f.PrimarySigner, x.drill.Attestation)}
			// B's binary runs the bridge hop and hands over to C's.
			if _, err := upgradegate.RunSignedGateProcessFixture(t, request, x.b.Material.Compatibility); !errors.Is(err, upgradegate.ErrNextBinary) {
				t.Fatalf("hop 0 must reach B and wait for the next binary: %v", err)
			}
			if err := upgradegate.InterruptSignedGateFixtureAfterPrepare(t, request, x.c.Material.Compatibility); !errors.Is(err, upgradegate.ErrFixtureInterrupted) {
				t.Fatalf("hop 1 must be prepared and then interrupted: %v", err)
			}
			halted, err := upgrade.InspectControl(t.Context(), x.cfg)
			if err != nil || halted.Pending == nil || halted.Pending.Hop != 1 || halted.Pending.Phase != upgrade.Prepared || halted.Applied.Release != x.b.Identity || halted.Pending.RouteSource.Release != x.a.Identity {
				t.Fatalf("the route must halt at B with hop 1 prepared: %+v %v", halted.Pending, err)
			}
			result, err := upgradegate.RunSignedGateProcessFixture(t, request, x.c.Material.Compatibility)
			if err != nil || !result.Admission.Valid() || result.State.Maintenance || result.State.Applied.Release != x.c.Identity {
				t.Fatalf("the halted route must resume to C: %v %+v", err, result.State.Applied)
			}
			if result.State.Pending == nil || result.State.Pending.RouteDigest != halted.Pending.RouteDigest {
				t.Fatalf("the resume must keep the journaled route digest: %+v", result.State.Pending)
			}
		})
	}
}

// A bridge past its not_after admits nothing new: neither the gate's admission nor
// the backup preparation that precedes it may plan through it. (Only an upgrade
// admitted earlier resumes, see the test above.)
func TestExpiredBridgeAdmitsNoNewUpgradeAndPreparesNoBackup(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			notAfter := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
			x := newBridgedFixture(t, engine, notAfter)
			request := x.request
			request.Evidence = backupreceipt.EvidenceMaterial{Receipt: x.receipt, Attestation: x.drill.Attestation, Signature: trustfixture.Sign(t, x.f.PrimarySigner, x.drill.Attestation)}
			// Cross not_after with an injected clock, not a real-time sleep.
			request.Clock = func() time.Time { return notAfter.Add(time.Second) }

			prepare := request
			prepare.Mode = upgradegate.PrepareBackup
			prepare.CheckConfiguration = func(context.Context, *upgrade.CandidateConfiguration, map[string]string) error { return nil }
			for name, r := range map[string]upgradegate.Request{"admission": request, "backup preparation": prepare} {
				if _, err := upgradegate.RunSignedGateProcessFixture(t, r, x.b.Material.Compatibility); err == nil || !strings.Contains(err.Error(), "no authenticated upgrade route") {
					t.Fatalf("%s through an expired bridge must have no route: %v", name, err)
				}
				if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(x.before) {
					t.Fatalf("%s changed the installation: %v", name, err)
				}
			}
		})
	}
}

// The startup check accepts an upgrade that was admitted before its bridge expired, as the gate
// does, both unfinished and finished. It accepts nothing else: not before admission, not other
// evidence, not a revoked bridge, not a bridge without the recovery signature, not another
// engine's bridge and not a retired signer's. Which of the route's builds is running counts only
// where the gate itself plans afresh: while the upgrade is unfinished the source build passes
// with the admitted evidence too, but once it finished, another build than the applied one is a
// new admission and the expired bridge no longer routes.
func TestStartupCheckAcceptsOnlyTheAdmittedUpgradeAfterItsBridgeExpired(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			notAfter := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
			x := newBridgedFixture(t, engine, notAfter)
			request := x.request
			request.Evidence = backupreceipt.EvidenceMaterial{Receipt: x.receipt, Attestation: x.drill.Attestation, Signature: trustfixture.Sign(t, x.f.PrimarySigner, x.drill.Attestation)}
			nothing := func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) { return nil, nil }
			request.BridgeRevocation = nothing
			check := func(request upgradegate.Request, at time.Time) error {
				request.Clock = func() time.Time { return at }
				return upgradegate.PreflightSignedGateProcessFixture(t, request, x.b.Material.Compatibility, x.ciphertextPath)
			}
			live, expired := notAfter.Add(-time.Second), notAfter
			refusedAfterExpiry := func(when, want string, request upgradegate.Request) {
				t.Helper()
				if err := check(request, expired); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s: %v, want %q", when, err, want)
				}
			}
			if err := check(request, live); err != nil {
				t.Fatalf("live and not admitted: %v", err)
			}
			refusedAfterExpiry("expired and never admitted", "no authenticated upgrade route", request)
			if err := upgradegate.InterruptSignedGateFixtureAfterPrepare(t, request, x.b.Material.Compatibility); !errors.Is(err, upgradegate.ErrFixtureInterrupted) {
				t.Fatal(err)
			}
			refusals := func(state string) {
				t.Helper()
				revoked := request
				revoked.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) {
					return []releaseidentity.Digest{releaseidentity.Hash(x.raw)}, nil
				}
				if err := check(revoked, live); err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") {
					t.Errorf("%s, live and revoked: %v", state, err)
				}
				refusedAfterExpiry(state+", revoked", "recovery bridge revoked", revoked)
				unreadable := request
				unreadable.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) {
					return nil, errors.New("list unreadable")
				}
				refusedAfterExpiry(state+", unreadable list", "list unreadable", unreadable)
				// The same statement, signed again: valid evidence, but not what this upgrade consumed.
				var statement backupreceipt.Attestation
				if err := json.Unmarshal(x.drill.Attestation, &statement); err != nil {
					t.Fatal(err)
				}
				statement.IssuedAt = statement.IssuedAt.Add(time.Second)
				other := request
				other.Evidence.Attestation = trustfixture.JSON(t, statement)
				other.Evidence.Signature = trustfixture.Sign(t, x.f.PrimarySigner, other.Evidence.Attestation)
				if err := check(other, live); err != nil {
					t.Fatalf("%s, other evidence, live: %v", state, err)
				}
				refusedAfterExpiry(state+", other evidence", "no authenticated upgrade route", other)
				badOperator := request
				badOperator.Evidence.Signature = trustfixture.Sign(t, x.f.RecoverySigner, x.drill.Attestation)
				refusedAfterExpiry(state+", evidence not signed by the operator", "no authenticated upgrade route", badOperator)
				if err := check(badOperator, live); err == nil || !strings.Contains(err.Error(), "upgrade attestation operator signature refused") {
					t.Errorf("%s, evidence not signed by the operator, live: %v", state, err)
				}
				// The bridge itself: not signed by the recovery key. The fixture names the build
				// without loading this bundle, so the refusal is the preflight's own.
				unsigned := request
				unsigned.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, x.f, []trustfixture.SignedRelease{x.a, x.b}, []releasetrust.BridgeMaterial{{Statement: x.raw, Signature: trustfixture.Sign(t, x.f.PrimarySigner, x.raw)}})
				for _, at := range []time.Time{live, expired} {
					unsigned.Clock = func() time.Time { return at }
					if err := upgradegate.PreflightSignedGateProcessFixtureForNode(t, unsigned, x.b.Material.Compatibility, x.ciphertextPath, x.b.Identity); err == nil || !strings.Contains(err.Error(), "signature verification failed") {
						t.Errorf("%s, unsigned bridge at %s: %v", state, at, err)
					}
				}
				control := request
				control.Clock = func() time.Time { return live }
				if err := upgradegate.PreflightSignedGateProcessFixtureForNode(t, control, x.b.Material.Compatibility, x.ciphertextPath, x.b.Identity); err != nil {
					t.Errorf("%s, recovery-signed bridge without the fixture load: %v", state, err)
				}
				// A properly signed and catalogued bridge for the other engine instead of this one.
				var bridge releasetrust.BridgeStatement
				if err := json.Unmarshal(x.raw, &bridge); err != nil {
					t.Fatal(err)
				}
				bridge.SourceMigrations.Engine = releaseidentity.SQLite
				if engine == releaseidentity.SQLite {
					bridge.SourceMigrations.Engine = releaseidentity.Postgres
				}
				bridge.TargetMigrations.Engine = bridge.SourceMigrations.Engine
				foreign, catalog := trustfixture.JSON(t, bridge), x.f.Catalog
				x.f.Catalog.Bridges = []releaseidentity.Digest{releaseidentity.Hash(foreign)}
				x.f.Catalog.Sequence++
				wrongEngine := request
				wrongEngine.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, x.f, []trustfixture.SignedRelease{x.a, x.b}, []releasetrust.BridgeMaterial{{Statement: foreign, Signature: trustfixture.Sign(t, x.f.RecoverySigner, foreign)}})
				x.f.Catalog = catalog
				refusedAfterExpiry(state+", bridge for the other engine", "journaled route is not a valid route in the authenticated graph", wrongEngine)
				// A root whose recovery key was retired since: the bridge verifies but never routes.
				sum := sha256.Sum256(x.f.Pinned.RecoveryPublicKey)
				// The closure's defer restores the signer even when a check fails fatally,
				// so later parallel tests never see it retired.
				func() {
					defer releasetrust.DenyBridgeSignerForTest(hex.EncodeToString(sum[:]))()
					refusedAfterExpiry(state+", retired signer", releasetrust.ErrRetiredBridgeSigner.Error(), request)
					if err := check(request, live); !errors.Is(err, releasetrust.ErrRetiredBridgeSigner) {
						t.Errorf("%s, retired signer, live bridge: %v", state, err)
					}
				}()
			}
			if err := check(request, expired); err != nil {
				t.Errorf("admitted and unfinished: %v", err)
			}
			// The source build, where the gate resumes the unfinished upgrade.
			sourceBuild := func(at time.Time) error {
				request := request
				request.Clock = func() time.Time { return at }
				return upgradegate.PreflightSignedGateProcessFixture(t, request, x.a.Material.Compatibility, x.ciphertextPath)
			}
			if err := sourceBuild(expired); err != nil {
				t.Errorf("admitted and unfinished, the source build: %v", err)
			}
			// A replacement for the same pair was signed later. It is live together with the admitted bridge
			// first, and alone after that. The admitted upgrade starts in both, as the gate finishes it, and
			// revoking its own bridge still refuses it.
			var replacement releasetrust.BridgeStatement
			if err := json.Unmarshal(x.raw, &replacement); err != nil {
				t.Fatal(err)
			}
			replacement.NotAfter = notAfter.AddDate(0, 0, 20).Format(time.RFC3339)
			later, catalog := trustfixture.JSON(t, replacement), x.f.Catalog
			x.f.Catalog.Bridges = []releaseidentity.Digest{releaseidentity.Hash(x.raw), releaseidentity.Hash(later)}
			x.f.Catalog.Sequence++
			replaced := request
			replaced.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, x.f, []trustfixture.SignedRelease{x.a, x.b}, []releasetrust.BridgeMaterial{{Statement: x.raw, Signature: trustfixture.Sign(t, x.f.RecoverySigner, x.raw)}, {Statement: later, Signature: trustfixture.Sign(t, x.f.RecoverySigner, later)}})
			x.f.Catalog = catalog
			withReplacement := func(state string) {
				t.Helper()
				revoked := replaced
				revoked.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) {
					return []releaseidentity.Digest{releaseidentity.Hash(x.raw)}, nil
				}
				for _, at := range []time.Time{live, expired, notAfter.AddDate(0, 0, 10)} {
					if err := check(replaced, at); err != nil {
						t.Errorf("%s, replacement bridge live at %s: %v", state, at, err)
					}
					if err := check(revoked, at); err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") {
						t.Errorf("%s, admitted bridge revoked, replacement live at %s: %v", state, at, err)
					}
				}
			}
			withReplacement("unfinished")
			refusals("unfinished")
			request.Clock = func() time.Time { return expired }
			if result, err := upgradegate.RunSignedGateProcessFixture(t, request, x.b.Material.Compatibility); err != nil || !result.Admission.Valid() {
				t.Fatalf("the gate itself: %v", err)
			}
			if err := check(request, expired); err != nil {
				t.Errorf("admitted and finished: %v", err)
			}
			// Finished, another build than the applied one is where the gate plans afresh: a new
			// admission, so the expired bridge no longer routes.
			if err := sourceBuild(expired); err == nil {
				t.Error("admitted and finished, the source build after the expiry was accepted")
			} else {
				t.Logf("admitted and finished, the source build after the expiry: %v", err)
			}
			// A configuration for an upgrade still to be prepared is a new admission: it plans again, so expiry counts.
			request.Clock = func() time.Time { return expired }
			if err := upgradegate.PreflightApplySignedGateProcessFixture(t, request, x.b.Material.Compatibility, x.ciphertextPath); err == nil || !strings.Contains(err.Error(), "no authenticated upgrade route") {
				t.Errorf("preparing with the admitted evidence after the expiry: %v", err)
			}
			refusals("finished")
			withReplacement("finished")
			// The startup check reads the route the gate saved. One that cannot be used is a warning.
			var log bytes.Buffer
			logger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			defer slog.SetDefault(logger)
			if err := os.WriteFile(filepath.Join(request.StateDirectory, "upgrade-route.json"), []byte("broken"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := check(request, expired); err != nil || !strings.Contains(log.String(), "cannot use the saved upgrade route") {
				t.Errorf("broken saved route: %v %s", err, log.String())
			}
			// The gate admits a route once and does not ask again when its bridge expired, so neither does
			// this check: not even for evidence that was issued after the expiry.
			var statement backupreceipt.Attestation
			if err := json.Unmarshal(x.drill.Attestation, &statement); err != nil {
				t.Fatal(err)
			}
			statement.IssuedAt, statement.ExpiresAt = expired.Add(time.Hour), expired.Add(2*time.Hour)
			issuedLate := request
			issuedLate.Evidence.Attestation = trustfixture.JSON(t, statement)
			issuedLate.Evidence.Signature = trustfixture.Sign(t, x.f.PrimarySigner, issuedLate.Evidence.Attestation)
			refusedAfterExpiry("issued late, not the admitted evidence", "no authenticated upgrade route", issuedLate)
			upgradegate.RewritePending(t, x.cfg, func(pending *upgrade.Operation) {
				pending.Acceptance.Attestation.EvidenceDigest = issuedLate.Evidence.Digest()
			})
			if err := check(issuedLate, expired); err != nil {
				t.Errorf("admitted evidence issued after the expiry: %v", err)
			}
		})
	}
}
