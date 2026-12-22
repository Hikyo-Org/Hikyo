package isolation

import (
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// The two reads that span the org's projects, called directly (their reviewed
// pins name this test): one person has a request and a personal value in both
// orgs, and each read returns only those of the org it is given.
func TestRemoveMemberReadsStopAtTheOrg(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		_, leaver := leaverFixture(t, db, "leaver-reads")
		execRaw(t, db, `INSERT INTO access_requests (id, org_id, project_id, environment_id, policy_id, policy_version, requester_principal_id, capabilities, duration_seconds, reason, state, created_at, review_expires_at) VALUES ('ar_leaver_a', 'org_a', 'prj_a1', 'env_a1', 'pol_a', 1, '`+string(leaver)+`', '["reveal"]', 3600, 'org a', 'open', `+ts+`, `+ts+`)`)
		read := func(org string) (requests, values []string) {
			t.Helper()
			if db.Engine() == store.EngineSQLite {
				q := sqlitegen.New(db.SQLiteWrite())
				rs, err := q.ListActiveAccessRequestsInOrg(t.Context(), sqlitegen.ListActiveAccessRequestsInOrgParams{ChainOrgID: org, Requester: string(leaver)})
				if err != nil {
					t.Fatal(err)
				}
				vs, err := q.PersonalValuesHeldInOrg(t.Context(), sqlitegen.PersonalValuesHeldInOrgParams{ChainOrgID: org, Owner: string(leaver)})
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range rs {
					requests = append(requests, r.ID)
				}
				for _, v := range vs {
					values = append(values, v.ProjectID)
				}
				return requests, values
			}
			q := pggen.New(db.PG())
			rs, err := q.ListActiveAccessRequestsInOrg(t.Context(), pggen.ListActiveAccessRequestsInOrgParams{ChainOrgID: org, Requester: string(leaver)})
			if err != nil {
				t.Fatal(err)
			}
			vs, err := q.PersonalValuesHeldInOrg(t.Context(), pggen.PersonalValuesHeldInOrgParams{ChainOrgID: org, Owner: string(leaver)})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rs {
				requests = append(requests, r.ID)
			}
			for _, v := range vs {
				values = append(values, v.ProjectID)
			}
			return requests, values
		}
		for org, want := range map[string]struct{ request, project string }{
			"org_a": {"ar_leaver_a", "prj_a1"},
			"org_b": {"ar_leaver_b", "prj_b1"},
		} {
			requests, values := read(org)
			if !slices.Equal(requests, []string{want.request}) {
				t.Errorf("ListActiveAccessRequestsInOrg(%s) = %v, want only %s", org, requests, want.request)
			}
			if !slices.Equal(values, []string{want.project}) {
				t.Errorf("PersonalValuesHeldInOrg(%s) = values in %v, want one in %s", org, values, want.project)
			}
		}
	})
}
