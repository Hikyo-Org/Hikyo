package store

import (
	"context"
	"database/sql"
	"errors"
	"sync"

	"github.com/Hikyo-Org/hikyo/internal/store/auditrow"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/rowsec"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// SQLiteTransaction retains host reader/writer exclusion until SQL settles.
// The native transaction cannot escape through a raw handle getter.
type SQLiteTransaction struct {
	auditActor auditActorCache
	tx         *sql.Tx
	ctx        context.Context
	conn       *sql.Conn
	guard      *upgrade.SQLiteGuard
	settleOnce sync.Once
	settleErr  error
}

func (t *SQLiteTransaction) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	t.auditActor.invalidate()
	defer t.auditActor.invalidate()
	return t.tx.ExecContext(ctx, q, args...)
}
func (t *SQLiteTransaction) PrepareContext(ctx context.Context, q string) (*sql.Stmt, error) {
	// A returned statement can execute later without returning through this owner.
	t.auditActor.disable()
	return t.tx.PrepareContext(ctx, q)
}
func (t *SQLiteTransaction) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	t.auditActor.invalidate()
	defer t.auditActor.invalidate()
	return t.tx.QueryContext(ctx, q, args...)
}
func (t *SQLiteTransaction) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	t.auditActor.invalidate()
	defer t.auditActor.invalidate()
	return t.tx.QueryRowContext(ctx, q, args...)
}
func (t *SQLiteTransaction) Commit() error {
	t.auditActor.disable()
	// database/sql derives a child context. The caller's Done can close
	// before cancellation reaches that child, so check the original owner
	// before deciding to commit. Rollback still joins native settlement and
	// retains host exclusion until the connection is released.
	if err := t.ctx.Err(); err != nil {
		return errors.Join(err, t.Rollback())
	}
	return errors.Join(t.tx.Commit(), t.closeOwner())
}
func (t *SQLiteTransaction) Rollback() error {
	t.auditActor.disable()
	return errors.Join(t.tx.Rollback(), t.closeOwner())
}

func (t *SQLiteTransaction) closeOwner() error {
	// ErrTxDone only means a finalizer claimed the transaction. In particular,
	// database/sql's cancellation goroutine may still be in native rollback.
	// The private Conn retains the transaction's read lock until SQL settles;
	// closing it joins that work before host exclusion can be released.
	// Concurrent Conn.Close calls can return ErrConnDone without waiting, so
	// all callers must join this single close, including its guard release.
	t.settleOnce.Do(func() {
		t.settleErr = errors.Join(closeSQLiteConn(t.conn), t.guard.Close())
	})
	return t.settleErr
}

func closeSQLiteConn(conn *sql.Conn) error {
	err := conn.Close()
	// database/sql may already have discarded the connection after native
	// settlement (for example cancellation on a driver without session reset).
	// That is not an additional transaction failure.
	if errors.Is(err, sql.ErrConnDone) {
		return nil
	}
	return err
}

// BeginSQLite acquires host admission before BEGIN. The write pool retains its
// BEGIN IMMEDIATE policy; WAL readers retain the shared host guard too.
func (d *DB) BeginSQLite(ctx context.Context, readonly bool) (*SQLiteTransaction, error) {
	if d == nil || d.engine != EngineSQLite || !d.admission.Valid() {
		return nil, upgrade.ErrConflict
	}
	guard, err := d.admission.LockSQLite(ctx)
	if err != nil {
		return nil, err
	}
	pool := d.sqWrite
	if readonly {
		pool = d.sqRead
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return nil, errors.Join(err, guard.Close())
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: readonly})
	if err != nil {
		return nil, errors.Join(err, closeSQLiteConn(conn), guard.Close())
	}
	owner := &SQLiteTransaction{tx: tx, ctx: ctx, conn: conn, guard: guard}
	if err := guard.Check(ctx, tx); err != nil {
		return nil, errors.Join(err, owner.Rollback())
	}
	return owner, nil
}

// PostgresTransaction exposes transactional statements, never a pooled/native
// connection that could outlive admission. Its shared fence lock is owned by
// this same SQL transaction and is released only by commit or rollback.
type PostgresTransaction struct {
	auditActor auditActorCache
	tx         pgx.Tx
	release    func() error
	// serializable is a runtime write; preferIndexes says that sequential scans
	// are off for the rest of it.
	serializable, preferIndexes bool
	// customPlans says that PostgreSQL plans for the values of each statement
	// for the rest of the transaction.
	customPlans bool
	// bound says that row-level security policies apply to this login. scope is
	// what the transaction can see now.
	bound bool
	scope rowsec.Scope
}

// indexesPreferred follows LockProject, which turned sequential scans off.
func (t *PostgresTransaction) indexesPreferred() { t.preferIndexes = true }

// PreferIndexes turns sequential scans off for the rest of a serializable
// transaction, for a read before the project lock of a table that other orgs'
// writes change. In any other transaction it does nothing.
func (t *PostgresTransaction) PreferIndexes(ctx context.Context) error {
	if !t.serializable || t.preferIndexes {
		return nil
	}
	if _, err := t.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
		return err
	}
	t.preferIndexes = true
	return nil
}

// PlanForValues keeps PostgreSQL from running a generic plan for the rest of
// the transaction. A paged audit read needs it: a generic plan cannot leave out
// an open time range, and reads the time index of every org (#2171).
func (t *PostgresTransaction) PlanForValues(ctx context.Context) error {
	if t.customPlans {
		return nil
	}
	if _, err := t.Exec(ctx, "SET LOCAL plan_cache_mode = force_custom_plan"); err != nil {
		return err
	}
	t.customPlans = true
	return nil
}

// text gives the statements after that point a text of their own. pgx
// prepares one statement per text and connection, and PostgreSQL keeps its
// cached plan when enable_seqscan changes, so a table scan cached by an ordinary
// read would come back. It is added after rowsec.For, which reads the text.
func (t *PostgresTransaction) text(q string) string {
	if t.preferIndexes {
		return q + " /* indexes preferred */"
	}
	return q
}

func (t *PostgresTransaction) Exec(ctx context.Context, q string, args ...any) (pgconn.CommandTag, error) {
	t.auditActor.invalidate()
	defer t.auditActor.invalidate()
	return t.exec(ctx, q, args...)
}
func (t *PostgresTransaction) Query(ctx context.Context, q string, args ...any) (pgx.Rows, error) {
	t.auditActor.invalidate()
	defer t.auditActor.invalidate()
	return t.query(ctx, q, args...)
}
func (t *PostgresTransaction) QueryRow(ctx context.Context, q string, args ...any) pgx.Row {
	t.auditActor.invalidate()
	defer t.auditActor.invalidate()
	return t.queryRow(ctx, q, args...)
}

// SendBatch is the door sqlc's :batchexec queries use; run them through
// pgbatch.Exec, which always closes the batch and checks its error.
func (t *PostgresTransaction) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.auditActor.invalidate()
	defer t.auditActor.invalidate()
	return t.sendBatch(ctx, b)
}
func (t *PostgresTransaction) Commit(ctx context.Context) error {
	t.auditActor.disable()
	return errors.Join(t.tx.Commit(ctx), t.closeOwner())
}
func (t *PostgresTransaction) Rollback(ctx context.Context) error {
	t.auditActor.disable()
	return errors.Join(t.tx.Rollback(ctx), t.closeOwner())
}

func (t *PostgresTransaction) closeOwner() error {
	if t.release != nil {
		return t.release()
	}
	return nil
}

type postgresBeginner interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

func (d *DB) BeginPostgres(ctx context.Context, options pgx.TxOptions) (*PostgresTransaction, error) {
	if d == nil {
		return nil, upgrade.ErrConflict
	}
	return d.beginPostgresOn(ctx, d.pool, options)
}

// beginPostgresOn preserves the existing named serialization-lock connection.
// Every retry independently locks and checks admission before domain SQL.
func (d *DB) beginPostgresOn(ctx context.Context, beginner postgresBeginner, options pgx.TxOptions) (*PostgresTransaction, error) {
	if d == nil || d.engine != EnginePostgres || !d.admission.Valid() || beginner == nil {
		return nil, upgrade.ErrConflict
	}
	tx, err := d.admission.BeginPostgres(ctx, beginner, options)
	if err != nil {
		return nil, err
	}
	bound, err := d.boundByRowSecurity(ctx, tx.Conn())
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return &PostgresTransaction{tx: tx, bound: bound, serializable: options.IsoLevel == pgx.Serializable && options.AccessMode != pgx.ReadOnly, auditActor: auditActorCache{disabled: options.IsoLevel != pgx.Serializable && options.IsoLevel != pgx.RepeatableRead}}, nil
}

// CheckAdmission is a read-only readiness decision under the same transaction
// fence as tenant work. It never creates goose tables or migrates a schema.
func (d *DB) CheckAdmission(ctx context.Context) error {
	if d.engine == EnginePostgres {
		tx, err := d.BeginPostgres(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	tx, err := d.BeginSQLite(ctx, true)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (t *SQLiteTransaction) auditActorKind(ctx context.Context, id string) (string, error) {
	return t.auditActor.lookup(ctx, sqlitegen.New(t.tx).GetPrincipalKind, id)
}

func (t *PostgresTransaction) auditActorKind(ctx context.Context, id string) (string, error) {
	return t.auditActor.lookup(ctx, pggen.New(t.tx).GetPrincipalKind, id)
}

// These private doors provide generated queries for audit insertion and the
// kind resolver. Native transaction handles remain confined to this owner.
func (t *SQLiteTransaction) auditSQLiteInserts() (*sqlitegen.Queries, auditrow.KindLookup) {
	return sqlitegen.New(t.tx), t.auditActorKind
}

func (t *PostgresTransaction) auditPGInserts() (*pggen.Queries, auditrow.KindLookup) {
	return pggen.New(scopedInserts{t}), t.auditActorKind
}
