package isolation

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// countedCallerGrantRows runs CallerGrantRows in a read-only transaction and
// counts the statements it issues.
func countedCallerGrantRows(t *testing.T, ctx context.Context, db *store.DB, caller authz.Identity) (int, []authz.GrantRow) {
	t.Helper()
	count := 0
	tok := authz.NewTxToken()
	defer tok.Invalidate()
	var r *authn.Resolver
	if db.Engine() == store.EnginePostgres {
		pgtx, err := db.PG().BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = pgtx.Rollback(ctx) }()
		var dbtx pggen.DBTX = countingPGTx{tx: pgtx, n: &count}
		r = authn.NewPG(dbtx)
	} else {
		sqtx, err := db.SQLiteRead().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = sqtx.Rollback() }()
		var dbtx sqlitegen.DBTX = countingSqliteTx{tx: sqtx, n: &count}
		r = authn.NewSQLite(dbtx)
	}
	rows, err := authz.NewTxAuthorizer(r, tok).CallerGrantRows(ctx, caller)
	if err != nil {
		t.Fatal(err)
	}
	return count, rows
}

// Grant writes call CallerGrantRows once per granted capability, so it must
// not reread the caller's grants when nothing can be withheld; a session
// without the required step-up still loses its instance-scope rows.
func TestCallerGrantRowsReadsWithheldPostureOnlyWhenNeeded(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		setInstanceStepUp(t, db, true)
		principal := seedMatrixPrincipal(t, db, "caller-grant-rows", []domain.Grant{
			{Capability: domain.CapInstanceConfig},
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgA}},
		})
		ctx := localsocket.WithPublic(t.Context(), false)
		session := fmt.Sprintf("ses_%s_%d", t.Name(), time.Now().UnixNano())
		for name, tc := range map[string]struct {
			caller  authz.Identity
			queries int
			rows    int
		}{
			"no session":         {authz.Identity{Principal: principal, Class: domain.ClassHuman}, 1, 2},
			"stepped-up session": {authz.Identity{Principal: principal, Class: domain.ClassHuman, SessionID: session, SteppedUp: true}, 1, 2},
			"unstepped session":  {authz.Identity{Principal: principal, Class: domain.ClassHuman, SessionID: session}, 3, 1},
		} {
			n, rows := countedCallerGrantRows(t, ctx, db, tc.caller)
			if n != tc.queries || len(rows) != tc.rows {
				t.Errorf("%s: queries=%d rows=%d, want queries=%d rows=%d", name, n, len(rows), tc.queries, tc.rows)
			}
			for _, row := range rows {
				if tc.rows == 1 && row.Grant.Scope == (domain.Scope{}) {
					t.Errorf("%s: instance-scope row %s was not withheld", name, row.ID)
				}
			}
		}
	})
}
