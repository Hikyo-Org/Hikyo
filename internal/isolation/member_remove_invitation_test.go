package isolation

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Removing a member withdraws the invitations that person could still accept, and
// shows nobody which account an address belongs to.
func TestRemoveMemberWithdrawsPendingInvitations(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		rig := newEmailInvitationRig(t, db, true)
		admin := service.LocalPrincipal(orgAdmin)
		leaver := rig.account("usr_inv_leaver", "leaver@example.test")
		asker := rig.account("usr_inv_asker", "asker@example.test")
		stranger := rig.account("usr_inv_stranger", "stranger@example.test")
		// Two members whose account is out of use when they are removed, for a time.
		contained := rig.account("usr_inv_contained", "contained@example.test")
		restricted := rig.account("usr_inv_restricted", "restricted@example.test")
		for _, p := range []domain.PrincipalID{leaver, contained, restricted} {
			if _, err := grantSvc(db).Create(t.Context(), admin, service.GrantSpec{Target: p, Capability: domain.CapPin, Scope: prjScope()}); err != nil {
				t.Fatal(err)
			}
		}
		// The asker is here only through an open access request.
		execRaw(t, db, `INSERT INTO access_requests (id, org_id, project_id, environment_id, policy_id, policy_version, requester_principal_id, capabilities, duration_seconds, reason, state, created_at, review_expires_at) VALUES ('ar_inv_asker', 'org_a', 'prj_a1', 'env_a1', 'pol_a', 1, '`+string(asker)+`', '["reveal"]', 3600, 'org a', 'open', `+ts+`, `+ts+`)`)
		tokens := map[domain.PrincipalID]string{}
		for i, p := range []domain.PrincipalID{leaver, asker, contained, restricted, stranger} {
			if _, err := rig.send(orgAdmin, strings.TrimPrefix(string(p), "usr_inv_")+"@example.test"); err != nil {
				t.Fatal(err)
			}
			tokens[p] = rig.token(i)
		}
		execRaw(t, db, `UPDATE principals SET containment_state = 'contained' WHERE id = '`+string(contained)+`'`)
		restrictPrincipal(t, db, restricted)
		// The same person is invited to org B too.
		execRaw(t, db, `INSERT INTO org_email_invitations (id, org_id, email, template, inviter_principal_id, account_id, token_verifier, credential_epoch, created_at, expires_at) `+
			`VALUES ('inv_leaver_b', 'org_b', 'leaver@example.test', 'viewer', '`+string(orgAdmin)+`', 'acc_usr_inv_leaver', `+blobLiteral(db, 1)+`, 0, `+ts+`, '2099-01-01T00:00:00.000000Z')`)
		listed := func() string {
			t.Helper()
			rows, err := rig.svc.List(t.Context(), admin, orgA)
			if err != nil || len(rows) != 5 {
				t.Fatalf("listed %d invitations, %v; want 5", len(rows), err)
			}
			return fmt.Sprint(rows)
		}
		before := listed()

		for _, p := range []domain.PrincipalID{leaver, asker, contained, restricted} {
			events := rig.tenantEvents() + queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events`)
			if _, err := grantSvc(db).RemoveMember(t.Context(), admin, orgA, p); err != nil {
				t.Fatalf("removing %s: %v", p, err)
			}
			// One event, for the grant or the request it ended.
			if got := rig.tenantEvents() + queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events`) - events; got != 1 {
				t.Errorf("removing %s wrote %d events, want 1", p, got)
			}
			execRaw(t, db, `UPDATE principals SET containment_state = 'none', privacy_state = 'active' WHERE id = '`+string(p)+`'`)
			_, err := rig.svc.Accept(t.Context(), service.LocalPrincipal(p), tokens[p])
			wantNotFound(t, "accepting after the removal of "+string(p), err)
			if n := rig.grantsOf(p); n != 0 {
				t.Errorf("%s holds %d grants after the removal", p, n)
			}
		}
		if after := listed(); after != before {
			t.Errorf("the list of invitations changed:\n%s\n%s", before, after)
		}

		// Somebody who is only invited is no member, and the refused removal reads the same
		// as for somebody who does not exist and changes nothing.
		_, invited := grantSvc(db).RemoveMember(t.Context(), admin, orgA, stranger)
		_, absent := grantSvc(db).RemoveMember(t.Context(), admin, orgA, "usr_inv_absent")
		if !errors.Is(invited, service.ErrNoSuchMember) || fmt.Sprintf("%#v", invited) != fmt.Sprintf("%#v", absent) {
			t.Fatalf("removing somebody who is only invited = %v, somebody unknown = %v; want the same ErrNoSuchMember", invited, absent)
		}
		if _, err := rig.svc.Accept(t.Context(), service.LocalPrincipal(stranger), tokens[stranger]); err != nil {
			t.Fatalf("another person's invitation: %v", err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM org_email_invitations WHERE id = 'inv_leaver_b' AND account_id = 'acc_usr_inv_leaver'`); n != 1 {
			t.Error("the invitation to another org was withdrawn too")
		}

		// Two members who differ only in an invitation: the answer and the events agree.
		var answers, events []string
		for _, id := range []string{"usr_inv_with", "usr_inv_without"} {
			p := rig.account(id, id+"@example.test")
			if _, err := grantSvc(db).Create(t.Context(), admin, service.GrantSpec{Target: p, Capability: domain.CapPin, Scope: prjScope()}); err != nil {
				t.Fatal(err)
			}
			if _, err := (&service.Rules{DB: db}).Create(t.Context(), admin, service.RuleSpec{Target: p, Capability: domain.CapRead, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll}}); err != nil {
				t.Fatal(err)
			}
			execRaw(t, db, `INSERT INTO access_requests (id, org_id, project_id, environment_id, policy_id, policy_version, requester_principal_id, capabilities, duration_seconds, reason, state, created_at, review_expires_at) VALUES ('ar_`+id+`', 'org_a', 'prj_a1', 'env_a1', 'pol_a', 1, '`+id+`', '["reveal"]', 3600, 'org a', 'open', `+ts+`, `+ts+`)`)
			if id == "usr_inv_with" {
				inviteMember(t, db, p)
			}
			last := queryInt(t, db, `SELECT MAX(seq) FROM audit_tenant_events`)
			res, err := grantSvc(db).RemoveMember(t.Context(), admin, orgA, p)
			if err != nil {
				t.Fatal(err)
			}
			answers = append(answers, fmt.Sprintf("%+v", res))
			events = append(events, strings.ReplaceAll(queryStrings(t, db, fmt.Sprintf(`SELECT type || ' ' || schema_version || ' ' || actor_class || ' ' || scope_class || ' ' || COALESCE(object_type, '') || ' ' || outcome || ' ' || origin || ' ' || payload || ' ' FROM audit_tenant_events WHERE seq > %d ORDER BY seq`, last)), id, "usr"))
		}
		if answers[0] != answers[1] || events[0] != events[1] || events[0] == "" {
			t.Errorf("a removal shows the invitation:\n%s %s\n%s %s", answers[0], events[0], answers[1], events[1])
		}

		// A new invitation after the removal works.
		if _, err := rig.send(orgAdmin, "leaver@example.test"); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.svc.Accept(t.Context(), service.LocalPrincipal(leaver), rig.token(len(tokens))); err != nil {
			t.Fatalf("accepting a new invitation: %v", err)
		}
		if rig.grantsOf(leaver) == 0 {
			t.Fatal("the new invitation gave no access")
		}
	})
}
