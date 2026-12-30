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

// A provider that pushes an existing member as already disabled deactivates
// them: no later `active:false` is a transition that would.
func TestSCIMInactiveAttachRevokesOrgDeveloperCredentials(t *testing.T) {
	forEngines(t, runSCIMInactiveAttachRevokesOrgDeveloperCredentials)
}

func runSCIMInactiveAttachRevokesOrgDeveloperCredentials(t *testing.T, db *store.DB) {
	ctx := t.Context()
	s := scimSvc(db)
	binding, credential := newSCIMBinding(t, db, "inactive-attach")
	wire := service.SCIMCredentialActor(credential, binding)
	desired := service.DesiredUser{
		Active: true, UserName: "member@example.test",
		ExternalID: "member-subject", SubjectRaw: "member-subject",
	}
	first, err := s.CreateUser(ctx, wire, orgA, binding, desired)
	if err != nil {
		t.Fatal(err)
	}
	principal := string(principalOf(t, db, accountOf(t, db, first.ID)))
	if err := s.DeleteUser(ctx, wire, orgA, binding, first.ID); err != nil {
		t.Fatal(err)
	}
	execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES `+
		`('g_inactive', '`+principal+`', 'read', 'org_a', 'prj_a1', NULL, `+ts+`)`)
	seedOrigins(t, db)
	insertDeveloperCredential(t, db, "devc_inactive", "devp_inactive", principal, "org_a", "prj_a1", "env_a1", "2099-01-01T00:00:00.000000Z")
	desired.Active = false
	again, err := s.CreateUser(ctx, wire, orgA, binding, desired)
	if err != nil {
		t.Fatal(err)
	}
	if got := queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id = 'devc_inactive' AND revoked_at IS NOT NULL`); got != 1 {
		t.Fatalf("inactive attach left the developer credential live")
	}
	if got := queryInt(t, db, `SELECT COUNT(*) FROM scim_attention WHERE subject_ref = '`+again.ID+`'`); got != 1 {
		t.Fatalf("manual-grants attention rows = %d, want 1", got)
	}
}
