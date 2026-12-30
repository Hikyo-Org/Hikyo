package isolation

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Deactivation ends this org's developer credentials even while a manual grant
// keeps them authorised, for good, and leaves another org's alone (#1831).
func TestSCIMDeactivationRevokesOrgDeveloperCredentials(t *testing.T) {
	forEngines(t, runSCIMDeactivationRevokesOrgDeveloperCredentials)
}

func runSCIMDeactivationRevokesOrgDeveloperCredentials(t *testing.T, db *store.DB) {
	ctx := t.Context()
	s := scimSvc(db)
	binding, credential := newSCIMBinding(t, db, "deprovision-devc")
	wire := service.SCIMCredentialActor(credential, binding)
	desired := service.DesiredUser{
		Active: true, UserName: "dev@example.test",
		ExternalID: "dev-subject", SubjectRaw: "dev-subject",
		Attributes: map[string]any{"displayName": "Dev Person"},
	}
	user, err := s.CreateUser(ctx, wire, orgA, binding, desired)
	if err != nil {
		t.Fatal(err)
	}
	account := accountOf(t, db, user.ID)
	if got := queryString(t, db, `SELECT display_name FROM accounts WHERE id = '`+account+`'`); got != "Dev Person" {
		t.Fatalf("account display name = %q, want the IdP's displayName", got)
	}
	principal := string(principalOf(t, db, account))
	execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES `+
		`('g_devc_a', '`+principal+`', 'read', 'org_a', 'prj_a1', NULL, `+ts+`), `+
		`('g_devc_b', '`+principal+`', 'read', 'org_b', 'prj_b1', NULL, `+ts+`)`)
	seedOrigins(t, db)
	insertDeveloperCredential(t, db, "devc_dep_a", "devp_dep_a", principal, "org_a", "prj_a1", "env_a1", "2099-01-01T00:00:00.000000Z")
	insertDeveloperCredential(t, db, "devc_dep_b", "devp_dep_b", principal, "org_b", "prj_b1", "env_b1", "2099-01-01T00:00:00.000000Z")
	assertRevoked := func(phase, id string, want int64) {
		t.Helper()
		got := queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id = '`+id+`' AND revoked_at IS NOT NULL`)
		if got != want {
			t.Fatalf("%s: %s revoked = %d, want %d", phase, id, got, want)
		}
	}
	for _, active := range []bool{false, true} {
		desired.Active = active
		if _, err := s.ReplaceUser(ctx, wire, orgA, binding, user.ID, desired); err != nil {
			t.Fatal(err)
		}
		phase := map[bool]string{false: "deactivate", true: "reactivate"}[active]
		assertRevoked(phase, "devc_dep_a", 1)
		assertRevoked(phase, "devc_dep_b", 0)
	}
}
