package store

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/store/auditrow"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/rowsec"
)

// boundByRowSecurity reports whether the policies apply to the connection's
// login. They do not bind the table owner or a superuser. The answer is asked
// once per login: admission pins the schema, and ownership is part of setup.
func (d *DB) boundByRowSecurity(ctx context.Context, conn *pgx.Conn) (bool, error) {
	user := conn.Config().User
	if known, ok := d.rowSecurity.Load(user); ok {
		return known == true, nil
	}
	var bound bool
	if err := conn.QueryRow(ctx, `SELECT coalesce(bool_or(row_security_active(oid)), false) FROM pg_catalog.pg_class
 WHERE relname = ANY($1) AND relkind = 'r' AND pg_table_is_visible(oid)`, rowsec.Tables).Scan(&bound); err != nil {
		return false, err
	}
	d.rowSecurity.Store(user, bound)
	return bound, nil
}

// next returns the scope the statements about to run need, and whether it must be
// set first. A login that policies do not bind pays nothing.
func (t *PostgresTransaction) next(ctx context.Context, statements ...string) (need rowsec.Scope, change bool, err error) {
	if !t.bound && !rowsec.Strict.Load() {
		return need, false, nil
	}
	for _, statement := range statements {
		scope, ok, err := rowsec.For(ctx, statement)
		if err != nil {
			return need, false, err
		}
		if !ok {
			continue
		}
		if need != (rowsec.Scope{}) && need != scope {
			return need, false, errors.New("store: one batch needs two row-level security scopes")
		}
		need = scope
	}
	return need, t.bound && need != (rowsec.Scope{}) && need != t.scope, nil
}

// enter lets the next statement see the rows it may see.
func (t *PostgresTransaction) enter(ctx context.Context, statement string) error {
	need, change, err := t.next(ctx, statement)
	if err != nil || !change {
		return err
	}
	if _, err := t.tx.Exec(ctx, rowsec.SetScope, need.Mode, need.Org); err != nil {
		return err
	}
	t.scope = need
	return nil
}

func (t *PostgresTransaction) exec(ctx context.Context, q string, args ...any) (pgconn.CommandTag, error) {
	if err := t.enter(ctx, q); err != nil {
		return pgconn.CommandTag{}, err
	}
	return t.tx.Exec(ctx, t.text(q), args...)
}

func (t *PostgresTransaction) query(ctx context.Context, q string, args ...any) (pgx.Rows, error) {
	if err := t.enter(ctx, q); err != nil {
		return nil, err
	}
	return t.tx.Query(ctx, t.text(q), args...)
}

func (t *PostgresTransaction) queryRow(ctx context.Context, q string, args ...any) pgx.Row {
	if err := t.enter(ctx, q); err != nil {
		return refused{err}
	}
	return t.tx.QueryRow(ctx, t.text(q), args...)
}

// sendBatch sets the scope in the batch itself. A denial for an existing scope is
// written to the tenant trail this way, and one for a missing scope to the unprotected
// instance trail: a separate round trip here would tell them apart.
func (t *PostgresTransaction) sendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	statements := make([]string, len(b.QueuedQueries))
	for i, queued := range b.QueuedQueries {
		statements[i] = queued.SQL
	}
	need, change, err := t.next(ctx, statements...)
	if err != nil {
		return refused{err}
	}
	for _, queued := range b.QueuedQueries {
		queued.SQL = t.text(queued.SQL)
	}
	if !change {
		return t.tx.SendBatch(ctx, b)
	}
	scoped := &pgx.Batch{}
	scoped.Queue(rowsec.SetScope, need.Mode, need.Org)
	scoped.QueuedQueries = append(scoped.QueuedQueries, b.QueuedQueries...)
	results := t.tx.SendBatch(ctx, scoped)
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return refused{err}
	}
	t.scope = need
	return results
}

// refused answers for a statement that never reached the database.
type refused struct{ err error }

func (r refused) Scan(...any) error                { return r.err }
func (r refused) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, r.err }
func (r refused) Query() (pgx.Rows, error)         { return nil, r.err }
func (r refused) QueryRow() pgx.Row                { return r }
func (r refused) Tx() pgx.Tx                       { return nil }
func (r refused) Close() error                     { return r.err }

// scopedInserts runs audit inserts without dropping the cached actor kind.
type scopedInserts struct{ t *PostgresTransaction }

func (s scopedInserts) Exec(ctx context.Context, q string, args ...any) (pgconn.CommandTag, error) {
	return s.t.exec(ctx, q, args...)
}
func (s scopedInserts) Query(ctx context.Context, q string, args ...any) (pgx.Rows, error) {
	return s.t.query(ctx, q, args...)
}
func (s scopedInserts) QueryRow(ctx context.Context, q string, args ...any) pgx.Row {
	return s.t.queryRow(ctx, q, args...)
}
func (s scopedInserts) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	return s.t.sendBatch(ctx, b)
}

// proofDB names the org of the proof a repository just verified.
type proofDB struct {
	db  pggen.DBTX
	tok *authz.TxToken
}

func (p proofDB) Exec(ctx context.Context, q string, args ...any) (pgconn.CommandTag, error) {
	ctx, err := rowsec.InProofOrg(ctx, p.tok.Org())
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return p.db.Exec(ctx, q, args...)
}
func (p proofDB) Query(ctx context.Context, q string, args ...any) (pgx.Rows, error) {
	ctx, err := rowsec.InProofOrg(ctx, p.tok.Org())
	if err != nil {
		return nil, err
	}
	return p.db.Query(ctx, q, args...)
}
func (p proofDB) QueryRow(ctx context.Context, q string, args ...any) pgx.Row {
	ctx, err := rowsec.InProofOrg(ctx, p.tok.Org())
	if err != nil {
		return refused{err}
	}
	return p.db.QueryRow(ctx, q, args...)
}
func (p proofDB) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	ctx, err := rowsec.InProofOrg(ctx, p.tok.Org())
	if err != nil {
		return refused{err}
	}
	return p.db.SendBatch(ctx, b)
}

// proofAuditDB keeps the audit insert door of the transaction it wraps.
type proofAuditDB struct {
	proofDB
	owner *PostgresTransaction
}

func (p proofAuditDB) auditPGInserts() (*pggen.Queries, auditrow.KindLookup) {
	return pggen.New(proofDB{db: scopedInserts{p.owner}, tok: p.tok}), p.owner.auditActorKind
}

// indexesPreferred passes on what pgProjects.Lock reports.
func (p proofAuditDB) indexesPreferred() { p.owner.indexesPreferred() }

func (p proofAuditDB) PlanForValues(ctx context.Context) error { return p.owner.PlanForValues(ctx) }

// proofScoped binds statements to the org of the last verified proof.
func proofScoped(db pggen.DBTX, tok *authz.TxToken) pggen.DBTX {
	if owner, ok := db.(*PostgresTransaction); ok {
		return proofAuditDB{proofDB{db: db, tok: tok}, owner}
	}
	return proofDB{db: db, tok: tok}
}

// lockForBackup lists every table and returns the statements that keep the tables and
// their policies as they are until a backup ends. PostgreSQL reads the catalog from the
// snapshot but enforces the current policies, so they must run before the snapshot
// exists, and the tables are listed outside that transaction. The timeout is below the
// default deadlock_timeout: a migration that meets the backup wins.
func lockForBackup(ctx context.Context, conn *pgx.Conn) (tables, statements []string, err error) {
	var lock string
	err = conn.QueryRow(ctx, `SELECT array_agg(c.relname::text ORDER BY c.relname COLLATE "C"),
 'LOCK TABLE ' || string_agg(format('%I.%I', n.nspname, c.relname), ', ' ORDER BY c.relname COLLATE "C") || ' IN ACCESS SHARE MODE'
 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind = 'r' AND n.nspname = current_schema()`).Scan(&tables, &lock)
	return tables, []string{"SET LOCAL lock_timeout = '500ms'", lock, "SET LOCAL lock_timeout TO DEFAULT"}, err
}

// policyExpression is the condition of every policy, as PostgreSQL prints it.
const policyExpression = "CASE WHEN (current_setting('hikyo.mode'::text, true) = 'bypass'::text) THEN true ELSE (org_id = NULLIF(current_setting('hikyo.org'::text, true), ''::text)) END"

// showEveryRow makes a backup or a host recovery see every row or fail. A login
// that no policy binds keeps row_security off, which turns a policy that applies
// after all into an error. For the server's restricted login it selects all rows and then checks
// that exactly the protected tables are bound, each by the one policy Hikyo wrote. restricted tells the two apart.
func showEveryRow(ctx context.Context, tx pgx.Tx) (restricted bool, err error) {
	const active = `SELECT c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relkind = 'r' AND n.nspname = current_schema() AND row_security_active(c.oid) ORDER BY c.relname COLLATE "C"`
	rows, err := tx.Query(ctx, active)
	if err != nil {
		return false, err
	}
	bound, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	if len(bound) == 0 {
		_, err := tx.Exec(ctx, "SET LOCAL row_security = off")
		return false, err
	}
	if _, err := tx.Exec(ctx, rowsec.SetScope, rowsec.Every.Mode, rowsec.Every.Org); err != nil {
		return false, err
	}
	var complete bool
	if err := tx.QueryRow(ctx, `SELECT current_setting('hikyo.mode') = $1
 AND NOT EXISTS (SELECT 1 FROM unnest($2::text[]) AS bound(name) WHERE
  (SELECT string_agg(CASE WHEN p.polpermissive AND p.polcmd = '*' AND p.polroles = '{0}' AND p.polwithcheck IS NULL THEN '' ELSE 'altered ' END || btrim(regexp_replace(pg_get_expr(p.polqual, p.polrelid), '\s+', ' ', 'g')), ';') FROM pg_catalog.pg_policy p
   WHERE p.polrelid = bound.name::regclass) IS DISTINCT FROM $3)`,
		rowsec.Every.Mode, bound, policyExpression).Scan(&complete); err != nil {
		return false, err
	}
	if !complete || !slices.Equal(bound, rowsec.Tables) {
		return true, errors.New("store: row-level security is not exactly as Hikyo set it up, so a backup or recovery could miss rows")
	}
	return true, nil
}
