package isolation

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A manager may type environment names they cannot see (#1712). A refusal of a
// caller who does not manage the name, sending names alone, must not tell a name
// an environment carries from one none does: the same answer, the same audit
// records and the same number of statements.
func TestRuleCreateRefusalHidesWhetherATypedEnvironmentNameExists(t *testing.T) {
	counter := &statementCounter{names: map[string]int{}}
	for _, engine := range []struct {
		name string
		open func(*testing.T) *store.DB
		sent func() int
	}{
		{"sqlite", func(t *testing.T) *store.DB {
			return seededDB(t, func(t *testing.T) *store.DB {
				return openEngine(t, store.EngineSQLite, func(t *testing.T, cfg store.Config) (*store.DB, error) {
					cfg.SQLiteDriver = corsQueryDriverName
					return openIsolationFixture(t, cfg)
				})
			})
		}, func() int { return int(corsQueryDriver.queries.Load()) }},
		{"postgres", func(t *testing.T) *store.DB { return openObservedPostgres(t, counter) },
			func() int {
				counter.mu.Lock()
				defer counter.mu.Unlock()
				return statementTotal(counter.names)
			}},
	} {
		t.Run(engine.name, func(t *testing.T) {
			db := engine.open(t) // seeded
			f := seedRulesFixture(t, db)
			// frank manages members of dev alone, through a rule: no See.
			dev := domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"dev"}, KeyMode: domain.AxisAll}
			f.create(t, orgAdmin, service.RuleSpec{Target: frank, Capability: domain.CapManageMembers, Org: orgA, Where: dev})
			// hank manages the whole project's members through a grant: no See.
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_hank_mm', '"+string(hank)+"', 'manage-members', 'org_a', 'prj_a1', NULL, "+ts+")")

			// audited lists every audit record written since the last call, without
			// the columns that differ between any two records.
			last := map[string]int64{}
			audited := func() string {
				var out []string
				for _, table := range []string{"audit_tenant_events", "audit_instance_events"} {
					columns := []string{"type", "actor_id", "actor_class", "actor_credential_id", "authority_id", "origin", "outcome", "object_type", "object_id", "payload"}
					if table == "audit_tenant_events" {
						columns = append(columns, "scope_class", "org_id", "project_id", "env_id")
					}
					for _, column := range columns {
						rows := "SELECT COALESCE(" + column + ", '') AS c FROM " + table + " WHERE seq > "
						n := queryInt(t, db, "SELECT COUNT(*) FROM "+table+" WHERE seq > "+strconv.FormatInt(last[table], 10))
						for i := range n {
							out = append(out, table+"."+column+"="+queryString(t, db, rows+strconv.FormatInt(last[table], 10)+" ORDER BY seq LIMIT 1 OFFSET "+strconv.FormatInt(int64(i), 10)))
						}
					}
					last[table] = queryInt(t, db, "SELECT COALESCE(MAX(seq), 0) FROM "+table)
				}
				return strings.Join(out, "\n")
			}
			type refusal struct {
				answer, detail, audit string
				statements            int
			}
			refuse := func(t *testing.T, caller domain.PrincipalID, capability domain.Capability, want error, names ...string) refusal {
				t.Helper()
				spec := service.RuleSpec{Target: gina, Capability: capability, Org: orgA, Where: domain.Where{
					Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: names, KeyMode: domain.AxisAll}}
				audited()
				before := engine.sent()
				_, err := f.rules.Create(t.Context(), service.LocalPrincipal(caller), spec)
				statements := engine.sent() - before
				if !errors.Is(err, want) {
					t.Fatalf("%s naming %v: %v, want %v", caller, names, err, want)
				}
				out := refusal{answer: err.Error(), statements: statements, audit: audited()}
				var detail interface{ SafeDetail() string }
				if errors.As(err, &detail) {
					out.detail = detail.SafeDetail()
				}
				return out
			}
			for _, c := range []struct {
				name       string
				caller     domain.PrincipalID
				capability domain.Capability
				want       error
				existing   []string
				missing    []string
			}{
				{"no authority", bob, domain.CapRead, domain.ErrNotFound, []string{"prod"}, []string{"nope"}},
				{"outside the managed names", frank, domain.CapRead, domain.ErrNotFound, []string{"prod"}, []string{"nope"}},
				{"beside a managed name", frank, domain.CapRead, domain.ErrNotFound, []string{"dev", "prod"}, []string{"dev", "nope"}},
				{"capability not held", hank, domain.CapRead, service.ErrGrantorLacksCapability, []string{"prod"}, []string{"nope"}},
			} {
				t.Run(c.name, func(t *testing.T) {
					// The first call of a session prepares what later ones reuse.
					refuse(t, c.caller, c.capability, c.want, c.missing...)
					existing := refuse(t, c.caller, c.capability, c.want, c.existing...)
					missing := refuse(t, c.caller, c.capability, c.want, c.missing...)
					if existing.statements == 0 || existing != missing {
						t.Fatalf("existing name:\n%+v\nmissing name:\n%+v", existing, missing)
					}
					t.Logf("%d statements, audit:\n%s", existing.statements, existing.audit)
				})
			}
		})
	}
}
