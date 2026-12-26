package upgradegate_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// An installed release that is no longer catalogued is a source only through the bridges that
// declare it, and two of them can declare it with different schemas. One that leads past the
// target is skipped when planning, so it blocks no route, but it is still a candidate source.
// The maintenance check of a backup preparation binds the source that reproduces the frozen
// route, not the first with the installed identity: here the decoy is listed first.
func TestBackupPreparationMaintenanceFindsTheBridgedSourceAmongSameIdentityCandidates(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			x := newBridgedFixture(t, engine, time.Now().Add(24*time.Hour))
			declare := func(version string, sequence uint64, commit string) []byte {
				return trustfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: sequence, Commit: commit,
					Engines: []upgradecompat.EngineDeclaration{{Migrations: x.manifest.Clone(), SchemaSHA256: x.schema, Sources: []upgradecompat.SourceEdge{}}}})
			}
			d := x.f.AddStable(t, "1.2.0", 3, strings.Repeat("d", 40), declare("1.2.0", 3, strings.Repeat("d", 40)))
			x.f.Metadata.Sequence++
			snapshot := x.f.Snapshot(t)
			verifiedA, err := releasetrust.VerifyStable(snapshot, x.a.Material)
			if err != nil {
				t.Fatal(err)
			}
			verifiedD, err := releasetrust.VerifyStable(snapshot, d.Material)
			if err != nil {
				t.Fatal(err)
			}
			decoy := trustfixture.JSON(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, Source: x.a.Identity, Target: d.Identity,
				SourcePolicySHA256: verifiedA.PolicyDigest(), TargetPolicySHA256: verifiedD.PolicyDigest(),
				SourceMigrations: x.manifest.Clone(), TargetMigrations: x.manifest.Clone(), SourceSchemaSHA256: releaseidentity.Hash([]byte("another schema of release a")), TargetSchemaSHA256: x.schema, Mode: "maintenance",
				NotAfter: time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)})
			x.f.Catalog.Bridges = []releaseidentity.Digest{releaseidentity.Hash(decoy), releaseidentity.Hash(x.raw)}
			x.f.Catalog.Sequence++
			request := x.request
			// Release a is installed but no longer catalogued, and the decoy is listed first.
			request.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, x.f, []trustfixture.SignedRelease{x.b, d}, []releasetrust.BridgeMaterial{
				{Statement: decoy, Signature: trustfixture.Sign(t, x.f.RecoverySigner, decoy)},
				{Statement: x.raw, Signature: trustfixture.Sign(t, x.f.RecoverySigner, x.raw)},
			})
			request.CheckConfiguration = func(context.Context, *upgrade.CandidateConfiguration, map[string]string) error { return nil }
			prepare := request
			prepare.Mode = upgradegate.PrepareBackup
			frozen, err := upgradegate.RunSignedGateProcessFixture(t, prepare, x.b.Material.Compatibility)
			if err != nil || frozen.State.Pending == nil || frozen.State.Pending.Phase != upgrade.BackupPreparing || frozen.State.Applied.Release != x.a.Identity {
				t.Fatalf("the bridged backup preparation must freeze release a: %v", err)
			}
			// Without the saved route the check searches the bundle, where the decoy comes first.
			if err := os.Remove(filepath.Join(request.StateDirectory, "upgrade-route.json")); err != nil {
				t.Fatal(err)
			}
			maintenance := request
			maintenance.Mode = upgradegate.MaintenanceConfiguration
			if _, err := upgradegate.RunSignedGateProcessFixture(t, maintenance, x.b.Material.Compatibility); errors.Is(err, upgrade.ErrConflict) || err == nil || !strings.Contains(err.Error(), "maintenance transport requires saved managed configuration") {
				// This fixture saved no managed configuration: past the route, the check refuses that.
				t.Fatalf("the maintenance check must find the frozen route's own source: %v", err)
			}
			if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(frozen.State) {
				t.Fatalf("the maintenance check changed the installation: %v", err)
			}
		})
	}
}
