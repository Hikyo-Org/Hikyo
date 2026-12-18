package isolation

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
	"github.com/jackc/pgx/v5"
)

func TestRuleManagementRefusalQueryWork(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		for _, op := range []authz.Operation{authz.OpRuleCreate, authz.OpRuleRevoke} {
			for _, scope := range []domain.Scope{{Org: orgA, Project: prjA1}, {Org: orgA, Project: "missing-project"}, {Org: "missing-org", Project: prjA1}} {
				count := 0
				token := authz.NewTxToken()
				var resolver *authn.Resolver
				var rollback func()
				if db.Engine() == store.EnginePostgres {
					txn, err := db.PG().BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
					if err != nil {
						t.Fatal(err)
					}
					rollback = func() { _ = txn.Rollback(t.Context()) }
					resolver = authn.NewPG(countingPGTx{tx: txn, n: &count})
				} else {
					txn, err := db.SQLiteRead().BeginTx(t.Context(), nil)
					if err != nil {
						t.Fatal(err)
					}
					rollback = func() { _ = txn.Rollback() }
					resolver = authn.NewSQLite(countingSqliteTx{tx: txn, n: &count})
				}
				rule := domain.Rule{Org: scope.Org, Capability: domain.CapEdit, Where: domain.Where{Projects: []domain.ProjectID{scope.Project}, EnvMode: domain.AxisAll, KeyMode: domain.AxisOnly, Keys: map[domain.ProjectID][]domain.RuleKeyItem{scope.Project: {{IsFolder: true, Folder: "db"}}}}}
				_, err := authz.NewTxAuthorizer(resolver, token).AuthorizeRule(t.Context(), authz.Identity{Principal: bob}, op, scope, rule)
				token.Invalidate()
				rollback()
				// Rules bind their environment names in the same
				// transaction (#1447): one more read.
				if !errors.Is(err, domain.ErrNotFound) || count != 4 {
					t.Fatalf("%s scope %+v: count=%d err=%v; want chain+grants+rules+environment names and uniform not found", op, scope, count, err)
				}
			}
		}
	})
}

func TestRulesManageableSharesCallerAndKeyMetadata(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedRulesFixture(t, db)
		where := whereIn(domain.AxisAll, nil, domain.AxisOnly, domain.RuleKeyItem{KeyID: f.dbKeyID})
		f.create(t, orgAdmin, service.RuleSpec{Target: frank, Capability: domain.CapManageMembers, Org: orgA, Where: where})
		count := 0
		token := authz.NewTxToken()
		defer token.Invalidate()
		var resolver *authn.Resolver
		if db.Engine() == store.EnginePostgres {
			txn, err := db.PG().BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer txn.Rollback(t.Context())
			resolver = authn.NewPG(countingPGTx{tx: txn, n: &count})
		} else {
			txn, err := db.SQLiteRead().BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer txn.Rollback()
			resolver = authn.NewSQLite(countingSqliteTx{tx: txn, n: &count})
		}
		targets := make([]domain.Rule, 101)
		for i := range targets {
			targets[i] = domain.Rule{Org: orgA, Capability: domain.CapEdit, Where: where}
		}
		targets[100].Where = whereIn(domain.AxisAll, nil, domain.AxisOnly, domain.RuleKeyItem{KeyID: f.strKeyID})
		held, err := authz.NewTxAuthorizer(resolver, token).RulesManageable(t.Context(), authz.Identity{Principal: frank, Class: domain.ClassHuman}, targets, domain.Scope{Org: orgA, Project: prjA1})
		if err != nil {
			t.Fatal(err)
		}
		if len(held) != len(targets) {
			t.Fatalf("%d decisions for %d targets", len(held), len(targets))
		}
		for i, want := range held {
			if want != (i < 100) {
				t.Fatalf("target %d held=%v", i, want)
			}
		}
		// Environment names (#1447) add one read binding the caller's rules
		// and one shared by every target, not one per row.
		if count != 6 {
			t.Fatalf("%d queries for 101 rows, want grants+rules+rule environment names+target environment names+2 unique key metadata lookups", count)
		}
	})
}

// A caller refused rule management learns nothing from the environment ids it
// sends (#1447): an id no environment has is refused exactly as one that
// exists, and only a proved caller hears that it names nothing.
func TestRuleCreateRefusalDoesNotProbeEnvironmentIDs(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedRulesFixture(t, db)
		spec := func(env domain.EnvID) service.RuleSpec {
			return service.RuleSpec{Target: frank, Capability: domain.CapRead, Org: orgA, Where: domain.Where{
				Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly,
				Envs: map[domain.ProjectID][]domain.EnvID{prjA1: {env}}, KeyMode: domain.AxisAll}}
		}
		for _, env := range []domain.EnvID{envA1, "env_no_such"} {
			if _, err := f.rules.Create(t.Context(), service.LocalPrincipal(bob), spec(env)); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("refused caller sending %s: %v, want the uniform not found", env, err)
			}
		}
		// Proved, it hears the id is stale, as when it sits beside a known one
		// (ADR: 409 naming it), not that the rule it would bind is malformed.
		for _, envs := range [][]domain.EnvID{{"env_no_such"}, {envA1, "env_no_such"}} {
			s := spec(envs[0])
			s.Where.Envs[prjA1] = envs
			var detail interface{ SafeDetail() string }
			if _, err := f.rules.Create(t.Context(), service.LocalPrincipal(orgAdmin), s); !errors.Is(err, service.ErrRuleEnvItemsStale) ||
				!errors.As(err, &detail) || !strings.Contains(detail.SafeDetail(), "env_no_such") {
				t.Fatalf("proved caller sending environment ids %v: %v, want the stale refusal naming env_no_such", envs, err)
			}
		}
		// A manager narrowed to dev answers an unknown id as it answers prod,
		// which it does not manage: neither says whether the id exists.
		dev := whereIn(domain.AxisOnly, map[domain.ProjectID][]domain.EnvID{prjA1: {envA1}}, domain.AxisAll)
		dev.EnvNames = []string{"dev"}
		for _, c := range []domain.Capability{domain.CapManageMembers, domain.CapRead} {
			f.create(t, orgAdmin, service.RuleSpec{Target: frank, Capability: c, Org: orgA, Where: dev})
		}
		narrowed := func(envs ...domain.EnvID) error {
			s := spec(envs[0])
			s.Where.Envs[prjA1] = envs
			s.Target = gina
			_, err := f.rules.Create(t.Context(), service.LocalPrincipal(frank), s)
			return err
		}
		if err := narrowed(envA1); err != nil {
			t.Fatalf("narrowed manager delegating dev: %v", err)
		}
		// Alone or beside dev, which it does manage.
		for _, env := range []domain.EnvID{envProd, "env_no_such", envB1} {
			if err := narrowed(env); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("narrowed manager sending %s: %v, want the uniform not found", env, err)
			}
			if err := narrowed(envA1, env); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("narrowed manager sending dev and %s: %v, want the uniform not found", env, err)
			}
		}
		// An environment item of a project the rule does not list is refused
		// from the request alone: a manager of a1 only learns nothing about
		// a2's environment ids or the names they share with a1's.
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('usr_a1mgr', 'human', "+ts+")")
		for _, c := range []string{"manage-members", "read"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_a1mgr_"+c+"', 'usr_a1mgr', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
		}
		outside := func(env domain.EnvID) error {
			s := spec(envA1)
			s.Where.Envs = map[domain.ProjectID][]domain.EnvID{prjA2: {env}}
			_, err := f.rules.Create(t.Context(), service.LocalPrincipal("usr_a1mgr"), s)
			return err
		}
		existing, unknown := outside(envA2), outside("env_no_such")
		if !errors.Is(existing, domain.ErrInvalid) || !errors.Is(unknown, domain.ErrInvalid) || existing.Error() != unknown.Error() {
			t.Fatalf("an item of an unlisted project: existing id %v, unknown id %v; want the same invalid refusal", existing, unknown)
		}
		// Beside an item of its own listed project, the unlisted item is
		// refused all the same, by the same refusal.
		mixed := func(env domain.EnvID) error {
			s := spec(envA1)
			s.Where.Envs[prjA2] = []domain.EnvID{env}
			_, err := f.rules.Create(t.Context(), service.LocalPrincipal("usr_a1mgr"), s)
			return err
		}
		if err := mixed(envA2); !errors.Is(err, domain.ErrInvalid) || err.Error() != existing.Error() {
			t.Fatalf("listed and unlisted items: %v, want %v", err, existing)
		}
		if err := mixed("env_no_such"); !errors.Is(err, domain.ErrInvalid) || err.Error() != existing.Error() {
			t.Fatalf("listed and an unknown unlisted item: %v, want %v", err, existing)
		}
	})
}

// A caller holding a manage rule with key items learns nothing from query work
// about a project or organisation it is refused in (#1611): an existing one,
// named by the rule or not, costs what a missing one does, and a foreign
// organisation what a missing one does, whether or not the key ids it sends
// exist.
func TestRuleDelegationRefusalWorkHidesProjectExistence(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedRulesFixture(t, db)
		f.create(t, orgAdmin, service.RuleSpec{Target: frank, Capability: domain.CapManageMembers, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisOnly, domain.RuleKeyItem{KeyID: f.dbKeyID})})
		scopes := []domain.Scope{
			{Org: orgA, Project: prjA1}, {Org: orgA, Project: prjA2}, {Org: orgA, Project: "missing-project"},
			{Org: orgB, Project: prjB1}, {Org: "missing-org", Project: prjA1},
		}
		for _, keys := range [][]string{{f.strKeyID}, {"key_no_such", f.strKeyID}} {
			// Per organisation class: one the caller holds the rule in, and one
			// it does not, foreign or missing.
			wants := map[bool]int{}
			for _, scope := range scopes {
				var items []domain.RuleKeyItem
				for _, id := range keys {
					items = append(items, domain.RuleKeyItem{KeyID: id})
				}
				rule := domain.Rule{Org: scope.Org, Capability: domain.CapEdit, Where: domain.Where{
					Projects: []domain.ProjectID{scope.Project}, EnvMode: domain.AxisAll, KeyMode: domain.AxisOnly,
					Keys: map[domain.ProjectID][]domain.RuleKeyItem{scope.Project: items}}}
				var err error
				count := countedResolver(t, t.Context(), db, func(r *authn.Resolver) {
					token := authz.NewTxToken()
					defer token.Invalidate()
					_, err = authz.NewTxAuthorizer(r, token).AuthorizeRule(t.Context(), authz.Identity{Principal: frank, Class: domain.ClassHuman}, authz.OpRuleCreate, scope, rule)
				})
				if !errors.Is(err, domain.ErrNotFound) {
					t.Fatalf("scope %+v keys %v: %v, want uniform not found", scope, keys, err)
				}
				held := scope.Org == orgA
				if wants[held] == 0 {
					wants[held] = count
				}
				if count != wants[held] {
					t.Errorf("scope %+v keys %v: %d statements, want %d as the first such organisation scope", scope, keys, count, wants[held])
				}
			}
		}
	})
}

// The per-principal candidacy read answers exactly what reading the org's grant
// and rule lines answered, in one statement whether the principal is a member, a
// principal of another org only, or no principal at all, and likewise for a
// missing org (#1679).
func TestIncidentOrgMemberExistsMatchesTheOrgListingInOneQuery(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		for _, q := range []string{
			`INSERT INTO principals (id, kind, created_at) VALUES ('usr_rule_only', 'human', ` + ts + `)`,
			`INSERT INTO principals (id, kind, created_at) VALUES ('usr_no_origin', 'human', ` + ts + `)`,
			`INSERT INTO principals (id, kind, created_at) VALUES ('usr_other_org', 'human', ` + ts + `)`,
			`INSERT INTO rules (id,org_id,principal_id,capability,project_mode,env_mode,key_mode,created_by,created_at) VALUES ('rul_it_member', 'org_a', 'usr_rule_only', 'read', 'all', 'all', 'all', 'usr_rule_only', ` + ts + `)`,
			`INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_it_no_origin', 'usr_no_origin', 'read', 'org_a', ` + ts + `)`,
			`INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_it_other', 'usr_other_org', 'read', 'org_b', ` + ts + `)`,
			`INSERT INTO grant_origins (id, grant_id, kind, subject, created_at) VALUES ('gro_it_other', 'g_it_other', 'manual', 'usr_other_org', ` + ts + `)`,
		} {
			execRaw(t, db, q)
		}
		count := 0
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
		ids := []domain.PrincipalID{"usr_rule_only", "usr_no_origin", "usr_other_org", "usr_missing", alice, bob, orgAdmin}
		for _, org := range []string{"org_a", "org_b", "org_missing"} {
			lines, err := resolver.GrantLinesInOrg(t.Context(), org)
			if err != nil {
				t.Fatal(err)
			}
			rules, err := resolver.RuleLinesInOrg(t.Context(), org)
			if err != nil {
				t.Fatal(err)
			}
			var listed []domain.PrincipalID
			for _, l := range lines {
				listed = append(listed, l.Principal)
			}
			for _, l := range rules {
				listed = append(listed, l.Principal)
			}
			for _, p := range ids {
				count = 0
				got, err := resolver.IncidentOrgMemberExists(t.Context(), domain.OrgID(org), p)
				if err != nil {
					t.Fatal(err)
				}
				if want := slices.Contains(listed, p); got != want || count != 1 {
					t.Errorf("%s in %s = %v in %d queries, want %v in 1", p, org, got, count, want)
				}
			}
			if org == "org_a" && (!slices.Contains(listed, "usr_rule_only") || slices.Contains(listed, "usr_no_origin") || slices.Contains(listed, "usr_other_org")) {
				t.Fatalf("fixture does not separate the candidacy cases: %v", listed)
			}
		}
	})
}
