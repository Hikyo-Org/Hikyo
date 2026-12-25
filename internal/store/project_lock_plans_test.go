package store

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
)

// After the project lock a write reads small tables through their indexes, also
// when ordinary reads made PostgreSQL cache a table scan for the same statement
// on the same connection. Reads and other writes keep the server's setting, and
// nothing is left on the connection for its next user.
func TestProjectLockReadsSmallTablesThroughIndexes(t *testing.T) {
	t.Parallel()
	cfg := ownedAdmissionConfig(t, EnginePostgres)
	cfg.PostgresPoolMax = 1 // every transaction below uses the same connection
	db, cfg, err := admittedStoreFixtureConfig(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()
	if _, err := owner.Exec(ctx, `INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('org_1', 'o', TRUE, '{}', now());
		INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_1', 'org_1', 'p', now());
		INSERT INTO principals (id, kind, created_at) SELECT 'usr_'||g, 'human', now() FROM generate_series(1,5) g;
		ANALYZE principals`); err != nil {
		t.Fatal(err)
	}
	read := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	write := pgx.TxOptions{IsoLevel: pgx.Serializable}
	begin := func(options pgx.TxOptions) *PostgresTransaction {
		t.Helper()
		tx, err := db.BeginPostgres(ctx, options)
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	// lock repeats pgProjects.Lock, which needs a proof. The overlap test in
	// internal/conformance covers the real call.
	lock := func(tx *PostgresTransaction) {
		t.Helper()
		if _, err := pggen.New(tx).LockProject(ctx, pggen.LockProjectParams{ChainOrgID: "org_1", ChainProjectID: "prj_1"}); err != nil {
			t.Fatal(err)
		}
		tx.indexesPreferred()
	}
	setting := func(when string, tx *PostgresTransaction, want string) {
		t.Helper()
		var got string
		if err := tx.QueryRow(ctx, "SELECT current_setting('enable_seqscan')").Scan(&got); err != nil || got != want {
			t.Errorf("%s enable_seqscan = %q, %v; want %s", when, got, err, want)
		}
	}
	lockedWhole := func(tx pggen.DBTX) (whole bool) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_locks WHERE mode = 'SIReadLock' AND locktype = 'relation'
			AND pid = pg_backend_pid() AND relation = 'principals'::regclass)`).Scan(&whole); err != nil {
			t.Fatal(err)
		}
		return whole
	}
	// locked runs one read and reports whether it locked the whole table.
	const byID = "SELECT kind FROM principals WHERE id = $1"
	locked := func(tx pggen.DBTX) bool {
		t.Helper()
		var kind string
		if err := tx.QueryRow(ctx, byID, "usr_1").Scan(&kind); err != nil {
			t.Fatal(err)
		}
		return lockedWhole(tx)
	}
	commit := func(tx *PostgresTransaction) {
		t.Helper()
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for range 10 {
		tx := begin(read)
		var kind string
		if err := tx.QueryRow(ctx, byID, "usr_1").Scan(&kind); err != nil {
			t.Fatal(err)
		}
		commit(tx)
	}

	tx := begin(write)
	setting("before the lock,", tx, "on")
	lock(tx)
	setting("after the lock,", tx, "off")
	if locked(tx) {
		t.Error("after the project lock, reading one row locked all of principals")
	}
	commit(tx)

	tx = begin(write)
	lock(tx)
	batch := &pgx.Batch{}
	batch.Queue(byID, "usr_1")
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatal(err)
	}
	if lockedWhole(tx) {
		t.Error("after the project lock, a batched read of one row locked all of principals")
	}
	commit(tx)

	// Control: under the text the reads used, the cached table scan comes back
	// although enable_seqscan is off.
	tx = begin(write)
	lock(tx)
	if !locked(tx.tx) {
		t.Error("the reads cached no table scan, so this test no longer shows what the separate text prevents")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	tx = begin(read)
	setting("for the next user of the connection,", tx, "on")
	commit(tx)
}
