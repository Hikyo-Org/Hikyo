package upgrade

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/gofrs/flock"
	"github.com/jackc/pgx/v5"
)

// Admission is immutable runtime authority. Its zero value never grants access.
// Only a locked session can mint it from an actually verified release node and
// the exact healthy installation. State claims alone cannot construct one.
type Admission struct{ state *admissionState }
type admissionState struct {
	expected State
	engine   releaseidentity.Engine
	path     string
	file     os.FileInfo
	database postgresDatabase
}

// postgresDatabase tells one database from every other, as path and file do for
// SQLite. A TEMPLATE clone and a restored copy repeat the whole installation
// identity, but not these two. A byte copy of a whole server repeats both.
type postgresDatabase struct{ oid, system int64 }

const postgresDatabaseSQL = `(SELECT oid::bigint FROM pg_database WHERE datname=current_database()), (SELECT system_identifier FROM pg_control_system())`

func (a Admission) Valid() bool { return a.state != nil }

// RecoveryIdentity returns detached public identity metadata from this exact
// admission. Domain callers use it only inside a guarded transaction, which
// refuses if a restore has changed the admitted incarnation.
func (a Admission) RecoveryIdentity() (instance, incarnation string, err error) {
	if !a.Valid() {
		return "", "", ErrConflict
	}
	incarnationBytes, err := a.state.expected.RecoveryIncarnation.MarshalText()
	if err != nil {
		return "", "", err
	}
	return a.state.expected.InstanceID, string(incarnationBytes), nil
}

// Admit does not replace build/trust-domain verification at the application
// gate. It binds that gate's real authenticated node to the actual database,
// complete migration inventory and schema under the same migration exclusion.
func (s *Session) Admit(ctx context.Context, expected State, node upgradecompat.VerifiedNode) (Admission, error) {
	if err := s.check(); err != nil {
		return Admission{}, err
	}
	if !node.Valid() || expected.Validate() != nil || expected.Maintenance || expected.Pending.Phase != Healthy || expected.Pending.Invalidated || expected.Applied != (Source{Release: node.Identity()}) {
		return Admission{}, ErrConflict
	}
	manifest, err := node.Manifest(s.engine)
	if err != nil {
		return Admission{}, err
	}
	digest, err := manifest.Digest()
	if err != nil || digest != expected.MigrationDigest {
		return Admission{}, ErrConflict
	}
	schema, err := node.SchemaDigest(s.engine)
	if err != nil || schema != expected.SchemaDigest {
		return Admission{}, ErrConflict
	}
	var admitted State
	var database postgresDatabase
	err = s.transaction(ctx, func() error {
		current, err := s.Resume(ctx, expected)
		if err != nil {
			return err
		}
		catalog, err := s.DomainCatalog(ctx)
		if err != nil {
			return err
		}
		if catalog.Digest() != schema || !appliedMatches(catalog.Applied, manifest) {
			return ErrConflict
		}
		if err := checkInstanceEpoch(current, func(q string) scanner { return s.conn.QueryRowContext(ctx, q) }); err != nil {
			return err
		}
		if s.engine == releaseidentity.Postgres {
			if err := s.conn.QueryRowContext(ctx, "SELECT "+postgresDatabaseSQL).Scan(&database.oid, &database.system); err != nil {
				return fmt.Errorf("upgrade: the database role must be able to run pg_control_system(): %w", err)
			}
		}
		admitted = current
		return nil
	})
	if err != nil {
		return Admission{}, err
	}
	return Admission{state: &admissionState{expected: admitted, engine: s.engine, path: s.path, file: s.file, database: database}}, nil
}

// CheckTarget refuses mismatched engine/file before runtime pool creation.
// PostgreSQL checks the database and installation identity in each transaction.
func (a Admission) CheckTarget(engine releaseidentity.Engine, path string) error {
	if !a.Valid() || a.state.engine != engine {
		return ErrConflict
	}
	if engine == releaseidentity.SQLite {
		canonical, err := canonicalSQLite(path)
		if err != nil {
			return err
		}
		if canonical != a.state.path {
			return ErrConflict
		}
		info, err := checkedFile(canonical)
		if err != nil {
			return err
		}
		if !os.SameFile(info, a.state.file) {
			return ErrConflict
		}
	}
	return nil
}

// SQLiteGuard owns the shared side of the same host lock used by maintenance.
// Each transaction gets its own descriptor; one goroutine cannot release a
// different transaction's guard. Keep it until commit or rollback completes.
type SQLiteGuard struct {
	admission Admission
	lock      *flock.Flock
}

func (a Admission) LockSQLite(ctx context.Context) (*SQLiteGuard, error) {
	if !a.Valid() || a.state.engine != releaseidentity.SQLite {
		return nil, ErrConflict
	}
	lock := flock.New(a.state.path + ".lock")
	held, err := lock.TryRLockContext(ctx, 25*time.Millisecond)
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, ErrConflict
	}
	if err := a.CheckTarget(releaseidentity.SQLite, a.state.path); err != nil {
		return nil, errors.Join(err, lock.Unlock())
	}
	return &SQLiteGuard{admission: a, lock: lock}, nil
}
func (g *SQLiteGuard) Close() error {
	if g == nil || g.lock == nil {
		return nil
	}
	lock := g.lock
	g.lock = nil
	return lock.Unlock()
}
func (g *SQLiteGuard) Check(ctx context.Context, tx *sql.Tx) error {
	if g == nil || g.lock == nil || tx == nil {
		return ErrConflict
	}
	a := g.admission
	if err := a.CheckTarget(releaseidentity.SQLite, a.state.path); err != nil {
		return err
	}
	current, err := ReadSQLiteSnapshot(ctx, tx)
	if err != nil {
		return err
	}
	if err := a.matches(current); err != nil {
		return err
	}
	return checkInstanceEpoch(current, func(q string) scanner { return tx.QueryRowContext(ctx, q) })
}

// joinFenceSQL is the shared side of Session.fenced. It conflicts with that
// fence's EXCLUSIVE lock but, unlike a row lock, it assigns no transaction ID
// and writes no WAL, so a read stays a read. Plain readers of the table, such
// as pg_dump, stay out of the fence's way.
const joinFenceSQL = "LOCK TABLE upgrade_control IN ROW SHARE MODE"

// joinFenceLateSQL is for a transaction that is already open. NOT DEFERRABLE is
// the default; setting it makes PostgreSQL refuse if a snapshot already exists.
const joinFenceLateSQL = "SET TRANSACTION NOT DEFERRABLE; " + joinFenceSQL

// BeginPostgres opens the transaction that owns all subsequent domain SQL and
// admits it. BEGIN itself takes the fence lock: LOCK TABLE takes no snapshot, so
// the check below reads the state left by any fence it waited for, also under
// REPEATABLE READ and SERIALIZABLE. One pgx batch of lock and check would not:
// preparing the check fixes the snapshot before the lock is granted.
func (a Admission) BeginPostgres(ctx context.Context, db interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}, options pgx.TxOptions) (pgx.Tx, error) {
	if !a.Valid() || a.state.engine != releaseidentity.Postgres || db == nil {
		return nil, ErrConflict
	}
	// Never inherit default_transaction_read_only.
	options.AccessMode = cmp.Or(options.AccessMode, pgx.ReadWrite)
	isolation := ""
	if options.IsoLevel != "" {
		isolation = "ISOLATION LEVEL " + string(options.IsoLevel)
	}
	options.BeginQuery = fmt.Sprintf("BEGIN %s %s %s; %s", isolation, options.AccessMode, options.DeferrableMode, joinFenceSQL)
	tx, err := db.BeginTx(ctx, options)
	if err != nil {
		// When only the lock fails, pgx leaves the transaction open. A pool discards
		// that connection, but a caller's own connection must be usable again.
		switch held := db.(type) {
		case *pgx.Conn:
			_, _ = held.Exec(ctx, "ROLLBACK")
		case interface{ Conn() *pgx.Conn }:
			_, _ = held.Conn().Exec(ctx, "ROLLBACK")
		}
		return nil, err
	}
	if err := a.checkPostgres(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// GuardPostgres admits a transaction that had to do something else first, such as
// the backup's table locks. It costs one round trip more than BeginPostgres, and
// refuses a transaction that already has a snapshot: see BeginPostgres.
func (a Admission) GuardPostgres(ctx context.Context, tx pgx.Tx) error {
	if !a.Valid() || a.state.engine != releaseidentity.Postgres || tx == nil {
		return ErrConflict
	}
	if _, err := tx.Exec(ctx, joinFenceLateSQL); err != nil {
		return err
	}
	return a.checkPostgres(ctx, tx)
}

func (a Admission) checkPostgres(ctx context.Context, tx pgx.Tx) error {
	current, database, err := readAdmissionState(ctx, tx)
	if err != nil {
		return err
	}
	if database != a.state.database {
		return fmt.Errorf("%w: this is not the database that was admitted at the start; restart Hikyo to admit it", ErrConflict)
	}
	return a.matches(current)
}

// readAdmissionState reads the control record, database, instance identity and credential
// epochs in one round trip and applies the checkInstanceEpoch comparison. A
// missing identity or epoch row scans as NULL and fails. A standby is refused:
// it would admit reads on lagging state, and the primary's fence never reaches it.
func readAdmissionState(ctx context.Context, tx pgx.Tx) (State, postgresDatabase, error) {
	var instance string
	var credential, restored int64
	var standby bool
	var database postgresDatabase
	current, err := scanState(tx.QueryRow(ctx, `SELECT s.*, i.identity, a.credential_epoch, a.restore_epoch, pg_is_in_recovery(), `+postgresDatabaseSQL+` FROM (`+snapshotSQL+`) s
 LEFT JOIN instance_identity i ON i.id=1 LEFT JOIN auth_instance_state a ON a.id=1`), &instance, &credential, &restored, &standby, &database.oid, &database.system)
	if err != nil {
		return State{}, postgresDatabase{}, err
	}
	if standby {
		return State{}, postgresDatabase{}, fmt.Errorf("%w: the database is a standby", ErrConflict)
	}
	return current, database, matchInstanceEpoch(current, instance, credential, restored)
}
func (a Admission) matches(current State) error {
	if !a.Valid() || current.Validate() != nil || current.Maintenance || current.Pending.Phase != Healthy || current.Pending.Invalidated {
		return ErrConflict
	}
	expected := a.state.expected
	if current.TrustDomain != expected.TrustDomain || current.ReleaseRootDigest != expected.ReleaseRootDigest || current.InstanceID != expected.InstanceID || current.Applied != expected.Applied || current.MigrationDigest != expected.MigrationDigest || current.SchemaDigest != expected.SchemaDigest || current.RestoreEpoch != expected.RestoreEpoch || current.RecoveryIncarnation != expected.RecoveryIncarnation || current.Generation != expected.Generation {
		return ErrConflict
	}
	return nil
}
