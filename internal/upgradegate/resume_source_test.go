package upgradegate

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// Authenticated sources can share an identity and differ in schema, such as two genesis
// sources of one engine. A resume binds the journaled route to the candidate that reproduces
// it, not to the first one with the journaled identity: here a release catalogued first
// declares the same genesis with another schema.
func TestResumeFindsTheJournaledSourceAmongSameIdentityCandidates(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			cfg := gateConfig(t, engine)
			empty := releaseidentity.MigrationManifest{Engine: engine, Entries: []releaseidentity.Migration{}}
			inspected, err := upgrade.Inspect(t.Context(), cfg, empty)
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := releaseidentity.BuildMigrationManifest(store.MigrationsFS, "migrations/"+string(engine), engine)
			if err != nil {
				t.Fatal(err)
			}
			schema := GateCurrentSchemaForTest(t, engine)
			fresh := releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}
			f := trustfixture.New(t)
			release := func(version string, sequence uint64, commit string, sourceSchema releaseidentity.Digest) trustfixture.SignedRelease {
				declaration := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: sequence, Commit: commit, Engines: []upgradecompat.EngineDeclaration{{Migrations: manifest, SchemaSHA256: schema, Sources: []upgradecompat.SourceEdge{{Source: fresh, Migrations: empty, SchemaSHA256: sourceSchema, Mode: upgradecompat.Maintenance}}}}}
				return f.AddStable(t, version, int64(sequence), commit, trustfixture.JSON(t, declaration))
			}
			decoy := release("1.0.9", 9, strings.Repeat("d", 40), releaseidentity.Hash([]byte("another fresh catalog")))
			target := release("1.0.1", 1, strings.Repeat("a", 40), inspected.CatalogDigest)
			request := Request{Store: cfg, BundleDirectory: writeBridgeBundle(t, f, []trustfixture.SignedRelease{decoy, target}, nil), Pinned: f.Pinned, Migrations: store.MigrationsFS, MigrationDirectory: "migrations/" + string(engine), Mode: Migrate, AllowMigrations: true, RootKey: bytes.Repeat([]byte{37}, crypto.KeySize)}
			verify := func(node upgradecompat.VerifiedNode) error {
				if !node.Valid() || node.Identity() != target.Identity {
					return errors.New("different test build")
				}
				return nil
			}
			// Migrate stops after the schema write: the upgrade is journaled and unfinished.
			if _, err := run(t.Context(), request, target.Material.Compatibility, upgrade.Production, verify); err != nil {
				t.Fatal(err)
			}
			stored, err := upgrade.InspectControl(t.Context(), cfg)
			if err != nil || stored.Pending == nil || stored.Pending.Phase != upgrade.SchemaApplied || stored.Pending.RouteSource != fresh {
				t.Fatalf("the migrate run must leave the fresh-genesis upgrade unfinished: %+v %v", stored.Pending, err)
			}
			request.Mode = Boot
			result, err := run(t.Context(), request, target.Material.Compatibility, upgrade.Production, verify)
			if err != nil || !result.Admission.Valid() {
				t.Fatalf("the unfinished upgrade must resume from its own genesis source: %v", err)
			}
		})
	}
}
