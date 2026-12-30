package isolation

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A member reference in the form of an id names the principal with that id,
// also when another account's username equals it and when the principal's own
// account is gone.
func TestPersonalMemberReferenceInIDForm(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e := personalFixture(t, db, "pv-reference")
		ctx := t.Context()
		admin := service.Bearer(e.adminTok)
		present := e.admin.boot.PrincipalID
		e.setOwn(t, ceremonySecretA, e.keyA, personalPlain)
		other := domain.PrincipalID(queryString(t, db, `SELECT principal_id FROM accounts WHERE display_name = 'pv-reference-admin'`))
		grantOrgCap(t, db, "g_pv_reference_audit", other, domain.CapAuditRead)

		// Holders are read in id order: this one comes after the other account.
		const departed = domain.PrincipalID("usr_ffffffff-ffff-7fff-bfff-ffffffffffff")
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+string(departed)+`', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_pv_reference', 'machine', 'workload', `+ts+`)`)
		execRaw(t, db, `INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) `+
			`VALUES ('sa_pv_reference', 'mch_pv_reference', 'org_a', 'prj_a1', 'reference-bot', 'workload', `+ts+`, '`+string(departed)+`')`)
		for id, owner := range map[string]domain.PrincipalID{"pv_reference_other": other, "pv_reference_departed": departed} {
			execRaw(t, db, `INSERT INTO personal_values (id, org_id, project_id, environment_id, key_id, owner_principal_id, ciphertext, created_at, updated_at) `+
				`SELECT '`+id+`', org_id, project_id, environment_id, key_id, '`+string(owner)+`', ciphertext, created_at, updated_at `+
				`FROM personal_values WHERE owner_principal_id = '`+string(present)+`'`)
		}
		held := func(p domain.PrincipalID) int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM personal_values WHERE owner_principal_id = '`+string(p)+`'`)
		}

		for _, c := range []struct {
			id       domain.PrincipalID
			username string
		}{{present, "pv-reference"}, {departed, ""}} {
			execRaw(t, db, `UPDATE accounts SET username = '`+string(c.id)+`' WHERE principal_id = '`+string(other)+`'`)

			report, err := e.pv.OffboardingReport(ctx, admin, scopeProject(orgA, prjA1), string(c.id))
			if err != nil {
				t.Fatalf("report for %s: %v", c.id, err)
			}
			if report.Principal != c.id || report.Username != c.username {
				t.Fatalf("report for %s is about %s (%q)", c.id, report.Principal, report.Username)
			}
			if err := e.pv.DeleteMember(ctx, admin, envScope(envA1), ceremonySecretA, string(c.id)); err != nil {
				t.Fatalf("delete for %s: %v", c.id, err)
			}
			if held(c.id) != 0 || held(other) != 1 {
				t.Fatalf("after delete for %s: they hold %d, the other account holds %d", c.id, held(c.id), held(other))
			}
		}

		// An account with such a username is still reachable by its own id, and
		// one with a generated `scim_` username by that username.
		const generated = "scim_01900000-0000-7000-8000-000000000001"
		for _, ask := range []string{string(other), generated} {
			if ask == generated {
				execRaw(t, db, `UPDATE accounts SET username = '`+generated+`' WHERE principal_id = '`+string(other)+`'`)
			}
			report, err := e.pv.OffboardingReport(ctx, admin, scopeProject(orgA, prjA1), ask)
			if err != nil || report.Principal != other {
				t.Fatalf("report for %s = %s, %v", ask, report.Principal, err)
			}
		}
		if err := e.pv.DeleteMember(ctx, admin, envScope(envA1), ceremonySecretA, generated); err != nil || held(other) != 0 {
			t.Fatalf("delete by generated username: %v, still holds %d", err, held(other))
		}
	})
}
