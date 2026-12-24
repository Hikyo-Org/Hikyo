package isolation

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Query-count instrumentation (acceptance criterion + invariant 3's timing
// half): authorize() issues exactly ONE query when the addressed chain is
// missing — at any level — because chain resolution is a single statement.
// Caller grant/rule reads also run on misses, matching foreign denials. A per-level walk would show 1
// query for a missing org and 3 for a missing environment: a probe-visible
// oracle. Denials against existing objects issue exactly three (chain +
// grants + member access rules) for an operation a rule could satisfy,
// independent of why the denial happened; an authorization the grants alone
// satisfy stays at two.

type countingSqliteTx struct {
	tx *sql.Tx
	n  *int
	// names, when set, records each statement's sqlc name in order.
	names *[]string
	// observe, when set, sees each query's text and bound arguments.
	observe func(q string, args []any)
}

// recordStatement appends q's sqlc name ("-- name: X :kind") to names.
func recordStatement(names *[]string, q string) {
	if names == nil {
		return
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(q, "-- name: "), " ")
	*names = append(*names, name)
}

func (c countingSqliteTx) ExecContext(ctx context.Context, q string, args ...interface{}) (sql.Result, error) {
	*c.n++
	recordStatement(c.names, q)
	return c.tx.ExecContext(ctx, q, args...)
}
func (c countingSqliteTx) PrepareContext(ctx context.Context, q string) (*sql.Stmt, error) {
	return c.tx.PrepareContext(ctx, q)
}
func (c countingSqliteTx) QueryContext(ctx context.Context, q string, args ...interface{}) (*sql.Rows, error) {
	*c.n++
	recordStatement(c.names, q)
	if c.observe != nil {
		c.observe(q, args)
	}
	return c.tx.QueryContext(ctx, q, args...)
}
func (c countingSqliteTx) QueryRowContext(ctx context.Context, q string, args ...interface{}) *sql.Row {
	*c.n++
	recordStatement(c.names, q)
	return c.tx.QueryRowContext(ctx, q, args...)
}

type countingPGTx struct {
	tx    pggen.DBTX
	n     *int
	names *[]string
	// observe, when set, sees each query's text and bound arguments.
	observe func(q string, args []any)
}

func (c countingPGTx) Exec(ctx context.Context, q string, args ...interface{}) (pgconn.CommandTag, error) {
	*c.n++
	recordStatement(c.names, q)
	return c.tx.Exec(ctx, q, args...)
}
func (c countingPGTx) Query(ctx context.Context, q string, args ...interface{}) (pgx.Rows, error) {
	*c.n++
	recordStatement(c.names, q)
	if c.observe != nil {
		c.observe(q, args)
	}
	return c.tx.Query(ctx, q, args...)
}
func (c countingPGTx) QueryRow(ctx context.Context, q string, args ...interface{}) pgx.Row {
	*c.n++
	recordStatement(c.names, q)
	return c.tx.QueryRow(ctx, q, args...)
}
func (c countingPGTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	for _, queued := range b.QueuedQueries {
		*c.n++
		recordStatement(c.names, queued.SQL)
	}
	return c.tx.SendBatch(ctx, b)
}

// countedAuthorize runs one Authorize inside a fresh instrumented read
// transaction and returns (queries issued, outcome).
func countedAuthorize(t *testing.T, db *store.DB, principal domain.PrincipalID, scope domain.Scope, classes ...domain.PrincipalClass) (int, error) {
	t.Helper()
	ctx := t.Context()
	tok := authz.NewTxToken()
	defer tok.Invalidate()
	caller := authz.Identity{Principal: principal}
	if len(classes) != 0 {
		caller.Class = classes[0]
	}
	var err error
	n := countedResolver(t, ctx, db, func(r *authn.Resolver) {
		_, err = authz.NewTxAuthorizer(r, tok).Authorize(ctx, caller, authz.OpEnvRead, scope)
	})
	return n, err
}

// countedResolver runs fn against a resolver over a fresh read-only
// transaction and returns how many statements fn issued through it.
func countedResolver(t *testing.T, ctx context.Context, db *store.DB, fn func(*authn.Resolver)) int {
	t.Helper()
	return len(countedStatements(t, ctx, db, fn))
}

// countedStatements is countedResolver returning the sqlc names of the
// statements fn issued, in order.
func countedStatements(t *testing.T, ctx context.Context, db *store.DB, fn func(*authn.Resolver)) []string {
	t.Helper()
	return observedStatements(t, ctx, db, nil, fn)
}

// observedStatements is countedStatements that also hands each query's bound
// arguments to observe.
func observedStatements(t *testing.T, ctx context.Context, db *store.DB, observe func(string, []any), fn func(*authn.Resolver)) []string {
	t.Helper()
	count := 0
	var names []string
	if db.Engine() == store.EnginePostgres {
		// The server's own transaction, so a statement that names no org is refused here too.
		pgtx, err := db.BeginPostgres(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = pgtx.Rollback(ctx) }()
		fn(authn.NewPG(countingPGTx{tx: pgtx, n: &count, names: &names, observe: observe}))
		return names
	}
	sqtx, err := db.SQLiteRead().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqtx.Rollback() }()
	fn(authn.NewSQLite(countingSqliteTx{tx: sqtx, n: &count, names: &names, observe: observe}))
	return names
}

// onRawResolver runs fn outside the server's admission check, which refuses a
// database whose restore epoch moved on.
func onRawResolver(t *testing.T, db *store.DB, fn func(*authn.Resolver)) {
	t.Helper()
	if db.Engine() == store.EnginePostgres {
		fn(authn.NewPG(db.PG()))
		return
	}
	fn(authn.NewSQLite(db.SQLiteRead()))
}

// rulesWithin is the principal's human rules bound within project of org,
// read through the resolver the chokepoint uses.
func rulesWithin(t *testing.T, db *store.DB, principal domain.PrincipalID, org domain.OrgID, project domain.ProjectID) []domain.Rule {
	t.Helper()
	ctx := t.Context()
	var r *authn.Resolver
	if db.Engine() == store.EnginePostgres {
		pgtx, err := db.BeginPostgres(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = pgtx.Rollback(ctx) }()
		r = authn.NewPG(pgtx)
	} else {
		sqtx, err := db.SQLiteRead().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = sqtx.Rollback() }()
		r = authn.NewSQLite(sqtx)
	}
	rules, err := r.RulesWithin(ctx, principal, org, project)
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

// countedMachineAuth resolves a presented machine credential through the real
// chokepoint on a counting transaction, so the fixed-read discipline is
// asserted rather than described.
func countedMachineAuth(t *testing.T, db *store.DB, presented string) (int, authz.Identity) {
	t.Helper()
	ctx := t.Context()
	tok := authz.NewTxToken()
	defer tok.Invalidate()
	var id authz.Identity
	var err error
	n := countedResolver(t, ctx, db, func(r *authn.Resolver) {
		id, err = authz.NewTxAuthorizer(r, tok).AuthenticateCaller(ctx, presented, time.Now().UTC())
	})
	if err != nil && !errors.Is(err, domain.ErrUnauthenticated) {
		t.Fatalf("machine authentication: %v", err)
	}
	return n, id
}

func runQueryCountChecks(t *testing.T, db *store.DB) {
	misses := []struct {
		name  string
		scope domain.Scope
	}{
		{"missing_org", domain.Scope{Org: "org_missing", Project: prjA1, Env: envA1}},
		{"missing_project", domain.Scope{Org: orgA, Project: "prj_missing", Env: envA1}},
		{"missing_env", domain.Scope{Org: orgA, Project: prjA1, Env: "env_missing"}},
		{"mismatched_existing_parent", domain.Scope{Org: orgB, Project: prjA1, Env: envA1}},
	}
	for _, m := range misses {
		t.Run(m.name, func(t *testing.T) {
			n, err := countedAuthorize(t, db, bob, m.scope)
			if !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("outcome = %v, want ErrNotFound", err)
			}
			if n != 3 {
				t.Fatalf("chain miss at %s issued %d queries, want 3 like an existing foreign denial", m.name, n)
			}
			for _, principal := range []domain.PrincipalID{bob, root} {
				for _, key := range []authz.KeyTarget{authz.KeyByName("SHARED_KEY"), authz.KeyByName("NO_SUCH_KEY")} {
					stmts, err := countedAuthorizeKey(t, db, principal, m.scope, key)
					if n := len(stmts); !errors.Is(err, domain.ErrNotFound) || n != 4 {
						t.Fatalf("missing key-aware chain issued %d queries, error=%v; want foreign denial's 4 and never a proof", n, err)
					}
				}
			}
		})
	}
	t.Run("machine_missing_and_foreign_parity", func(t *testing.T) {
		for _, scope := range []domain.Scope{
			{Org: orgB, Project: prjB1, Env: envB1},
			{Org: "org_missing", Project: prjB1, Env: envB1},
		} {
			n, err := countedAuthorize(t, db, mchA1, scope, domain.ClassAutomation)
			if !errors.Is(err, domain.ErrNotFound) || n != 3 {
				t.Fatalf("machine refusal issued %d queries, error=%v; want chain + grants + machine rules", n, err)
			}
		}
	})
	t.Run("machine_key_aware_missing_and_foreign_parity", func(t *testing.T) {
		counts := map[string]bool{}
		for _, scope := range []domain.Scope{
			{Org: orgB, Project: prjB1, Env: envB1},
			{Org: "org_missing", Project: prjB1, Env: envB1},
		} {
			stmts, err := countedAuthorizeKey(t, db, mchA1, scope, authz.KeyByName("SHARED_KEY"), domain.ClassAutomation)
			if !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("machine key-aware refusal = %v, want ErrNotFound", err)
			}
			counts[strings.Join(stmts, ",")] = true
		}
		if len(counts) != 1 {
			t.Fatalf("machine key-aware refusals issue different statements %v; a foreign org and a missing one must match", counts)
		}
	})
	t.Run("personal_owner_fallback_parity", func(t *testing.T) {
		// The owner fallback (personal-values ADR) adds one owner read to a
		// human's list or delete denial; a missing chain performs it too.
		human := authz.Identity{Principal: bob, Class: domain.ClassHuman}
		for _, scope := range []domain.Scope{{Org: orgA, Project: prjA1, Env: envA1}, {Org: orgA, Project: prjA1, Env: "env_missing"}} {
			if n, err := countedAuthorizeOp(t, db, human, authz.OpPersonalValueList, scope); !errors.Is(err, domain.ErrNotFound) || n != 4 {
				t.Fatalf("personal list refusal at %s issued %d queries, error=%v; want 4 (chain + grants + rules + owner)", scope.Env, n, err)
			}
		}
	})
	t.Run("cross_org_denial_on_existing", func(t *testing.T) {
		n, err := countedAuthorize(t, db, bob, domain.Scope{Org: orgA, Project: prjA1, Env: envA1})
		if !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("outcome = %v, want ErrNotFound", err)
		}
		// Member access rules (member-access-rules ADR) deliberately moved
		// this from 2 to 3: environment.read is `read@environment`, an atom a
		// rule can satisfy, so a denial reads the principal's rules after the
		// grants fail. The count is still fixed per operation and independent
		// of why the denial happened or which rules exist.
		if n != 3 {
			t.Fatalf("denial on existing object issued %d queries, want 3 (chain + grants + rules)", n)
		}
	})
	t.Run("authorized", func(t *testing.T) {
		n, err := countedAuthorize(t, db, alice, domain.Scope{Org: orgA, Project: prjA1, Env: envA1})
		if err != nil {
			t.Fatalf("outcome = %v, want success", err)
		}
		if n != 2 {
			t.Fatalf("authorized path issued %d queries, want 2 (chain + grants)", n)
		}
	})
}

// runChainConstraintChecks is invariant 10's behavioral half: composite
// ancestry FKs make an inconsistent chain unrepresentable on both engines,
// and the grant CHECK forbids scope gaps. These are raw-SQL attempts —
// below the store — because that is exactly the layer the constraints
// defend.
//
// The display-order pair belongs here for the same reason: a negative position
// sorts ahead of every legitimate one, and an OMITTED position must fail rather
// than silently become zero — which is what having no column default buys, on
// both engines.
func runChainConstraintChecks(t *testing.T, db *store.DB) {
	attempts := []struct {
		name string
		stmt string
	}{
		{"env_chain_crossing_orgs",
			`INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_evil', 'org_b', 'prj_a1', 'x', '', ` + ts + `, 0)`},
		{"env_parent_project_missing",
			`INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_evil', 'org_a', 'prj_missing', 'x', '', ` + ts + `, 0)`},
		{"project_parent_org_missing",
			`INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_evil', 'org_missing', 'x', ` + ts + `)`},
		{"grant_scope_gap",
			`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_evil', 'usr_alice', 'read', NULL, 'prj_a1', NULL, ` + ts + `)`},
		{"negative_display_order",
			`INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_evil', 'org_a', 'prj_a1', 'x', '', ` + ts + `, -1)`},
		{"missing_display_order",
			`INSERT INTO environments (id, org_id, project_id, name, note, created_at) VALUES ('env_evil', 'org_a', 'prj_a1', 'x', '', ` + ts + `)`},
		{"grant_chain_crossing_orgs",
			`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_evil', 'usr_alice', 'read', 'org_b', 'prj_a1', NULL, ` + ts + `)`},
	}
	for _, a := range attempts {
		t.Run(a.name, func(t *testing.T) {
			if err := execRawErr(t, db, a.stmt); err == nil {
				t.Fatalf("constraint failed to refuse: %s", a.stmt)
			}
		})
	}
}

// runProofLifecycleE2E is invariant 5 at the integration level (the unit
// half lives in internal/authz): a proof captured out of its transaction is
// rejected at the store boundary after commit, and an operation-mismatched
// proof is rejected mid-transaction — before any query, with the whole
// transaction rolled back.
func runProofLifecycleE2E(t *testing.T, db *store.DB) {
	ctx := t.Context()
	scope := domain.Scope{Org: orgA, Project: prjA1, Env: envA1}

	var capturedRepos store.Repos
	var capturedProof authz.Proof
	err := tx.Write(ctx, db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		p, err := az.Authorize(ctx, authz.Identity{Principal: alice}, authz.OpEnvRead, scope)
		if err != nil {
			return err
		}
		capturedRepos, capturedProof = r, p
		_, err = r.Environments().Get(ctx, p)
		return err
	})
	if err != nil {
		t.Fatalf("in-transaction read: %v", err)
	}
	_, err = capturedRepos.Environments().Get(ctx, capturedProof)
	if err == nil {
		t.Fatal("a proof outlived its transaction")
	}
	if errors.Is(err, domain.ErrNotFound) || !strings.Contains(err.Error(), "transaction") {
		t.Fatalf("stale proof died with %v, want the loud boundary rejection", err)
	}

	sentinel := errors.New("rollback")
	err = tx.Write(ctx, db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		p, err := az.Authorize(ctx, authz.Identity{Principal: alice}, authz.OpEnvRead, scope)
		if err != nil {
			return err
		}
		if err := r.Environments().UpdateNote(ctx, p, "sneak"); err == nil {
			return errors.New("read-formula proof accepted on the mutation path")
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("mismatch transaction: %v", err)
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM environments WHERE note = 'sneak'"); n != 0 {
		t.Fatal("mismatched proof's mutation landed")
	}
}

// Some writes read drafts, values or approvals during authorization, before the
// project lock. In a write each of those reads must turn sequential scans off
// first and then use a text of its own, not one with a cached table scan.
func TestAuthorizationReadsBeforeTheLockPreferIndexes(t *testing.T) {
	db := openPostgres(t)
	ctx := t.Context()
	scope := domain.Scope{Org: "org_1", Project: "prj_1", Env: "env_1"}
	reads := map[string]func(r *authn.Resolver) error{ // by query name
		"ResolveRulePendingKey": func(r *authn.Resolver) error {
			_, err := r.ResolveRulePendingKey(ctx, scope, "usr_1", "pnd_none")
			return err
		},
		"ResolveRuleApprovalKeys": func(r *authn.Resolver) error {
			_, err := r.ResolveRuleApprovalKey(ctx, scope, "apr_none")
			return err
		},
		"RuleKeyValueCount": func(r *authn.Resolver) error {
			_, err := r.RuleKeyHasValue(ctx, scope, "key_none")
			return err
		},
		"RuleKeyConflictingDraftCount": func(r *authn.Resolver) error {
			_, err := r.RuleKeyHasConflictingDraft(ctx, scope, "key_none", "usr_1")
			return err
		},
	}
	for want, options := range map[string]pgx.TxOptions{
		"off": {IsoLevel: pgx.Serializable},
		"on":  {IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
	} {
		for name, read := range reads {
			tx, err := db.BeginPostgres(ctx, options)
			if err != nil {
				t.Fatal(err)
			}
			if err := read(authn.NewPG(tx)); err != nil && !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("%s: %v", name, err)
			}
			var got string
			if err := tx.QueryRow(ctx, "SELECT current_setting('enable_seqscan')").Scan(&got); err != nil || got != want {
				t.Errorf("after %s in a %s transaction enable_seqscan = %q, %v; want %s", name, options.IsoLevel, got, err, want)
			}
			var ownText bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_prepared_statements
				WHERE statement LIKE '-- name: ' || $1::text || ' %/* indexes preferred */')`, name).Scan(&ownText); err != nil {
				t.Fatal(err)
			}
			if want == "off" && !ownText {
				t.Errorf("%s ran under its ordinary text in a write", name)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
}
