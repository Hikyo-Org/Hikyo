package isolation

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
	"github.com/Hikyo-Org/hikyo/internal/webauthntest"
)

// setInstanceStepUp writes the posture directly, for fixtures: the host verb
// audits and refuses `required` without an enrolled administrator.
func setInstanceStepUp(t *testing.T, db *store.DB, required bool) {
	t.Helper()
	err := tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		return az.SetInstanceStepUp(ctx, authz.InstanceStepUp{Required: required})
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
		ctx := localsocket.Mark(t.Context())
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
		// One at the step-up, one at the first use of the authority.
		if got := publicChannelEvents(t, db); got != 2 {
			t.Fatalf("E-23 audit events = %d, want 2", got)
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
		if err := h.auth.ConfigureWebAuthnRP(); err != nil {
			t.Fatal(err)
		}
		if _, err := h.auth.EnrolPasskeyStart(ctx, verified.SessionToken, "", ""); !errors.Is(err, service.ErrInstanceAdminEstablish) {
			t.Fatalf("a federated session started a passkey enrolment: %v", err)
		}
		setInstanceStepUp(t, db, false)
		if _, err := h.auth.EnrolTOTPStart(ctx, verified.SessionToken, ""); err != nil {
			t.Fatalf("compat changed the establish path: %v", err)
		}
	})
}

// mldsaAdmin bootstraps a new, enforcing install whose first administrator
// holds an ML-DSA passkey, and returns that account's reissued CLI session.
func mldsaAdmin(t *testing.T, db *store.DB, ctx context.Context) (*service.Auth, *webauthntest.Device, string) {
	t.Helper()
	auth := webauthnAuthService(t, db)
	const password = "correct horse battery staple window"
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
	pq := webauthntest.NewMLDSA(waRPID, waOrigin)
	return auth, pq, enrolPasskey(t, auth, ctx, login.SessionToken, password, pq)
}

// A step-up lasts InstanceStepUpWindow, is not inherited by a derived session,
// and the refused public channel stays refused in compat.
func TestInstanceStepUpWindowAndDerivedSessions(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := localsocket.Mark(t.Context())
		auth, pq, _ := mldsaAdmin(t, db, ctx)
		browser, err := discoverableLogin(t, auth, ctx, pq)
		if err != nil {
			t.Fatal(err)
		}
		cli := cliLoginFromBrowser(t, auth, browser)
		if slices.Contains(cli.Assurance.Factors, authz.FactorWebAuthnMLDSA) {
			t.Fatalf("a CLI login inherited the ML-DSA factor: %v", cli.Assurance.Factors)
		}
		if got := withheldFor(t, auth, ctx, cli.SessionToken); got != authz.WithheldStepUp {
			t.Fatalf("a derived CLI session: withheld %q", got)
		}
		if err := createOrg(ctx, db, cli.SessionToken, "derived"); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("a derived CLI session used instance authority: %v", err)
		}

		age := func(d time.Duration) {
			t.Helper()
			if err := tx.Write(ctx, db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
				return az.StampSessionStepUp(ctx, browser.SessionID, time.Now().UTC().Add(-d))
			}); err != nil {
				t.Fatal(err)
			}
		}
		age(authz.InstanceStepUpWindow - time.Minute)
		if got := withheldFor(t, auth, ctx, browser.SessionToken); got != "" {
			t.Fatalf("inside the window: withheld %q", got)
		}
		age(authz.InstanceStepUpWindow + time.Minute)
		if got := withheldFor(t, auth, ctx, browser.SessionToken); got != authz.WithheldStepUp {
			t.Fatalf("after the window: withheld %q", got)
		}
		if err := createOrg(ctx, db, browser.SessionToken, "expired"); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("an expired step-up used instance authority: %v", err)
		}

		setInstanceStepUp(t, db, false)
		refused := localsocket.WithPublic(ctx, true)
		if got := withheldFor(t, auth, refused, browser.SessionToken); got != authz.WithheldChannel {
			t.Fatalf("refused public channel in compat: withheld %q", got)
		}
		if err := createOrg(refused, db, browser.SessionToken, "compat-refused"); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("a refused public channel used instance authority in compat: %v", err)
		}
		if err := createOrg(ctx, db, browser.SessionToken, "compat-host"); err != nil {
			t.Fatalf("host access in compat was refused: %v", err)
		}
	})
}

// A TOTP holder's derived sessions carry the `totp` factor across and still get
// no instance authority: the step-up time, not the factor, grants it.
func TestInstanceStepUpTOTPDerivedSessions(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := localsocket.Mark(t.Context())
		auth := webauthnAuthService(t, db)
		base := time.Now().UTC()
		clk := base
		auth.Now = func() time.Time { return clk }
		const password = "correct horse battery staple derived"
		boot, err := auth.BootstrapAdmin(ctx, "factor-admin", "Admin", "terminal")
		if err != nil {
			t.Fatal(err)
		}
		if err := auth.EstablishCredential(ctx, boot.Authority, password); err != nil {
			t.Fatal(err)
		}
		login, err := auth.LocalLogin(ctx, "factor-admin", password, service.ArtifactBrowser)
		if err != nil {
			t.Fatal(err)
		}
		uri, err := auth.EnrolTOTPStart(ctx, login.SessionToken, password)
		if err != nil {
			t.Fatal(err)
		}
		clk = base.Add(30 * time.Second)
		confirmed, err := auth.EnrolTOTPConfirm(ctx, login.SessionToken, totpCode(t, uri, clk))
		if err != nil {
			t.Fatal(err)
		}
		clk = base.Add(60 * time.Second)
		browser, err := auth.StepUpTOTP(ctx, confirmed.SessionToken, totpCode(t, uri, clk))
		if err != nil {
			t.Fatal(err)
		}
		if got := withheldFor(t, auth, ctx, browser.SessionToken); got != "" {
			t.Fatalf("the stepped-up browser session: withheld %q", got)
		}

		cli := cliLoginFromBrowser(t, auth, browser)
		if !slices.Contains(cli.Assurance.Factors, authz.FactorTOTP) {
			t.Fatalf("the CLI session lost the totp factor: %v", cli.Assurance.Factors)
		}
		if got := withheldFor(t, auth, ctx, cli.SessionToken); got != authz.WithheldStepUp {
			t.Fatalf("a derived CLI session: withheld %q", got)
		}
		if err := createOrg(ctx, db, cli.SessionToken, "derived-cli"); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("a derived CLI session used instance authority: %v", err)
		}

		ws := stepUpWorkspace(t, db)
		if _, err := ws.AddOrigin(ctx, service.LocalPrincipal(root), stepUpOrigin); err != nil {
			t.Fatal(err)
		}
		workspace := establishWorkspace(t, ws, browser.SessionToken)
		if got := sessionFactors(t, db, workspace.SessionID); !strings.Contains(got, authz.FactorTOTP) {
			t.Fatalf("the workspace session lost the totp factor: %s", got)
		}
		denied := stepUpDenials(t, db, authz.WithheldStepUp)
		if err := createOrg(browserCtx(ctx, stepUpOrigin), db, workspace.Value, "derived-workspace"); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("a workspace session used instance authority: %v", err)
		}
		if got := stepUpDenials(t, db, authz.WithheldStepUp); got != denied+1 {
			t.Fatalf("workspace step-up refusals = %d, want %d", got, denied+1)
		}
		// The control: the approving session still holds it.
		if err := createOrg(ctx, db, browser.SessionToken, "approver"); err != nil {
			t.Fatalf("the approving session was refused: %v", err)
		}
	})
}

// A use refused after the channel check records no E-23 event and starts no
// suppression: the next use that passes is the one recorded.
func TestInstanceStepUpRefusedUseIsNotRecorded(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		setInstanceStepUp(t, db, true)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_e23_def', '`+string(nobody)+`', 'definitions-edit', NULL, NULL, NULL, `+ts+`)`)
		ctx := localsocket.WithPublic(t.Context(), false)
		caller := authz.Identity{Principal: nobody, Class: domain.ClassHuman, SessionID: fmt.Sprintf("ses_%s_%d", t.Name(), time.Now().UnixNano()), SteppedUp: true}
		scope := domain.Scope{Org: orgA, Project: prjA1, Env: envProd}
		use := func(target authz.KeyTarget) error {
			return tx.Write(ctx, db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
				_, err := az.AuthorizeKey(ctx, caller, authz.OpKeySchemaPublishEmpty, scope, target)
				return err
			})
		}
		// Schema-only publication admits a future key only; an existing one is
		// refused after the grant and channel checks passed.
		if err := use(authz.KeyByID("key_a1")); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("an existing key: %v", err)
		}
		if got := publicChannelEvents(t, db); got != 0 {
			t.Fatalf("a refused use recorded %d E-23 events", got)
		}
		if err := use(authz.KeyToCreate("")); err != nil {
			t.Fatal(err)
		}
		if got := publicChannelEvents(t, db); got != 1 {
			t.Fatalf("E-23 events after the first passing use = %d, want 1", got)
		}
	})
}

// The protected self-config profile passes on instance-config even when the
// operation's own formula is met by a tenant grant: that use is E-23 too.
func TestInstanceStepUpProtectedProfileUseIsRecorded(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		setInstanceStepUp(t, db, true)
		execRaw(t, db, `INSERT INTO snapshots (id, org_id, project_id, environment_id, revision, schema_revision, published_by, published_at)
			VALUES ('snp_e23_self', '`+string(orgA)+`', '`+string(prjA1)+`', '`+string(envA1)+`', 1, 1, 'e23-admin', `+ts+`)`)
		execRaw(t, db, `INSERT INTO self_config_binding (id, owner_instance_id, adoption_key, adopted_by, org_id, project_id, environment_id, schema_version, generation, desired_revision, desired_snapshot_id, incarnation, created_at, updated_at)
			VALUES (1, 'e23-owner', 'e23-adoption', 'e23-admin', '`+string(orgA)+`', '`+string(prjA1)+`', '`+string(envA1)+`', 1, 1, 1, 'snp_e23_self', 'e23-incarnation', `+ts+`, `+ts+`)`)
		principal := seedMatrixPrincipal(t, db, "e23/protected", []domain.Grant{
			{Capability: domain.CapInstanceConfig},
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgA}},
		})
		caller := authz.Identity{Principal: principal, Class: domain.ClassHuman, SessionID: fmt.Sprintf("ses_%s_%d", t.Name(), time.Now().UnixNano()), SteppedUp: true,
			Assurance: authz.Assurance{Factors: []string{"password", authz.FactorTOTP}}}
		if err := tx.Write(localsocket.WithPublic(t.Context(), false), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
			_, err := az.Authorize(ctx, caller, authz.OpEnvRead, domain.Scope{Org: orgA, Project: prjA1, Env: envA1})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got := publicChannelEvents(t, db); got != 1 {
			t.Fatalf("E-23 events after a protected-profile read = %d, want 1", got)
		}
	})
}

// Clone detection ends every session of the principal, including one that only
// stepped up with the cloned passkey and was not minted by it.
func TestInstanceStepUpClonedPasskeyEndsSteppedUpSession(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := localsocket.Mark(t.Context())
		auth, pq, token := mldsaAdmin(t, db, ctx)
		stepped := stepUpPasskey(t, auth, ctx, token, pq)
		if got := withheldFor(t, auth, ctx, stepped); got != "" {
			t.Fatalf("stepped up: withheld %q", got)
		}
		pq.SetCounter(50)
		if _, err := discoverableLogin(t, auth, ctx, pq); err != nil {
			t.Fatal(err)
		}
		pq.SetCounter(3)
		if _, err := discoverableLogin(t, auth, ctx, pq); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("a sign-count regression was accepted: %v", err)
		}
		if _, err := auth.Identity(ctx, stepped); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("the stepped-up session survived clone detection: %v", err)
		}
	})
}

// E-23 through the public router: with `refuse`, neither a remote peer nor
// loopback TCP carries instance authority; the CLI socket does.
func TestInstanceStepUpRefusesPublicChannelOverHTTP(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := localsocket.Mark(t.Context())
		auth, pq, token := mldsaAdmin(t, db, ctx)
		token = stepUpPasskey(t, auth, ctx, token, pq)
		create := func(peer, name string, socket, loopbackIsHost bool) int {
			t.Helper()
			handler := server.NewPublic(&server.API{
				Auth: auth, Orgs: &service.Orgs{DB: db},
				RefusePublicAdmin: true, LoopbackIsHost: loopbackIsHost,
			}, nil, server.PublicOptions{})
			requestContext := t.Context()
			if socket {
				requestContext = localsocket.Mark(requestContext)
			}
			req := httptest.NewRequestWithContext(requestContext, http.MethodPost, "/api/v1/orgs", strings.NewReader(`{"name":"`+name+`"}`))
			req.RemoteAddr = peer
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec.Code
		}
		for _, peer := range []string{"192.0.2.10:4000", "127.0.0.1:4000"} {
			if got := create(peer, "refused", false, false); got != http.StatusForbidden {
				t.Fatalf("public channel from %s = %d, want 403", peer, got)
			}
		}
		if stepUpDenials(t, db, authz.WithheldChannel) == 0 {
			t.Fatal("the channel refusal was not audited")
		}
		if got := create("@", "socket", true, false); got != http.StatusCreated {
			t.Fatalf("CLI socket = %d, want 201", got)
		}
		// Creating an organization grants its creator, which ended that session.
		login, err := discoverableLogin(t, auth, ctx, pq)
		if err != nil {
			t.Fatal(err)
		}
		token = login.SessionToken
		if got := create("127.0.0.1:4000", "loopback-opt-in", false, true); got != http.StatusCreated {
			t.Fatalf("opted-in loopback = %d, want 201", got)
		}
	})
}

// `hikyo admin reset-credential --factors` is the way back for the sole
// administrator who lost every factor: it clears all three kinds, ends the
// account's password and sessions, and leaves the authority to set a new password.
func TestBreakGlassResetFactors(t *testing.T) {
	// Sequential: it hooks queries through a process-wide observer.
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		ctx := localsocket.Mark(t.Context())
		auth := webauthnAuthService(t, db)
		base := time.Now().UTC()
		clk := base
		auth.Now = func() time.Time { return clk }
		const password = "correct horse battery staple factors"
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
		uri, err := auth.EnrolTOTPStart(ctx, login.SessionToken, password)
		if err != nil {
			t.Fatal(err)
		}
		clk = base.Add(30 * time.Second)
		confirmed, err := auth.EnrolTOTPConfirm(ctx, login.SessionToken, totpCode(t, uri, clk))
		if err != nil {
			t.Fatal(err)
		}
		clk = base.Add(60 * time.Second)
		_, regenerated, err := auth.GenerateRecoveryCodes(ctx, confirmed.SessionToken, totpCode(t, uri, clk))
		if err != nil {
			t.Fatal(err)
		}
		clk = base.Add(90 * time.Second)
		token := enrolPasskeyWithCode(t, auth, ctx, regenerated.SessionToken, totpCode(t, uri, clk), webauthntest.NewMLDSA(waRPID, waOrigin))

		factorRows := func() int64 {
			t.Helper()
			var n int64
			for _, table := range []string{"totp_credentials", "webauthn_credentials", "recovery_codes"} {
				got := queryInt(t, db, "SELECT COUNT(*) FROM "+table)
				if got != 0 {
					n++
				}
			}
			return n
		}
		if got := factorRows(); got != 3 {
			t.Fatalf("fixture holds %d factor kinds, want 3", got)
		}
		reset, err := auth.BreakGlassResetFactors(ctx, string(boot.PrincipalID), "terminal")
		if err != nil {
			t.Fatal(err)
		}
		if got := factorRows(); got != 0 {
			t.Fatalf("%d factor kinds survived the reset", got)
		}
		if _, err := auth.Identity(ctx, token); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("a session survived the factor reset: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type = 'auth.credential_reset_issued' AND payload LIKE '%factors_cleared%'"); n != 1 {
			t.Fatalf("factor reset audited %d times, want 1", n)
		}
		for _, artifact := range []service.Artifact{service.ArtifactBrowser, service.ArtifactCLI} {
			if _, err := auth.LocalLogin(ctx, "factor-admin", password, artifact); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("old password after the factor reset (%v) = %v, want unauthenticated", artifact, err)
			}
		}
		if _, err := auth.EnrolPasskeyStart(ctx, token, password, ""); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("passkey enrolment with the old password = %v, want unauthenticated", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM password_credentials"); n != 0 {
			t.Fatalf("%d password rows survived the factor reset", n)
		}
		const replacement = "correct horse battery staple replaced"
		if err := auth.EstablishCredential(ctx, reset.Authority, replacement); err != nil {
			t.Fatal(err)
		}
		if _, err := auth.LocalLogin(ctx, "factor-admin", replacement, service.ArtifactCLI); err != nil {
			t.Fatal(err)
		}
		if _, err := auth.LocalLogin(ctx, "factor-admin", password, service.ArtifactCLI); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("old password after establishment = %v, want unauthenticated", err)
		}
		for query, want := range map[string]int64{
			"SELECT COUNT(*) FROM password_credentials":                             1,
			"SELECT COUNT(*) FROM credential_authorities WHERE consumed_at IS NULL": 0,
		} {
			if got := queryInt(t, db, query); got != want {
				t.Fatalf("%s = %d, want %d", query, got, want)
			}
		}
		// A plain reset leaves the password in place until the new one is set.
		if _, err := auth.BreakGlassResetCredential(ctx, string(boot.PrincipalID), "terminal"); err != nil {
			t.Fatal(err)
		}
		again, err := auth.LocalLogin(ctx, "factor-admin", replacement, service.ArtifactCLI)
		if err != nil {
			t.Fatalf("password after a plain reset: %v", err)
		}
		if _, err := auth.EnrolTOTPStart(ctx, again.SessionToken, replacement); err != nil {
			t.Fatalf("the reset administrator cannot enrol again: %v", err)
		}

		// A sign-in that read the password before a factor reset and a new
		// password must not complete after them.
		var hooked bool
		restore := authn.SetQueryObserver(func(query string) {
			if hooked || !strings.Contains(query, "name: GetPasswordCredential ") {
				return
			}
			hooked = true
			next, err := auth.BreakGlassResetFactors(ctx, string(boot.PrincipalID), "terminal")
			if err != nil {
				t.Error(err)
				return
			}
			if err := auth.EstablishCredential(ctx, next.Authority, "correct horse battery staple third"); err != nil {
				t.Error(err)
			}
		})
		defer restore()
		if _, err := auth.LocalLogin(ctx, "factor-admin", replacement, service.ArtifactCLI); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("sign-in overtaken by a reset = %v, want unauthenticated", err)
		}
		restore()
		if !hooked {
			t.Fatal("the reset never ran")
		}
	})
}
