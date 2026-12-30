package upgradegate

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture/racesqlite"
	"github.com/jackc/pgx/v5"
)

func gateConfig(t *testing.T, engine releaseidentity.Engine) upgrade.Config {
	t.Helper()
	if engine == releaseidentity.SQLite {
		// Every SQLite store in this package starts here, on the test's own goroutine.
		racesqlite.Skip(t)
		return upgrade.Config{Engine: engine, Path: filepath.Join(t.TempDir(), "gate.db")}
	}
	dsn := os.Getenv("HIKYO_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("HIKYO_TEST_POSTGRES_DSN required for real PostgreSQL acceptance")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("fixture requires PostgreSQL URL")
	}
	admin, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("hikyo_gate_%x", mathrand.Uint64())
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		_ = admin.Close(ctx)
	})
	u.Path = "/" + name
	check, err := pgx.Connect(t.Context(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	var actual string
	err = check.QueryRow(t.Context(), "SELECT current_database()").Scan(&actual)
	_ = check.Close(t.Context())
	if err != nil || actual != name {
		t.Fatal("scratch fixture connected to wrong database")
	}
	return upgrade.Config{Engine: engine, DSN: u.String()}
}

// GateCurrentSchemaForTest derives the current-target fixture catalog from the
// embedded migrations, never the immutable historical genesis pin.
// The separate scratch database leaves the gate's fresh source untouched.
// The digest is derived once per engine: it depends only on the embedded
// migrations, and replaying them under -race costs about 15s on SQLite (#1927).
func GateCurrentSchemaForTest(t *testing.T, engine releaseidentity.Engine) releaseidentity.Digest {
	t.Helper()
	currentSchemas.Lock()
	defer currentSchemas.Unlock()
	if digest, ok := currentSchemas.digests[engine]; ok {
		return digest
	}
	_, catalog, err := upgrade.BuildScratchSchema(t.Context(), gateConfig(t, engine), store.MigrationsFS, "migrations/"+string(engine))
	if err != nil {
		t.Fatal(err)
	}
	currentSchemas.digests[engine] = catalog.Digest()
	return currentSchemas.digests[engine]
}

var currentSchemas = struct {
	sync.Mutex
	digests map[releaseidentity.Engine]releaseidentity.Digest
}{digests: map[releaseidentity.Engine]releaseidentity.Digest{}}

func signedFreshGate(t *testing.T, engine releaseidentity.Engine) (Request, []byte, func(upgradecompat.VerifiedNode) error) {
	t.Helper()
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
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}, Migrations: empty, SchemaSHA256: inspected.CatalogDigest}
	fixture := testfixture.Write(t, source, []testfixture.Target{{Version: "1.0.1", Sequence: 1, Commit: strings.Repeat("a", 40), Migrations: manifest, SchemaSHA256: schema}})
	claim, err := os.ReadFile(filepath.Join(fixture.Directory, "releases", string(fixture.Target.ManifestSHA256), "upgrade-compatibility.json"))
	if err != nil {
		t.Fatal(err)
	}
	request := Request{Store: cfg, BundleDirectory: fixture.Directory, Pinned: fixture.Pinned, Migrations: store.MigrationsFS, MigrationDirectory: "migrations/" + string(engine), Mode: Migrate, RootKey: bytes.Repeat([]byte{37}, crypto.KeySize)}
	verify := func(node upgradecompat.VerifiedNode) error {
		if !node.Valid() || node.Identity() != fixture.Target {
			return errors.New("different test build")
		}
		return nil
	}
	return request, claim, verify
}

func TestFreshGatePersistsSchemaOnlyAndRefusesDifferentResume(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			request, claim, verify := signedFreshGate(t, engine)
			result, err := run(t.Context(), request, claim, upgrade.Production, verify)
			if err != nil {
				t.Fatal(err)
			}
			if !result.SchemaOnly || !result.State.Maintenance || result.State.Pending.Phase != upgrade.SchemaApplied {
				t.Fatalf("migrate claimed runtime readiness: %+v", result)
			}
			stored, err := upgrade.InspectControl(t.Context(), request.Store)
			if err != nil || stored.Pending.Phase != upgrade.SchemaApplied {
				t.Fatalf("missing durable boundary: %v", err)
			}
			if _, err := run(t.Context(), request, claim, upgrade.LocalDevelopment, verify); err == nil {
				t.Fatal("production source adopted by development")
			}
			if _, err := run(t.Context(), request, append(bytes.Clone(claim), ' '), upgrade.Production, verify); err == nil {
				t.Fatal("different exact embedded declaration resumed")
			}
			after, err := upgrade.InspectControl(t.Context(), request.Store)
			if err != nil || after.Generation != stored.Generation || after.Pending.Phase != stored.Pending.Phase {
				t.Fatalf("refused resume changed state: %v", err)
			}
			again, err := run(t.Context(), request, claim, upgrade.Production, verify)
			if err != nil || again.State.Generation != stored.Generation || !again.SchemaOnly {
				t.Fatalf("exact schema-only resume: %v", err)
			}
			request.Mode = Boot
			booted, err := run(t.Context(), request, claim, upgrade.Production, verify)
			if err != nil || !booted.Admission.Valid() || booted.State.Maintenance || booted.State.Pending.Phase != upgrade.Healthy {
				t.Fatalf("candidate health/admission: %v", err)
			}
			restarted, err := run(t.Context(), request, claim, upgrade.Production, verify)
			if err != nil || !restarted.Admission.Valid() || restarted.State.Generation != booted.State.Generation {
				t.Fatalf("healthy restart: %v", err)
			}
			request.RootKey = bytes.Repeat([]byte{99}, crypto.KeySize)
			if _, err := run(t.Context(), request, claim, upgrade.Production, verify); err == nil {
				t.Fatal("wrong root admitted healthy restart")
			}

		})
	}
}

func TestFreshGateInvalidTrustAndRootHaveNoDatastoreEffects(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			request, claim, verify := signedFreshGate(t, engine)
			badRoot := request
			badRoot.RootKey = nil
			badRoot.Mode = Boot
			if _, err := run(t.Context(), badRoot, claim, upgrade.Production, verify); err == nil {
				t.Fatal("missing root accepted")
			}
			request.Pinned.RecoveryPublicKey = []byte("not a public key")
			if _, err := run(t.Context(), request, claim, upgrade.Production, verify); err == nil {
				t.Fatal("invalid root signature accepted")
			}
			if _, err := upgrade.InspectControl(t.Context(), request.Store); !errors.Is(err, upgrade.ErrAbsent) {
				t.Fatalf("refused trust created control state: %v", err)
			}
			if engine == releaseidentity.SQLite {
				if _, err := os.Stat(request.Store.Path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("refused trust created SQLite file")
				}
			}
		})
	}
}

// A resume re-derives the journaled route from its digest, and the journal's route length must
// still agree with it: the journal is an unauthenticated row, and its length decides when
// maintenance ends. A tampered length is a conflict and changes nothing.
func TestResumeRefusesATamperedRouteLength(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			request, claim, verify := signedFreshGate(t, engine)
			if _, err := run(t.Context(), request, claim, upgrade.Production, verify); err != nil {
				t.Fatal(err)
			}
			stored, err := upgrade.InspectControl(t.Context(), request.Store)
			if err != nil || stored.Pending == nil || stored.Pending.RouteLength != 1 {
				t.Fatalf("the migrate run must leave a one-hop pending operation: %+v %v", stored.Pending, err)
			}
			tampered := *stored.Pending
			tampered.RouteLength = 2
			raw, err := json.Marshal(tampered, jsonwire.Stable)
			if err != nil {
				t.Fatal(err)
			}
			driver, dsn := "pgx", request.Store.DSN
			if engine == releaseidentity.SQLite {
				driver, dsn = "sqlite", request.Store.Path
			}
			db, err := sql.Open(driver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if _, err := db.ExecContext(t.Context(), `UPDATE upgrade_pending SET operation_json=$1 WHERE singleton=1`, string(raw)); err != nil {
				t.Fatal(err)
			}
			if _, err := run(t.Context(), request, claim, upgrade.Production, verify); !errors.Is(err, upgrade.ErrConflict) {
				t.Fatalf("a journaled route length that differs from the route must be a conflict: %v", err)
			}
			after, err := upgrade.InspectControl(t.Context(), request.Store)
			if err != nil || after.Generation != stored.Generation || after.Pending.Phase != stored.Pending.Phase || after.Pending.RouteLength != 2 {
				t.Fatalf("the refused resume changed the state: %+v %v", after.Pending, err)
			}
		})
	}
}

// CopyStoreForTest is the operator's copy of an idle database, taken before an upgrade.
func CopyStoreForTest(t *testing.T, cfg upgrade.Config) upgrade.Config {
	t.Helper()
	if cfg.Engine == releaseidentity.SQLite {
		copied := filepath.Join(t.TempDir(), "copy.db")
		for _, suffix := range []string{"", "-wal", "-shm"} {
			raw, err := os.ReadFile(cfg.Path + suffix)
			if errors.Is(err, os.ErrNotExist) && suffix != "" {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(copied+suffix, raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
		return upgrade.Config{Engine: cfg.Engine, Path: copied}
	}
	source, err := url.Parse(cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(t.Context(), os.Getenv("HIKYO_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("hikyo_gate_copy_%x", mathrand.Uint64())
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+" TEMPLATE "+pgx.Identifier{strings.TrimPrefix(source.Path, "/")}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		_ = admin.Close(ctx)
	})
	source.Path = "/" + name
	return upgrade.Config{Engine: cfg.Engine, DSN: source.String()}
}

// rawStore opens the fixture's datastore beside the gate.
func rawStore(t *testing.T, cfg upgrade.Config) *sql.DB {
	t.Helper()
	driver, dsn := "pgx", cfg.DSN
	if cfg.Engine == releaseidentity.SQLite {
		driver, dsn = "sqlite", store.SQLiteDSN(cfg.Path)
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func storeAdministrator(t *testing.T, cfg upgrade.Config) {
	t.Helper()
	if _, err := rawStore(t, cfg).ExecContext(t.Context(), "INSERT INTO principals(id,kind,created_at) VALUES('usr_first','human','2026-09-05T00:00:00Z')"); err != nil {
		t.Fatal(err)
	}
}

func requireAdministrator(t *testing.T, cfg upgrade.Config) {
	t.Helper()
	var count int
	if err := rawStore(t, cfg).QueryRowContext(t.Context(), "SELECT count(*) FROM principals WHERE id='usr_first'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("administrator lost: %d %v", count, err)
	}
}

// RewritePending records the running upgrade differently.
func RewritePending(t *testing.T, cfg upgrade.Config, mutate func(*upgrade.Operation)) {
	t.Helper()
	state, err := upgrade.InspectControl(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	mutate(state.Pending)
	raw, err := json.Marshal(state.Pending, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	driver, dsn := "pgx", cfg.DSN
	if cfg.Engine == releaseidentity.SQLite {
		driver, dsn = "sqlite", store.SQLiteDSN(cfg.Path)
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `UPDATE upgrade_pending SET operation_json=$1 WHERE singleton=1`, string(raw)); err != nil {
		t.Fatal(err)
	}
}
