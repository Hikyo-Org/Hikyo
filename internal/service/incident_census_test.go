package service

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// The account census counts what is stored, not what the gated authorization
// reader would answer: a contained or privacy-restricted target is exactly when
// the count matters, and that reader answers none for it.
func TestIncidentCensusCountsRulesOfAGatedTarget(t *testing.T) {
	db := adapterServiceDB(t)
	for _, stmt := range []string{
		`INSERT INTO principals (id,kind,created_at) VALUES ('usr_census','human','2026-08-17T00:00:00Z')`,
		`INSERT INTO grants (id,principal_id,capability,org_id,created_at) VALUES ('gr_census','usr_census','read','org_adapter','2026-08-17T00:00:00Z')`,
		`INSERT INTO rules (id,principal_id,capability,org_id,env_mode,key_mode,created_by,created_at) VALUES ('rul_census','usr_census','read','org_adapter','all','all','usr_census','2026-08-17T00:00:00Z')`,
		`INSERT INTO rule_items (id,rule_id,org_id,axis,project_id) VALUES ('rli_census','rul_census','org_adapter','project','prj_adapter')`,
		// A second item on the same rule: the rule is counted once.
		`INSERT INTO rule_items (id,rule_id,org_id,axis,project_id) VALUES ('rli_census2','rul_census','org_adapter','project','prj_adapter')`,
	} {
		if _, err := db.SQLiteWrite().ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	s := &Incidents{DB: db}
	census := func() IncidentCensus {
		t.Helper()
		var got IncidentCensus
		err := tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
			c := newCollector(0)
			a := incidentAccess{kind: domain.IncidentScopeAccount, scopeID: "usr_census", footprint: []domain.OrgID{"org_adapter"}}
			if err := s.collectAccount(ctx, az, a, s.now(), c); err != nil {
				return err
			}
			got = c.census
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := census(); got.Rules != 1 || got.Grants != 1 {
		t.Fatalf("census of an active target = %+v, want 1 grant and 1 rule", got)
	}
	if _, err := db.SQLiteWrite().ExecContext(t.Context(), `UPDATE principals SET privacy_state = 'restricted', containment_state = 'contained' WHERE id = 'usr_census'`); err != nil {
		t.Fatal(err)
	}
	if got := census(); got.Rules != 1 || got.Grants != 1 {
		t.Fatalf("census of a restricted, contained target = %+v, want the same 1 grant and 1 rule", got)
	}
}

// BenchmarkIncidentMember is one org incident owner's membership check in an org
// with 10,000 grant lines and 1,000 rules (#1679), the size an incident repeats
// it at for each account and rotation item.
func BenchmarkIncidentMember(b *testing.B) {
	db, err := openServiceFixture(b, store.Config{Engine: store.EngineSQLite, Path: filepath.Join(b.TempDir(), "member.db")})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	const ts = `'2026-08-17T00:00:00Z'`
	for _, q := range []string{
		`INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('org_bench','bench',TRUE,'{}',` + ts + `)`,
		`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i<999)
		 INSERT INTO principals (id,kind,created_at) SELECT 'usr_bench_' || i,'human',` + ts + ` FROM n`,
		`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i<9999)
		 INSERT INTO grants (id,principal_id,capability,org_id,created_at) SELECT 'grt_bench_' || i,'usr_bench_' || (i % 1000),'read','org_bench',` + ts + ` FROM n`,
		`INSERT INTO grant_origins (id,grant_id,kind,subject,created_at) SELECT 'gro_' || id, id, 'manual', principal_id, created_at FROM grants`,
		`INSERT INTO rules (id,org_id,principal_id,capability,project_mode,env_mode,key_mode,created_by,created_at)
		 SELECT 'rul_' || id, 'org_bench', id, 'read', 'all', 'all', 'all', id, created_at FROM principals WHERE id LIKE 'usr_bench_%'`,
		`INSERT INTO accounts (id,principal_id,username,display_name,created_at) VALUES ('acc_bench','usr_bench_500','bench','Bench',` + ts + `)`,
	} {
		if _, err := db.SQLiteWrite().ExecContext(b.Context(), q); err != nil {
			b.Fatalf("%s: %v", q, err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := tx.Read(b.Context(), db, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
			member, selected, err := incidentMember(ctx, az, "org_bench", "usr_bench_500")
			if err == nil && (!member || !selected) {
				b.Fatalf("member=%v selected=%v, want a selected member", member, selected)
			}
			return err
		}); err != nil {
			b.Fatal(err)
		}
	}
}
