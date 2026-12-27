package conformance

import (
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A generic plan for a paged audit read cannot leave out the open time range,
// and so reads the time index of every org. Every page is planned for its
// values, also after the runs that let PostgreSQL choose a generic plan (#2171).
func TestAuditPagesKeepACustomPlanPostgres(t *testing.T) {
	db, err := admitConformanceFixture(t, store.Config{Engine: store.EnginePostgres, DSN: postgresTestDSN(t), PostgresPoolMax: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	seedAdmin(t, db)
	who, scope := tenantFixture(t, db, "plans")
	grantOrg(t, db, who, scope.Org, "plans", "audit-read")
	grantOrg(t, db, admin, scope.Org, "plans_admin", "audit-read")
	seed(t, db, []string{`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at)
		VALUES ('grt_plans_instance', 'usr_plans', 'audit-read', NULL, NULL, NULL, '2026-01-01T00:00:00Z')`})
	env := scope
	env.Env = "env_plans"
	execConformance(t, db, fmt.Sprintf(`INSERT INTO environments (id,org_id,project_id,name,note,created_at,display_order)
		VALUES ('%s','%s','%s','dev','',now(),0)`, env.Env, env.Org, env.Project))
	// 200 other orgs, and enough rows of this one for several pages.
	execConformance(t, db, fmt.Sprintf(`INSERT INTO audit_tenant_events (id,type,schema_version,occurred_at,occurred_asserted,actor_id,actor_class,
			scope_class,org_id,project_id,env_id,object_type,object_id,outcome,correlation_id,source_ip,user_agent,origin,payload)
		SELECT 'evt_plan_'||g,'value.revealed',1,now(),FALSE,'usr_x','human','env',
			CASE WHEN g %% 200 = 0 THEN '%s' ELSE 'org_'||(g %% 200) END,
			CASE WHEN g %% 200 = 0 THEN '%s' ELSE 'prj_x' END,
			CASE WHEN g %% 200 = 0 THEN '%s' ELSE 'env_x' END,
			'value','val','success','cor','','','api','{}'
		FROM generate_series(1,100000) g`, env.Org, env.Project, env.Env))
	execConformance(t, db, `INSERT INTO audit_instance_events (id,type,schema_version,occurred_at,occurred_asserted,actor_id,actor_class,
			object_type,object_id,outcome,correlation_id,source_ip,user_agent,origin,payload)
		SELECT 'evt_inst_'||g,'value.revealed',1,now(),FALSE,'usr_x','human','value','val','success','cor','','','api','{}'
		FROM generate_series(1,2000) g`)
	execConformance(t, db, "ANALYZE audit_tenant_events; ANALYZE audit_instance_events")

	audits := &service.Audits{DB: db}
	filter := store.AuditFilter{Limit: 10}
	// Ten rounds are past the five after which PostgreSQL may go generic.
	for range 10 {
		for _, s := range []domain.Scope{{Org: scope.Org}, scope, env} {
			if _, err := audits.Query(t.Context(), who, s, filter); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := audits.InstanceQuery(t.Context(), who, filter); err != nil {
			t.Fatal(err)
		}
	}
	// One export of each variant is many pages of one row batch.
	for _, s := range []domain.Scope{{Org: scope.Org}, scope, env} {
		if err := audits.Export(t.Context(), who, s, store.AuditFilter{}, 50, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if err := audits.InstanceExport(t.Context(), who, store.AuditFilter{}, 200, io.Discard); err != nil {
		t.Fatal(err)
	}

	// One line per statement: name, generic plans, custom plans.
	got := string(queryBlob(t, db, `SELECT COALESCE(string_agg(concat_ws(' ', substring(statement FROM '-- name: (\w+)'), generic_plans, custom_plans), E'\n'), '')
		FROM pg_prepared_statements WHERE statement ~ '-- name: Page(Tenant|Instance)Audit'`))
	lines := strings.Split(got, "\n")
	for _, line := range lines {
		var name string
		var generic, custom int
		if _, err := fmt.Sscan(line, &name, &generic, &custom); err != nil {
			t.Fatalf("statement %q: %v", line, err)
		}
		if generic != 0 || custom < 6 {
			t.Errorf("%s ran %d generic and %d custom plans; want no generic plan in at least 6 runs", name, generic, custom)
		}
	}
	if len(lines) != 8 {
		t.Errorf("saw %d paged audit statements, want 8", len(lines))
	}
}
