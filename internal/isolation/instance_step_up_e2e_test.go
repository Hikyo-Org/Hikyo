package isolation

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
	"github.com/Hikyo-Org/hikyo/internal/webauthntest"
)

// setInstanceStepUp writes the posture directly, for fixtures: the host verb
// audits and refuses `required` without an enrolled administrator.
func setInstanceStepUp(t *testing.T, db *store.DB, required bool) {
	t.Helper()
	err := tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		return az.SetInstanceStepUp(ctx, authz.InstanceStepUp{Required: required, Since: time.Now().UTC()})
	})
	if err != nil {
		t.Fatalf("setting the instance step-up posture: %v", err)
	}
}

func createOrg(ctx context.Context, db *store.DB, token, name string) error {
	_, err := (&service.Orgs{DB: db}).Create(ctx, service.Bearer(token), name, true, []byte(`{}`))
	return err
}

func withheldFor(t *testing.T, auth *service.Auth, ctx context.Context, token string) string {
	t.Helper()
	identity, err := auth.Identity(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	return identity.InstanceAuthorityWithheld
}

func stepUpDenials(t *testing.T, db *store.DB, reason string) int64 {
	t.Helper()
	return queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type = 'grant.denied' AND payload LIKE '%\""+reason+"\"%'")
}

func publicChannelEvents(t *testing.T, db *store.DB) int64 {
	t.Helper()
	return queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type = 'auth.admin_public_channel'")
}

// A new install enforces from its first administrator: classical passkeys never
// satisfy the step-up, an ML-DSA passkey and an authenticator code do, and the
// public channel is audited or refused.
func TestInstanceStepUpNewInstall(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		auth := webauthnAuthService(t, db)
		base := time.Now().UTC()
		clk := base
		auth.Now = func() time.Time { return clk }
		const password = "correct horse battery staple dec24"
		boot, err := auth.BootstrapAdmin(ctx, "factor-admin", "Admin", "terminal")
		if err != nil {
			t.Fatal(err)
		}
		if err := auth.EstablishCredential(ctx, boot.Authority, password); err != nil {
			t.Fatal(err)
		}
		login, err := auth.LocalLogin(ctx, "factor-admin", password, service.ArtifactCLI)
		if err != nil {
			t.Fatal(err)
		}
		if got := withheldFor(t, auth, ctx, login.SessionToken); got != authz.WithheldStepUp {
			t.Fatalf("a new install's password session: withheld %q", got)
		}

		classical := webauthntest.New(waRPID, waOrigin)
		token := enrolPasskey(t, auth, ctx, login.SessionToken, password, classical)
		passkeyOnly, err := discoverableLogin(t, auth, ctx, classical)
		if err != nil {
			t.Fatal(err)
		}
		if err := createOrg(ctx, db, passkeyOnly.SessionToken, "es256"); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("an ES256 passkey alone used instance authority: %v", err)
		}
		if stepUpDenials(t, db, authz.WithheldStepUp) == 0 {
			t.Fatal("the refusal was not audited")
		}
		stepped := stepUpPasskey(t, auth, ctx, token, classical)
		if err := createOrg(ctx, db, stepped, "es256-step-up"); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("password plus an ES256 passkey used instance authority: %v", err)
		}

		pq := webauthntest.NewMLDSA(waRPID, waOrigin)
		enrolPasskey(t, auth, ctx, stepped, password, pq)
		pqLogin, err := discoverableLogin(t, auth, ctx, pq)
		if err != nil {
			t.Fatal(err)
		}
		if err := createOrg(ctx, db, pqLogin.SessionToken, "mldsa"); err != nil {
			t.Fatalf("an ML-DSA passkey was refused: %v", err)
		}
		// Exception E-23: a public channel is allowed and audited, unless the
		// operator refuses it.
		public := localsocket.WithPublic(ctx, false)
		overPublic, err := discoverableLogin(t, auth, public, pq)
		if err != nil {
			t.Fatal(err)
		}
		if err := createOrg(public, db, overPublic.SessionToken, "public"); err != nil {
			t.Fatalf("an allowed public channel was refused: %v", err)
		}
		if got := publicChannelEvents(t, db); got != 1 {
			t.Fatalf("E-23 audit events = %d, want 1", got)
		}
		refused := localsocket.WithPublic(ctx, true)
		pqLogin, err = discoverableLogin(t, auth, refused, pq)
		if err != nil {
			t.Fatal(err)
		}
		if err := createOrg(refused, db, pqLogin.SessionToken, "refused"); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("a refused public channel used instance authority: %v", err)
		}
		if got := withheldFor(t, auth, refused, pqLogin.SessionToken); got != authz.WithheldChannel {
			t.Fatalf("refused public channel: withheld %q", got)
		}
		if stepUpDenials(t, db, authz.WithheldChannel) == 0 {
			t.Fatal("the channel refusal was not audited")
		}
	})
}

// A federated session with a provider MFA claim is refused instance authority
// until it presents an authenticator code. The same walk is the existing
// install's path: compat, no `required` without an enrolled administrator,
// downgrade and back.
func TestInstanceStepUpFederatedSession(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		administrator := oidcAdmin(t, db)
		auth, admin, password := administrator.auth, administrator.boot.PrincipalID, administrator.password
		_, idp := configureProvider(t, auth, ctx, admin, "strict", service.ProviderInput{
			DisplayName: "Strict", ClientID: "c", ClientSecret: "s", Scopes: "openid",
			AssurancePolicy: strptr(`{"amr_sets":[["mfa"]]}`), Enabled: true,
		})
		linkOn(t, auth, ctx, "strict", "fed-admin", password)
		if _, err := auth.SetInstanceStepUp(ctx, true); !errors.Is(err, service.ErrNoSteppedUpAdmin) {
			t.Fatalf("required without any enrolled administrator: %v", err)
		}

		base := time.Now().UTC()
		clk := base
		auth.Now = func() time.Time { return clk }
		local, err := auth.LocalLogin(ctx, "oidc-admin", password, service.ArtifactCLI)
		if err != nil {
			t.Fatal(err)
		}
		uri, err := auth.EnrolTOTPStart(ctx, local.SessionToken, password)
		if err != nil {
			t.Fatal(err)
		}
		clk = base.Add(30 * time.Second)
		if _, err := auth.EnrolTOTPConfirm(ctx, local.SessionToken, totpCode(t, uri, clk)); err != nil {
			t.Fatal(err)
		}
		clk = base
		idp.AuthTime = time.Now()
		idp.AMR = []string{"mfa", "otp"}
		compatLogin := oidcLogin(t, auth, ctx, "strict", "fed-admin")
		if err := createOrg(ctx, db, compatLogin.SessionToken, "compat"); err != nil {
			t.Fatalf("compat changed behaviour: %v", err)
		}
		// Creating an organization grants its creator, which ends that session.
		federated := oidcLogin(t, auth, ctx, "strict", "fed-admin")

		if changed, err := auth.SetInstanceStepUp(ctx, true); err != nil || !changed {
			t.Fatalf("requiring the step-up: changed=%v err=%v", changed, err)
		}
		if err := createOrg(ctx, db, federated.SessionToken, "federated"); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("a federated session used instance authority: %v", err)
		}
		clk = base.Add(60 * time.Second)
		stepped, err := auth.StepUpTOTP(ctx, federated.SessionToken, totpCode(t, uri, clk))
		if err != nil {
			t.Fatal(err)
		}
		if err := createOrg(ctx, db, stepped.SessionToken, "stepped"); err != nil {
			t.Fatalf("the stepped-up session was refused: %v", err)
		}
		if changed, err := auth.SetInstanceStepUp(ctx, false); err != nil || !changed {
			t.Fatalf("downgrading: changed=%v err=%v", changed, err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type = 'recovery.instance_step_up_changed'"); n != 2 {
			t.Fatalf("posture changes audited %d times, want 2", n)
		}
	})
}

// A federated-only administrator cannot mint the very factor the step-up trusts.
func TestInstanceStepUpRefusesFederatedFactorCreation(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		h, claimed, establish := socialCredentialFixture(t, db, "oidc")
		identity, err := h.auth.Identity(ctx, claimed.SessionToken)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (&service.Grants{DB: db}).BreakGlassGrant(ctx, service.GrantSpec{
			Target: identity.Principal, Capability: domain.CapInstanceConfig,
		}); err != nil {
			t.Fatal(err)
		}
		setInstanceStepUp(t, db, true)
		session := oidcLogin(t, h.auth, ctx, "social", "credential-611")
		verified, err := establish(session.SessionToken)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.auth.EnrolTOTPStart(ctx, verified.SessionToken, ""); !errors.Is(err, service.ErrInstanceAdminEstablish) {
			t.Fatalf("a federated session enrolled an authenticator: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type = 'auth.credential_authority_refused' AND payload LIKE '%instance-step-up%'"); n == 0 {
			t.Fatal("the refusal was not audited")
		}
		setInstanceStepUp(t, db, false)
		if _, err := h.auth.EnrolTOTPStart(ctx, verified.SessionToken, ""); err != nil {
			t.Fatalf("compat changed the establish path: %v", err)
		}
	})
}
