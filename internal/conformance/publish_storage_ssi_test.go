package conformance

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// overlapPublish counts a publish's attempts and holds the first one, after its
// snapshot is taken, until every publish of the round has reached that point.
type overlapPublish struct {
	attempts atomic.Int64
	once     sync.Once
	round    *sync.WaitGroup
}

func (p *overlapPublish) BeforeProjectLock([]string) { p.attempts.Add(1) }
func (p *overlapPublish) AfterBaselineRead([]string) {
	p.once.Do(func() { p.round.Done(); p.round.Wait() })
}

// Two orgs that publish at the same time touch no common row, so neither may
// make the other retry. The storage high-water check used to: it summed the
// payload tables, and under SERIALIZABLE both a sequential scan and an index
// read over more than 32 pages lock the whole table (#185). So did every read of
// a small table, which PostgreSQL scans whole.
func TestOverlappingPublishesInTwoOrgsNeedNoRetryPostgres(t *testing.T) {
	// Drafts are few on a real instance: pending_changes is one page here.
	t.Run("one value each", func(t *testing.T) { testOverlappingPublishes(t, 1, 0, false) })
	// Without a grant, authorization reads the draft before the project lock.
	t.Run("one value each, by access rule", func(t *testing.T) { testOverlappingPublishes(t, 1, 0, true) })
	// Enough values to fill a page with versions of the org's own accounting row,
	// which must not reach the other org. Drafts of a filler org lie between.
	t.Run("40 values each", func(t *testing.T) { testOverlappingPublishes(t, 40, 300, false) })
}

func testOverlappingPublishes(t *testing.T, changed, fillerDrafts int, byRule bool) {
	const keysPerOrg, revisions, rounds = 40, 600, 5
	db, err := admitConformanceFixture(t, store.Config{Engine: store.EnginePostgres, DSN: postgresTestDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	seedAdmin(t, db)

	// Ids are time-ordered, so what a filler org stores lies between what was
	// stored before and after it. Without it the two orgs share index pages.
	filler := func() {
		t.Helper()
		id := string(queryBlob(t, db, "SELECT uuidv7()::text"))
		execConformance(t, db, fmt.Sprintf(strings.ReplaceAll(`
			INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('org_@','filler @',TRUE,'{}',now());
			INSERT INTO projects (id,org_id,name,created_at) VALUES ('prj_@','org_@','p',now());
			INSERT INTO environments (id,org_id,project_id,name,note,created_at,display_order) VALUES ('env_@','org_@','prj_@','dev','',now(),0);
			INSERT INTO keys (id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,created_at)
				SELECT 'key_@_'||g,'org_@','prj_@','K'||g,'','config','',FALSE,'','{}','none','none',now() FROM generate_series(1,300) g;
			INSERT INTO value_entries (id,org_id,project_id,environment_id,key_id,ciphertext,updated_at,updated_by)
				SELECT 'val_@_'||g,'org_@','prj_@','env_@','key_@_'||g,decode(repeat('00',300),'hex'),now(),'u' FROM generate_series(1,300) g;
			INSERT INTO pending_changes (id,org_id,project_id,environment_id,key_id,owner_id,operation,staged_from_revision,staged_from_entry,created_at)
				SELECT 'pnd_@_'||g,'org_@','prj_@','env_@','key_@_'||g,'usr_conformance_admin','unset',0,'',now() FROM generate_series(1,%d) g;
			INSERT INTO snapshots (id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at,payload_bytes)
				SELECT 'snp_@_'||g,'org_@','prj_@','env_@',g,1,'u',now(),CASE g WHEN 1 THEN 300*300 ELSE 0 END FROM generate_series(1,300) g;
			INSERT INTO snapshot_entries (id,org_id,project_id,environment_id,snapshot_id,key_id,key_name,classification,ciphertext,value_entry_id)
				SELECT 'sne_@_'||g,'org_@','prj_@','env_@','snp_@_1','key_@_'||g,'K'||g,'config',decode(repeat('00',300),'hex'),'v' FROM generate_series(1,300) g`, "@", id), fillerDrafts))
	}

	type tenant struct {
		actor  service.Actor
		env    domain.Scope
		values *service.Values
	}
	stage := func(tn tenant, keys int, value string) []string {
		t.Helper()
		versions := make([]string, keys)
		for k := range versions {
			staged, err := tn.values.Set(t.Context(), tn.actor, tn.env, fmt.Sprintf("KEY_%02d", k), value, nil)
			if err != nil {
				t.Fatal(err)
			}
			versions[k] = staged.VersionID
		}
		return versions
	}
	var tenants [2]tenant
	for i := range tenants {
		who, scope, values, envs, keys := valueFixture(t, db, fmt.Sprintf("overlap%d", i))
		actor := service.LocalPrincipal(who)
		env := mustEnv(t, envs, actor, scope, "dev")
		for k := range keysPerOrg {
			mustKey(t, keys, actor, scope, fmt.Sprintf("KEY_%02d", k), string(schema.Config), schema.DefaultPresenceRules())
		}
		tenants[i] = tenant{actor, env, values}
		publishVersions(t, db, actor, env, stage(tenants[i], keysPerOrg, strings.Repeat("v", 200))...)
		if byRule {
			if _, err := (&service.Rules{DB: db}).Create(t.Context(), service.LocalPrincipal(admin), service.RuleSpec{
				Target: who, Capability: domain.CapPublish, Org: scope.Org,
				Where: domain.Where{Projects: []domain.ProjectID{scope.Project}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll},
			}); err != nil {
				t.Fatal(err)
			}
			execConformance(t, db, "DELETE FROM grants WHERE principal_id = $1 AND capability = 'publish'", string(who))
		}
		filler()
	}
	// A long history below the live revisions, the two orgs interleaved, so that
	// each org's snapshots and entries lie on more than 32 pages.
	execConformance(t, db, fmt.Sprintf(`
		CREATE TEMP TABLE live AS SELECT DISTINCT ON (s.environment_id) s.* FROM snapshots s JOIN orgs o ON o.id = s.org_id
			WHERE o.name LIKE 'overlap%%' ORDER BY s.environment_id, s.revision DESC;
		INSERT INTO snapshots (id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at,payload_bytes)
			SELECT 'snp_hist_'||environment_id||'_'||g,org_id,project_id,environment_id,-g,schema_revision,published_by,published_at,payload_bytes
			FROM generate_series(1,%[1]d) g CROSS JOIN live ORDER BY g, org_id;
		INSERT INTO snapshot_entries (id,org_id,project_id,environment_id,snapshot_id,key_id,key_name,classification,ciphertext,value_entry_id)
			SELECT 'sne_hist_'||g||'_'||e.id,e.org_id,e.project_id,e.environment_id,'snp_hist_'||e.environment_id||'_'||g,e.key_id,e.key_name,e.classification,e.ciphertext,e.value_entry_id
			FROM generate_series(1,%[1]d) g CROSS JOIN live JOIN snapshot_entries e ON e.snapshot_id = live.id ORDER BY g, e.org_id;
		DROP TABLE live`, revisions))
	// Two other causes of retries are kept out: the audit commit order reads the
	// end of an index every org appends to (#2087), and neighbouring rows share
	// heap pages (the CLUSTER below). The CLUSTER also keeps an org's values on
	// few pages: more than 32 lock the whole table. The server's settings are its
	// defaults.
	execConformance(t, db, "DROP TRIGGER audit_tenant_assign_commit_seq ON audit_tenant_events")
	execConformance(t, db, "VACUUM ANALYZE")

	for round := range rounds {
		filler()
		var versions [len(tenants)][]string
		for i, tn := range tenants {
			versions[i] = stage(tn, changed, fmt.Sprintf("round-%d", round))
		}
		// Rows written at the same moment share heap pages, and three reads on a
		// page lock all of it. Order the two tables that publishes also delete
		// from by org, so that filler lies between the tenants there too.
		execConformance(t, db, `CLUSTER value_entries USING value_entries_org_id_project_id_environment_id_key_id_key;
			CLUSTER pending_changes USING pending_changes_org_id_project_id_environment_id_key_id_own_key`)
		// Ordinary reads on every connection, often enough that PostgreSQL caches a
		// plan for the statements they share with a publish. While there are few
		// drafts, that plan scans the table.
		revisions := revisionSvc(t, db)
		for range 12 {
			var readers sync.WaitGroup
			for i := range 10 {
				tn := tenants[i%len(tenants)]
				readers.Go(func() {
					if _, err := revisions.Signals(t.Context(), tn.actor, tn.env); err != nil {
						t.Error(err)
					}
				})
			}
			readers.Wait()
		}
		var arrived, done sync.WaitGroup
		arrived.Add(len(tenants))
		var probes [len(tenants)]*overlapPublish
		for i, tn := range tenants {
			probe := &overlapPublish{round: &arrived}
			probes[i] = probe
			revisions := revisionSvc(t, db)
			revisions.PublishProbe = probe
			done.Go(func() {
				defer probe.AfterBaselineRead(nil) // a publish refused early must not strand the other
				if _, err := revisions.PublishPlanned(t.Context(), tn.actor, tn.env, service.PublishRequest{VersionIDs: versions[i]}); err != nil {
					t.Errorf("round %d, org %d: %v", round, i, err)
				}
			})
		}
		done.Wait()
		for i, probe := range probes {
			if n := probe.attempts.Load(); n != 1 {
				t.Errorf("round %d, org %d: published after %d attempts, want 1", round, i, n)
			}
		}
	}
	assertStoredPayloadExact(t, db)
}
