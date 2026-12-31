package conformance

import (
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Two orgs that vote at the same time touch no common row, so neither may make
// the other retry. A vote allowed by a grant used to read approval_requests and
// approval_votes whole while they were small, which under SERIALIZABLE locks
// them against every other org (#2207). The fix helps once the two orgs' rows
// lie on separate index pages; tables of one index page still conflict.
func TestOverlappingApprovalVotesInTwoOrgsNeedNoRetryPostgres(t *testing.T) {
	// PostgreSQL scans a small table whole. A table that small has one index
	// page, which the two orgs would share, so the tables here are larger and
	// the price of an index page makes the planner scan them all the same.
	dsn, err := url.Parse(postgresTestDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	// Appended, not re-encoded: Encode writes a space as +, which a DSN query
	// does not decode.
	if dsn.RawQuery != "" {
		dsn.RawQuery += "&"
	}
	dsn.RawQuery += "random_page_cost=10000"
	db, err := admitConformanceFixture(t, store.Config{Engine: store.EnginePostgres, DSN: dsn.String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	seedAdmin(t, db)
	// Ids are time-ordered, so what a filler org stores lies between the two
	// tenants. Without it they share index pages, which are locked whole.
	filler := func() {
		t.Helper()
		id := string(queryBlob(t, db, "SELECT uuidv7()::text"))
		execConformance(t, db, strings.ReplaceAll(`
			INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('org_@','filler @',TRUE,'{}',now());
			INSERT INTO projects (id,org_id,name,created_at) VALUES ('prj_@','org_@','p',now());
			INSERT INTO environments (id,org_id,project_id,name,note,created_at,display_order) VALUES ('env_@','org_@','prj_@','dev','',now(),0)`, "@", id))
	}

	type tenant struct {
		voter   service.Actor
		env     domain.Scope
		request string
	}
	var tenants [2]tenant
	approvals := &service.Approvals{DB: db, Auth: &service.Auth{DB: db}, Keyring: sharedKeyring(t, db)}
	for i := range tenants {
		label := fmt.Sprintf("votes%d", i)
		filler()
		who, scope, values, envs, keys := valueFixture(t, db, label)
		actor := service.LocalPrincipal(who)
		env := mustEnv(t, envs, actor, scope, "dev")
		mustKey(t, keys, actor, scope, "KEY", string(schema.Config), schema.DefaultPresenceRules())
		voter := newPrincipal(t, db, "usr_"+label+"_voter", []grantSpec{
			{"read", domain.Scope{Org: scope.Org}}, {"publish", domain.Scope{Org: scope.Org}},
		})
		grantOrg(t, db, who, scope.Org, label+"_admin", "project-settings", "manage-members")
		if _, err := approvals.CreatePolicy(t.Context(), actor, scope, service.ApprovalPolicyInput{
			EnvironmentID: string(env.Env), MinApprovals: 1, RequestTTLSeconds: 3600, Enabled: true,
			Approvers: []service.ApprovalApproverSpec{{Kind: "principal", SubjectID: string(voter)}},
		}); err != nil {
			t.Fatal(err)
		}
		staged, err := values.Set(t.Context(), actor, env, "KEY", "value", nil)
		if err != nil {
			t.Fatal(err)
		}
		result := publishVersions(t, db, actor, env, staged.VersionID)
		if result.CreatedApprovalRequest == nil {
			t.Fatalf("publish under a policy created no request: %+v", result)
		}
		tenants[i] = tenant{service.LocalPrincipal(voter), env, result.CreatedApprovalRequest.ID}
	}
	filler()
	// A vote reads its (request, voter) place in this index, and inserts there.
	// Votes whose ids sort between the two requests keep the places on separate
	// pages.
	first := min(tenants[0].request, tenants[1].request)
	execConformance(t, db, `INSERT INTO approval_requests (id,org_id,project_id,environment_id,policy_id,policy_version,requester_principal_id,base_revision,version_ids,closed_version_ids,key_ids,preview_token_digest,state,purpose,created_at,expires_at)
		SELECT r.id||'_'||g,r.org_id,r.project_id,r.environment_id,r.policy_id,1,r.requester_principal_id,0,'[]','[]','[]','x','open','',now(),now()+interval '1 hour'
		FROM approval_requests r, generate_series(1,600) g WHERE r.id = $1`, first)
	execConformance(t, db, `INSERT INTO approval_votes (id,org_id,project_id,environment_id,request_id,principal_id,decision,created_at)
		SELECT 'avote_'||id,org_id,project_id,environment_id,id,requester_principal_id,'approve',now() FROM approval_requests WHERE starts_with(id, $1||'_')`, first)
	// The audit commit order reads the end of an index every org appends to
	// (#2087). Every attempt that casts its vote counts itself, which other
	// sessions see at once, and waits until the other vote casts too: both have
	// then read everything before either commits.
	execConformance(t, db, `DROP TRIGGER audit_tenant_assign_commit_seq ON audit_tenant_events;
		CREATE SEQUENCE vote_attempts;
		CREATE FUNCTION hold_vote() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			PERFORM nextval('vote_attempts');
			FOR i IN 1..1000 LOOP
				EXIT WHEN (SELECT last_value FROM vote_attempts) >= 2;
				PERFORM pg_sleep(0.01);
			END LOOP;
			IF (SELECT last_value FROM vote_attempts) < 2 THEN RAISE EXCEPTION 'the two votes did not overlap'; END IF;
			RETURN NEW; END $$;
		CREATE TRIGGER hold_vote BEFORE INSERT ON approval_votes FOR EACH ROW EXECUTE FUNCTION hold_vote()`)
	execConformance(t, db, "VACUUM ANALYZE")
	var votes sync.WaitGroup
	for i, tn := range tenants {
		votes.Go(func() {
			if _, err := approvals.Vote(t.Context(), tn.voter, tn.env, tn.request, "approve"); err != nil {
				t.Errorf("org %d vote: %v", i, err)
			}
		})
	}
	votes.Wait()
	if got := string(queryBlob(t, db, "SELECT last_value::text FROM vote_attempts")); got != "2" {
		t.Errorf("two votes took %s attempts, want 2", got)
	}
}
