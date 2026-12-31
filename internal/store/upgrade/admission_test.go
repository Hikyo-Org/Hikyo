package upgrade

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/jackc/pgx/v5"
)

func signedAdmissionFixture(t *testing.T, cfg Config) (State, upgradecompat.VerifiedNode, Admission) {
	t.Helper()
	if err := migrateFixture(t, cfg); err != nil {
		t.Fatal(err)
	}
	manifest, err := PinnedLegacyManifest(cfg.Engine)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := PinnedLegacySchemaDigest(cfg.Engine)
	if err != nil {
		t.Fatal(err)
	}
	f := testfixture.New(t)
	declaration := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: "1.0.0", Sequence: 1, Commit: strings.Repeat("a", 40), Engines: []upgradecompat.EngineDeclaration{{Migrations: manifest, SchemaSHA256: schema, Sources: []upgradecompat.SourceEdge{}}}}
	signed := f.AddStable(t, declaration.Version, 1, declaration.Commit, testfixture.JSON(t, declaration))
	snapshot := f.Snapshot(t)
	verified, err := releasetrust.VerifyStable(snapshot, signed.Material)
	if err != nil {
		t.Fatal(err)
	}
	node, err := upgradecompat.Bind(verified, signed.Material.Compatibility)
	if err != nil {
		t.Fatal(err)
	}
	op := legacyOperation(t, cfg, manifest)
	op.Target = node.Identity()
	op.TargetMigrationDigest, err = manifest.Digest()
	if err != nil {
		t.Fatal(err)
	}
	op.TargetSchemaDigest = schema
	op.Acceptance.Floor = snapshot.Floor()
	op.Acceptance.ReleaseRootDigest = releaseidentity.Hash(f.Pinned.Root)
	var state State
	var admission Admission
	err = WithLock(t.Context(), cfg, func(s *Session) error {
		var err error
		state, err = s.Bootstrap(t.Context(), manifest, op, Production)
		if err != nil {
			return err
		}
		if _, err := s.Admit(t.Context(), state, node); !errors.Is(err, ErrConflict) {
			t.Fatalf("maintenance admitted: %v", err)
		}
		for _, phase := range []Phase{SchemaWriteStarted, SchemaApplied, Healthy} {
			state, err = s.Advance(t.Context(), state, phase)
			if err != nil {
				return err
			}
		}
		if _, err := s.Admit(t.Context(), state, upgradecompat.VerifiedNode{}); !errors.Is(err, ErrConflict) {
			t.Fatalf("unsigned state admitted: %v", err)
		}
		admission, err = s.Admit(t.Context(), state, node)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return state, node, admission
}

func TestRuntimeAdmissionDrainsTransactionsAndNeverRefreshesOldAuthority(t *testing.T) {
	both(t, func(t *testing.T, cfg Config) {
		state, _, admission := signedAdmissionFixture(t, cfg)
		raw, err := open(cfg, false)
		if err != nil {
			t.Fatal(err)
		}
		stamp := "2099-01-01T00:00:00Z"
		if _, err := raw.ExecContext(t.Context(), `INSERT INTO singleton_leases(name,owner,fence_token,acquired_at,expires_at) VALUES('probe','old-process',7,$1,$1)`, stamp); err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		var release func() error
		if cfg.Engine == releaseidentity.SQLite {
			guard, err := admission.LockSQLite(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			db, err := open(cfg, false)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := guard.Check(t.Context(), tx); err != nil {
				t.Fatal(err)
			}
			release = func() error { return errors.Join(tx.Rollback(), guard.Close()) }
		} else {
			conn, err := pgx.Connect(t.Context(), cfg.DSN)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(t.Context())
			tx, err := admission.BeginPostgres(t.Context(), conn, pgx.TxOptions{IsoLevel: pgx.Serializable})
			if err != nil {
				t.Fatal(err)
			}
			release = func() error { return tx.Rollback(t.Context()) }
		}
		nextOp := nextOperation(state)
		nextOp.Acceptance.ReleaseRootDigest = state.ReleaseRootDigest
		nextOp.Acceptance.Floor = state.Floor
		nextOp.Acceptance.Floor.HighestReleaseSequence = int64(nextOp.Target.Sequence)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		err = WithLock(ctx, cfg, func(s *Session) error { _, err := s.Prepare(ctx, state, nextOp); return err })
		cancel()
		if err == nil {
			t.Fatal("maintenance completed before admitted transaction settled")
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
		err = WithLock(t.Context(), cfg, func(s *Session) error {
			next, err := s.Prepare(t.Context(), state, nextOp)
			if err != nil {
				return err
			}
			for _, phase := range []Phase{SchemaWriteStarted, SchemaApplied, Healthy} {
				next, err = s.Advance(t.Context(), next, phase)
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		var token int64
		if err := raw.QueryRowContext(t.Context(), `SELECT fence_token FROM singleton_leases WHERE name='probe'`).Scan(&token); err != nil {
			t.Fatal(err)
		}
		if token != 8 {
			t.Fatalf("maintenance did not invalidate old singleton token atomically: %d", token)
		}
		if cfg.Engine == releaseidentity.SQLite {
			guard, err := admission.LockSQLite(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer guard.Close()
			db, err := open(cfg, false)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := guard.Check(t.Context(), tx); !errors.Is(err, ErrConflict) {
				t.Fatalf("old process regained authority: %v", err)
			}
		} else {
			conn, err := pgx.Connect(t.Context(), cfg.DSN)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(t.Context())
			if _, err := admission.BeginPostgres(t.Context(), conn, pgx.TxOptions{}); !errors.Is(err, ErrConflict) {
				t.Fatalf("old process regained authority: %v", err)
			}
		}
	})
}

// fenceFixture returns an admitted PostgreSQL runtime, the next maintenance step
// and a way to open independent sessions on the same database.
func fenceFixture(t *testing.T) (Config, State, Admission, func(context.Context, *Session) error, func() *pgx.Conn) {
	t.Helper()
	cfg := testConfig(t, releaseidentity.Postgres)
	state, _, admission := signedAdmissionFixture(t, cfg)
	op := nextOperation(state)
	op.Acceptance.ReleaseRootDigest = state.ReleaseRootDigest
	op.Acceptance.Floor = state.Floor
	op.Acceptance.Floor.HighestReleaseSequence = int64(op.Target.Sequence)
	prepare := func(ctx context.Context, s *Session) error { _, err := s.Prepare(ctx, state, op); return err }
	connect := func() *pgx.Conn {
		t.Helper()
		conn, err := pgx.Connect(t.Context(), cfg.DSN)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	return cfg, state, admission, prepare, connect
}

// awaitFenceWaiter returns once a session of this database waits for mode on
// upgrade_control, and fails if the waiter under test finishes instead.
func awaitFenceWaiter(t *testing.T, conn *pgx.Conn, mode string, done <-chan error) {
	t.Helper()
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("finished without waiting for %s: %v", mode, err)
		case <-time.After(5 * time.Millisecond):
		}
		if err := conn.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted AND mode=$1
 AND relation='upgrade_control'::regclass AND database=(SELECT oid FROM pg_database WHERE datname=current_database()))`, mode).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
}

// A transaction that arrives while the fence is held waits, and must then see
// the state the fence committed. A snapshot older than the fence would admit it.
func TestAdmissionAfterFenceReadsTheCommittedState(t *testing.T) {
	for _, isolation := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(isolation), func(t *testing.T) {
			cfg, _, admission, prepare, connect := fenceFixture(t)
			late, probe := connect(), connect()
			admitted := make(chan error, 1)
			if err := WithLock(t.Context(), cfg, func(s *Session) error {
				s.beforeCommit = func() error {
					go func() {
						_, err := admission.BeginPostgres(t.Context(), late, pgx.TxOptions{IsoLevel: isolation, AccessMode: pgx.ReadOnly})
						admitted <- err
					}()
					awaitFenceWaiter(t, probe, "RowShareLock", admitted)
					return nil
				}
				return prepare(t.Context(), s)
			}); err != nil {
				t.Fatal(err)
			}
			if err := <-admitted; !errors.Is(err, ErrConflict) {
				t.Fatalf("transaction queued behind the fence was not refused: %v", err)
			}
			if status := late.PgConn().TxStatus(); status != 'I' {
				t.Fatalf("refused transaction left status %q", status)
			}
		})
	}
}

// A snapshot from before the fence lock could hide what the fence committed.
func TestGuardRefusesTransactionWithSnapshot(t *testing.T) {
	_, _, admission, _, connect := fenceFixture(t)
	conn := connect()
	for _, early := range []struct {
		statement string
		refused   bool
	}{{"LOCK TABLE upgrade_nonces IN ACCESS SHARE MODE", false}, {"SELECT 1", true}} {
		tx, err := conn.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.Serializable, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), early.statement); err != nil {
			t.Fatal(err)
		}
		if err := admission.GuardPostgres(t.Context(), tx); (err != nil) != early.refused {
			t.Errorf("guard after %q: %v, want refused=%v", early.statement, err, early.refused)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// Releases before the table fence hold FOR SHARE on the control row, which also
// takes ROW SHARE on its table.
func TestFenceWaitsForOldReleaseTransaction(t *testing.T) {
	cfg, _, _, prepare, connect := fenceFixture(t)
	old, err := connect().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(t.Context(), snapshotSQL+" FOR SHARE OF c"); err != nil {
		t.Fatal(err)
	}
	fenced := make(chan error, 1)
	go func() {
		fenced <- WithLock(t.Context(), cfg, func(s *Session) error { return prepare(t.Context(), s) })
	}()
	awaitFenceWaiter(t, connect(), "ExclusiveLock", fenced)
	if err := old.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-fenced; err != nil {
		t.Fatal(err)
	}
}

// A database or role default must not turn writes into read-only transactions.
func TestAdmissionStatesReadWriteByDefault(t *testing.T) {
	cfg, _, admission, _, _ := fenceFixture(t)
	dsn, err := url.Parse(cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	query := dsn.Query()
	query.Set("default_transaction_read_only", "on")
	dsn.RawQuery = query.Encode()
	conn, err := pgx.Connect(t.Context(), dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := admission.BeginPostgres(t.Context(), conn, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var fallback, actual string
	if err := tx.QueryRow(t.Context(), "SELECT current_setting('default_transaction_read_only'), current_setting('transaction_read_only')").Scan(&fallback, &actual); err != nil {
		t.Fatal(err)
	}
	if fallback != "on" || actual != "off" {
		t.Fatalf("default=%s transaction_read_only=%s, want on and off", fallback, actual)
	}
}

// Admission folds these rows into the control read. Each must still refuse.
func TestAdmissionRefusesChangedIdentityOrEpoch(t *testing.T) {
	cfg, _, admission, _, connect := fenceFixture(t)
	db := connect()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.Exec(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	admit := func(dsn string) error {
		t.Helper()
		conn, err := pgx.Connect(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(t.Context()) }()
		_, err = admission.BeginPostgres(t.Context(), conn, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		return err
	}
	if err := admit(cfg.DSN); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{
		"UPDATE instance_identity SET identity='ins_other'",
		"DELETE FROM instance_identity",
		"UPDATE auth_instance_state SET credential_epoch=-1",
		"UPDATE auth_instance_state SET restore_epoch=credential_epoch+1",
		"DELETE FROM auth_instance_state",
	} {
		exec("CREATE TABLE saved_identity AS TABLE instance_identity")
		exec("CREATE TABLE saved_epoch AS TABLE auth_instance_state")
		exec(change)
		if admit(cfg.DSN) == nil {
			t.Errorf("admitted after %q", change)
		}
		exec("DELETE FROM instance_identity; INSERT INTO instance_identity TABLE saved_identity; DROP TABLE saved_identity")
		exec("DELETE FROM auth_instance_state; INSERT INTO auth_instance_state TABLE saved_epoch; DROP TABLE saved_epoch")
		if err := admit(cfg.DSN); err != nil {
			t.Fatalf("not restored after %q: %v", change, err)
		}
	}

	// A standby answers true here. Shadowing the function stands in for one.
	exec("CREATE FUNCTION public.pg_is_in_recovery() RETURNS boolean LANGUAGE sql AS 'SELECT true'")
	standby, err := url.Parse(cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	query := standby.Query()
	query.Set("search_path", "public,pg_catalog")
	standby.RawQuery = query.Encode()
	if err := admit(standby.String()); !errors.Is(err, ErrConflict) {
		t.Fatalf("standby admitted: %v", err)
	}
}

// A running server stays with the database it started on. The next start admits
// the copy without any other step: that is the way on after a move or a restore.
func TestPostgresAdmissionBelongsToOneDatabase(t *testing.T) {
	cfg := testConfig(t, releaseidentity.Postgres)
	state, node, admission := signedAdmissionFixture(t, cfg)
	admit := func(admission Admission, dsn string) error {
		t.Helper()
		conn, err := pgx.Connect(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(t.Context()) }()
		tx, err := admission.BeginPostgres(t.Context(), conn, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			return err
		}
		return tx.Rollback(t.Context())
	}

	source, err := url.Parse(cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimPrefix(source.Path, "/")
	maintenance := *source
	maintenance.Path = "/postgres"
	admin, err := pgx.Connect(t.Context(), maintenance.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+pgx.Identifier{name + "_copy"}.Sanitize()+" TEMPLATE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+pgx.Identifier{name + "_copy"}.Sanitize()+" WITH (FORCE)")
	})
	moved := *source
	moved.Path += "_copy"
	if err := admit(admission, moved.String()); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "restart Hikyo to admit it") {
		t.Fatalf("copy admitted by the running server: %v", err)
	}
	var restarted Admission
	if err := WithLock(t.Context(), Config{Engine: releaseidentity.Postgres, DSN: moved.String()}, func(s *Session) error {
		var err error
		restarted, err = s.Admit(t.Context(), state, node)
		return err
	}); err != nil {
		t.Fatalf("start on the copy: %v", err)
	}
	if err := admit(restarted, moved.String()); err != nil {
		t.Fatalf("copy refused after the start: %v", err)
	}
	if err := admit(restarted, cfg.DSN); !errors.Is(err, ErrConflict) {
		t.Fatalf("first database still admitted after the move: %v", err)
	}

	// Another server can give a database the same OID. Shadowing the function
	// stands in for one.
	owner, err := pgx.Connect(t.Context(), cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(context.Background()) }()
	if _, err := owner.Exec(t.Context(), "CREATE FUNCTION public.pg_control_system(OUT system_identifier bigint) LANGUAGE sql AS 'SELECT 1::bigint'"); err != nil {
		t.Fatal(err)
	}
	other := *source
	query := other.Query()
	query.Set("search_path", "public,pg_catalog")
	other.RawQuery = query.Encode()
	if err := admit(admission, other.String()); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "restart Hikyo to admit it") {
		t.Fatalf("another server admitted: %v", err)
	}
	if err := admit(admission, cfg.DSN); err != nil {
		t.Fatalf("admitted database refused: %v", err)
	}
}

// While a transaction outlasts a fence attempt, the fence steps aside and the
// transactions queued behind it proceed. It still completes afterwards.
func TestFenceStepsAsideForLongTransactions(t *testing.T) {
	cfg, _, admission, prepare, connect := fenceFixture(t)
	long, err := admission.BeginPostgres(t.Context(), connect(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	probe, second := connect(), connect()
	fenced := make(chan error, 1)
	go func() {
		fenced <- WithLock(t.Context(), cfg, func(s *Session) error { return prepare(t.Context(), s) })
	}()
	awaitFenceWaiter(t, probe, "ExclusiveLock", fenced)
	queued, err := admission.BeginPostgres(t.Context(), second, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("transaction queued behind a blocked fence attempt: %v", err)
	}
	select {
	case err := <-fenced:
		t.Fatalf("fence finished before the open transactions settled: %v", err)
	default:
	}
	if err := errors.Join(queued.Rollback(t.Context()), long.Rollback(t.Context())); err != nil {
		t.Fatal(err)
	}
	if err := <-fenced; err != nil {
		t.Fatal(err)
	}
	if _, err := admission.BeginPostgres(t.Context(), second, pgx.TxOptions{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("transaction admitted after the fence: %v", err)
	}
}

// Every healthy boot refreshes trust. It changes nothing admission compares, so
// it neither waits for the other nodes' transactions nor stops theirs.
func TestRefreshTrustDoesNotFenceRuntimes(t *testing.T) {
	cfg, state, admission, _, connect := fenceFixture(t)
	open, err := admission.BeginPostgres(t.Context(), connect(), pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		t.Fatal(err)
	}
	if err := WithLock(t.Context(), cfg, func(s *Session) error {
		_, err := s.RefreshTrust(t.Context(), state, state.Floor, state.ReleaseRootDigest)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := open.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	next, err := admission.BeginPostgres(t.Context(), connect(), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("trust refresh changed what admission compares: %v", err)
	}
	if err := next.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
}
