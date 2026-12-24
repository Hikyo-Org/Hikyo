package isolation

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/devupgrade"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/rowsec"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

// Fixtures connect as the table owner, which row-level security does not bind. A
// statement that forgets its org would pass here and fail on a server with
// HIKYO_DB_RUNTIME, so this package's tests treat it as an error.
func init() { rowsec.Strict.Store(true) }

var isolationAdmissions sync.Map
var isolationCustody sync.Map

// fixtureCustody is the signed bundle a fixture database was admitted with.
type fixtureCustody struct {
	material devupgrade.Material
	// stateDirectory holds the installation's private development custody. It is
	// empty for a template copy, which has public evidence only.
	stateDirectory string
}

// openIsolationFixture opens a copy of the shared schema template, admitted by
// the signed development gate under its own root key. Its hierarchy and every
// later keyring load share the same test custody. PostgreSQL gets a database of
// its own: cfg.DSN only names the server, and db.PG().Config() names the copy.
// Copies share one instance ID and release root, so a test opens at most one;
// a further database comes from openDistinctIsolationFixture.
func openIsolationFixture(t *testing.T, cfg store.Config) (*store.DB, error) {
	t.Helper()
	return openIsolationFixtureWith(t, cfg, func(gated upgrade.Config, directory string, root []byte) (upgrade.Admission, upgrade.Config, fixtureCustody) {
		authority, copied, material := gatefixture.PrepareTemplateWithMaterial(t, gated, store.MigrationsFS, directory, root)
		return authority, copied, fixtureCustody{material: material}
	})
}

// openDistinctIsolationFixture replays every migration into a fresh database,
// so the result is an installation of its own. Tests need it for a second
// instance, or to restore, which reopens the private custody.
func openDistinctIsolationFixture(t *testing.T, cfg store.Config) (*store.DB, error) {
	t.Helper()
	if cfg.Engine == store.EnginePostgres {
		cfg.DSN = freshPostgres(t)
	}
	return openIsolationFixtureWith(t, cfg, func(gated upgrade.Config, directory string, root []byte) (upgrade.Admission, upgrade.Config, fixtureCustody) {
		authority, material := gatefixture.PrepareWithMaterial(t, gated, store.MigrationsFS, directory, root)
		return authority, gated, fixtureCustody{material: material, stateDirectory: filepath.Dir(filepath.Dir(material.Directory))}
	})
}

func openIsolationFixtureWith(t *testing.T, cfg store.Config, prepare func(upgrade.Config, string, []byte) (upgrade.Admission, upgrade.Config, fixtureCustody)) (*store.DB, error) {
	t.Helper()
	root, err := crypto.GenerateRootKey()
	if err != nil {
		return nil, err
	}
	defer crypto.Zero(root)
	authority, gated, custody := prepare(upgrade.Config{Engine: releaseidentity.Engine(cfg.Engine), Path: cfg.Path, DSN: cfg.DSN}, "migrations/"+string(cfg.Engine), bytes.Clone(root))
	cfg.DSN = gated.DSN
	db, err := store.Open(t.Context(), cfg, authority)
	if err != nil {
		return nil, err
	}
	isolationAdmissions.Store(db, authority)
	isolationCustody.Store(db, custody)
	t.Cleanup(func() { isolationAdmissions.Delete(db); isolationCustody.Delete(db) })
	loadAndRegisterKeyring(t, db, bytes.Clone(root))
	return db, nil
}

// custodyOf returns the custody db was admitted with.
func custodyOf(t *testing.T, db *store.DB) fixtureCustody {
	t.Helper()
	value, ok := isolationCustody.Load(db)
	if !ok {
		t.Fatal("fixture has no signed bundle custody")
	}
	custody, ok := value.(fixtureCustody)
	if !ok {
		t.Fatal("invalid isolation custody registry entry")
	}
	return custody
}

func isolationAdmission(t *testing.T, db *store.DB) upgrade.Admission {
	t.Helper()
	value, ok := isolationAdmissions.Load(db)
	if !ok {
		t.Fatal("peer requires admission from the original signed gate")
	}
	authority, ok := value.(upgrade.Admission)
	if !ok {
		t.Fatal("invalid isolation admission registry entry")
	}
	return authority
}

// openBootedIsolationFixture repeats authenticated admission using the server's
// persisted custody. It cannot substitute a new trust root for a populated DB.
func openBootedIsolationFixture(t *testing.T, cfg *config.Config) (*store.DB, error) {
	t.Helper()
	root, err := crypto.ReadRootKey(cfg.RootKeyFile, "")
	if err != nil {
		return nil, err
	}
	defer crypto.Zero(root)
	stateDir := cfg.Upgrade.StateDirectory
	if stateDir == "" {
		t.Fatal("boot fixture must explicitly name its development custody directory")
	}
	material, err := devupgrade.Open(t.Context(), stateDir)
	if err != nil {
		return nil, err
	}
	result, err := upgradegate.RunDevelopment(t.Context(), upgradegate.Request{
		Store:           upgrade.Config{Engine: releaseidentity.Engine(cfg.Store.Engine), Path: cfg.Store.Path, DSN: cfg.Store.DSN},
		BundleDirectory: material.Directory, Pinned: material.Pinned,
		Migrations: store.MigrationsFS, MigrationDirectory: "migrations/" + string(cfg.Store.Engine),
		Mode: upgradegate.Boot, AllowMigrations: cfg.AutoMigrate, RootKey: root,
	})
	if err != nil {
		return nil, err
	}
	db, err := store.Open(t.Context(), retentionStoreConfig(cfg), result.Admission)
	if err != nil {
		return nil, err
	}
	isolationAdmissions.Store(db, result.Admission)
	t.Cleanup(func() { isolationAdmissions.Delete(db) })
	return db, nil
}

func isolationCustodyDirectory(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}
