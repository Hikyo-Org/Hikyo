package isolation

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

func TestMemberInvite(t *testing.T) {
	forEngines(t, runMemberInvite)
}

// runMemberInvite (#568, human-auth ADR § Identity linking): a manage-members
// holder invites a human at organisation or instance scope; the account, the
// optional template grants and the credential-establishment authority commit
// in ONE transaction; the invitee establishes a password with the authority
// and signs in like anyone else; a taken username is a conflict that leaves
// nothing behind; and both trails carry the fact — member.invited on the
// scope's trail, the mint on the instance trail with issuer `invitation`.
func runMemberInvite(t *testing.T, db *store.DB) {
	factorAdmin := bootstrapFactorAdmin(t, db)
	auth, password := factorAdmin.auth, factorAdmin.password
	base := time.Now().UTC()
	clk := base
	auth.Now = func() time.Time { return clk }
	grants := &service.Grants{DB: db, Auth: auth, Now: func() time.Time { return clk }}
	ctx := t.Context()

	// The bootstrap administrator holds `operator` (manage-members at instance
	// scope), which covers org_a by inheritance. Step up: membership writes
	// are administrative.
	admin := service.Bearer(enrolTOTPAndStepUp(t, auth, ctx, base, &clk, password))

	// Organisation invite with a template: account + grants + authority.
	inv, err := grants.InviteMember(ctx, admin, service.InviteSpec{
		Scope: domain.Scope{Org: "org_a"}, DisplayName: "  Dana  ",
		Template: domain.TemplateEditor, Delivery: "response",
	})
	if err != nil {
		t.Fatalf("invite into org_a: %v", err)
	}
	if inv.GrantsCreated != 2 {
		t.Errorf("editor at org expands to read+edit; grants_created = %d", inv.GrantsCreated)
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM accounts WHERE username = '"+inv.Username+"' AND display_name = 'Dana'"); n != 1 {
		t.Errorf("generated username / trimmed display name not stored: %d rows", n)
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM grants WHERE principal_id = '"+string(inv.PrincipalID)+"' AND org_id = 'org_a'"); n != 2 {
		t.Errorf("org grants for the invitee = %d, want 2", n)
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'member.invited' AND org_id = 'org_a' AND payload LIKE '%\"template\":\"editor\"%'"); n != 1 {
		t.Errorf("member.invited on the org trail = %d, want 1", n)
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type = 'auth.credential_authority_minted' AND payload LIKE '%\"issued_by\":\"invitation\"%'"); n != 1 {
		t.Errorf("invitation mint on the instance trail = %d, want 1", n)
	}
	// The authority is session-less and establishes only a password; the
	// invitee then logs in with it — and cannot reuse the authority.
	const danaPassword = "dana's first password, long enough"
	if err := auth.EstablishCredential(ctx, inv.Authority, danaPassword); err != nil {
		t.Fatalf("establish with the invitation authority: %v", err)
	}
	if _, err := auth.LocalLogin(ctx, inv.Username, danaPassword, service.ArtifactCLI); err != nil {
		t.Fatalf("the invitee cannot log in with the established credential: %v", err)
	}
	if err := auth.EstablishCredential(ctx, inv.Authority, "a second password, long enough"); err == nil {
		t.Error("a consumed invitation authority was accepted again")
	}

	// The handle is generated, so an invitation answers the same whether a name
	// is in use in another organisation or nowhere: a chosen username is
	// refused before the store is read, and a repeated name just invites.
	accountsBefore := queryInt(t, db, "SELECT COUNT(*) FROM accounts")
	for _, chosen := range []string{inv.Username, "nobody-has-this"} {
		if _, err = grants.InviteMember(ctx, admin, service.InviteSpec{
			Scope: domain.Scope{Org: "org_a"}, Username: chosen, Delivery: "response",
		}); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("chosen username %q: %v, want domain.ErrInvalid", chosen, err)
		}
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM accounts"); n != accountsBefore {
		t.Errorf("a refused invitation created an account")
	}
	again, err := grants.InviteMember(ctx, admin, service.InviteSpec{
		Scope: domain.Scope{Org: "org_b"}, DisplayName: "Dana", Delivery: "response",
	})
	if err != nil {
		t.Fatalf("same display name in another organisation: %v", err)
	}
	if again.Username == inv.Username || !strings.HasPrefix(again.Username, "local-") {
		t.Errorf("generated usernames = %q then %q", inv.Username, again.Username)
	}

	// Instance invite without a template: a grantless account that can sign
	// in and see nothing, recorded on the instance trail.
	sam, err := grants.InviteMember(ctx, admin, service.InviteSpec{DisplayName: "sam", Delivery: "response"})
	if err != nil {
		t.Fatalf("invite at instance scope: %v", err)
	}
	if sam.GrantsCreated != 0 {
		t.Errorf("no template → no grants; got %d", sam.GrantsCreated)
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM grants WHERE principal_id = '"+string(sam.PrincipalID)+"'"); n != 0 {
		t.Errorf("grantless invite wrote %d grant rows", n)
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type = 'member.invited'"); n != 1 {
		t.Errorf("member.invited on the instance trail = %d, want 1", n)
	}

	for _, name := range []string{strings.Repeat("n", 257), "two\nlines"} {
		if _, err := grants.InviteMember(ctx, admin, service.InviteSpec{DisplayName: name, Delivery: "response"}); !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("display name %q: %v, want domain.ErrInvalid", name, err)
		}
	}

	// Malformed addresses are invalid, never widened or narrowed.
	if _, err := grants.InviteMember(ctx, admin, service.InviteSpec{
		Scope: domain.Scope{Org: "org_a", Project: "prj_a"}, DisplayName: "x", Delivery: "response",
	}); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("project-scoped invite: %v, want domain.ErrInvalid", err)
	}
	// The invitee holds no manage-members anywhere: inviting is refused
	// uniformly, and nothing is written.
	danaLogin, err := auth.LocalLogin(ctx, inv.Username, danaPassword, service.ArtifactCLI)
	if err != nil {
		t.Fatal(err)
	}
	before := queryInt(t, db, "SELECT COUNT(*) FROM accounts")
	if _, err := grants.InviteMember(ctx, service.Bearer(danaLogin.SessionToken), service.InviteSpec{
		Scope: domain.Scope{Org: "org_a"}, DisplayName: "eve", Delivery: "response",
	}); err == nil {
		t.Error("an editor invited a member")
	} else if !errors.Is(err, domain.ErrUnauthorized) && !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("editor invite refusal: %v, want a uniform ErrUnauthorized/ErrNotFound", err)
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM accounts"); n != before {
		t.Errorf("a refused invitation created an account")
	}
}
