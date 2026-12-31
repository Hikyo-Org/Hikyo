package service

import (
	"bytes"
	"embed"
	"sync"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/rowsec"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

// Fixtures connect as the table owner, which row-level security does not bind. A
// statement that forgets its org would pass here and fail on a server with
// HIKYO_DB_RUNTIME, so this package's tests treat it as an error.
func init() { rowsec.Strict.Store(true) }

var serviceFixtureRoots sync.Map

// openServiceFixture admits a fresh database through the real signed gate.
// The gate initializes its hierarchy, so later keyring loads must use this
// exact root. The map stores test custody only, never admission authority.
func openServiceFixture(t testing.TB, cfg store.Config) (*store.DB, error) {
	t.Helper()
	db, _, err := openServiceFixtureAdmission(t, cfg)
	return db, err
}

// Benchmarks that restore a closed fixture must reuse its original signed
// admission, including the installation trust domain and release root. They
// reopen by cfg, so they stay on SQLite: a PostgreSQL fixture's own database is
// named only by the config the fixture returns.
func openServiceFixtureAdmission(t testing.TB, cfg store.Config) (*store.DB, upgrade.Admission, error) {
	t.Helper()
	return openServiceFixtureWith(t, cfg, gatefixture.PrepareTemplate)
}

// openDistinctServiceFixture admits a second database in one test, which needs
// its own installation identity rather than another template copy.
func openDistinctServiceFixture(t testing.TB, cfg store.Config) (*store.DB, error) {
	t.Helper()
	db, _, err := openServiceFixtureWith(t, cfg, preparedInPlace)
	return db, err
}

// preparedInPlace is Prepare shaped like PrepareTemplate: it boots the caller's
// own database, so the config stays as given.
func preparedInPlace(t testing.TB, cfg upgrade.Config, migrations embed.FS, directory string, root []byte) (upgrade.Admission, upgrade.Config) {
	t.Helper()
	return gatefixture.Prepare(t, cfg, migrations, directory, root), cfg
}

func openServiceFixtureWith(t testing.TB, cfg store.Config, prepare func(testing.TB, upgrade.Config, embed.FS, string, []byte) (upgrade.Admission, upgrade.Config)) (*store.DB, upgrade.Admission, error) {
	t.Helper()
	root, err := crypto.GenerateRootKey()
	if err != nil {
		return nil, upgrade.Admission{}, err
	}
	admission, gated := prepare(t, upgrade.Config{Engine: releaseidentity.Engine(cfg.Engine), Path: cfg.Path, DSN: cfg.DSN}, store.MigrationsFS, "migrations/"+string(cfg.Engine), bytes.Clone(root))
	cfg.DSN = gated.DSN
	db, err := openAdmittedServiceFixture(t, cfg, root, admission)
	return db, admission, err
}

func openAdmittedServiceFixture(t testing.TB, cfg store.Config, root []byte, admission upgrade.Admission) (*store.DB, error) {
	t.Helper()
	db, err := store.Open(t.Context(), cfg, admission)
	if err != nil {
		crypto.Zero(root)
		return nil, err
	}
	serviceFixtureRoots.Store(db, root)
	t.Cleanup(func() { serviceFixtureRoots.Delete(db); crypto.Zero(root) })
	return db, nil
}

func serviceFixtureRoot(t testing.TB, db *store.DB) []byte {
	t.Helper()
	value, ok := serviceFixtureRoots.Load(db)
	if !ok {
		t.Fatal("service keyring requires root from admitted fixture")
	}
	root, ok := value.([]byte)
	if !ok {
		t.Fatal("invalid service fixture custody")
	}
	return bytes.Clone(root)
}
