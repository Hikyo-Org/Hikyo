package isolation

import (
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
	"github.com/jackc/pgx/v5"
)

// A rule the asker holds in another organisation costs neither the rule
// listing nor the manage filter a read, and changes no answer (#1656).
func TestRulesManageableReadsOnlyTheAskedProject(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedRulesFixture(t, db)
		dev := whereIn(domain.AxisOnly, map[domain.ProjectID][]domain.EnvID{prjA1: {envA1}}, domain.AxisAll)
		dev.EnvNames = []string{"dev"}
		f.create(t, orgAdmin, service.RuleSpec{Target: frank, Capability: domain.CapManageMembers, Org: orgA, Where: dev})
		all := whereIn(domain.AxisAll, nil, domain.AxisAll)
		targets := []domain.Rule{{Org: orgA, Capability: domain.CapEdit, Where: dev}, {Org: orgA, Capability: domain.CapEdit, Where: all}}
		scope := domain.Scope{Org: orgA, Project: prjA1}
		// counted runs one authorization read sequence and returns its statements.
		counted := func(run func(*authz.TxAuthorizer) error) int {
			count := 0
			token := authz.NewTxToken()
			defer token.Invalidate()
			var resolver *authn.Resolver
			if db.Engine() == store.EnginePostgres {
				txn, err := db.PG().BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = txn.Rollback(t.Context()) }()
				resolver = authn.NewPG(countingPGTx{tx: txn, n: &count})
			} else {
				txn, err := db.SQLiteRead().BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = txn.Rollback() }()
				resolver = authn.NewSQLite(countingSqliteTx{tx: txn, n: &count})
			}
			if err := run(authz.NewTxAuthorizer(resolver, token)); err != nil {
				t.Fatal(err)
			}
			return count
		}
		caller := authz.Identity{Principal: frank, Class: domain.ClassHuman}
		measure := func() (list, filter int) {
			list = counted(func(a *authz.TxAuthorizer) error {
				_, err := a.AuthorizeRuleList(t.Context(), caller, scope)
				return err
			})
			filter = counted(func(a *authz.TxAuthorizer) error {
				held, err := a.RulesManageable(t.Context(), caller, targets, scope)
				if err == nil && !slices.Equal(held, []bool{true, false}) {
					t.Fatalf("manageable = %v, want the dev rule alone", held)
				}
				return err
			})
			return list, filter
		}
		list, filter := measure()
		for _, c := range []string{"manage-members", "read"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_frankb_"+c+"', '"+string(orgAdmin)+"', '"+c+"', 'org_b', NULL, NULL, "+ts+")")
		}
		f.create(t, orgAdmin, service.RuleSpec{Target: frank, Capability: domain.CapRead, Org: orgB, Where: domain.Where{
			Projects: []domain.ProjectID{prjB1}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll}})
		if l, m := measure(); l != list || m != filter {
			t.Fatalf("with a rule in another organisation: listing %d and filter %d statements, want %d and %d", l, m, list, filter)
		}
	})
}
