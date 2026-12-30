package isolation

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A federated reauthentication requires read, reveal or reveal-history on the
// environment it names, both when it starts and when it opens the window. A
// missing environment and one held with none of them answer alike.
func runFederatedReauthEnvironmentAccess(t *testing.T, db *store.DB) {
	ctx := t.Context()
	administrator := oidcAdmin(t, db)
	auth, admin, password := administrator.auth, administrator.boot.PrincipalID, administrator.password
	auth.ReauthWindow = time.Minute
	execRaw(t, db, "DELETE FROM grants WHERE principal_id = '"+string(admin)+"' AND env_id = 'env_prod'")
	_, idp := configureProvider(t, auth, ctx, admin, "strict", service.ProviderInput{
		DisplayName: "Strict", ClientID: "c", ClientSecret: "s", Scopes: "openid",
		AssurancePolicy: strptr(`{"amr_sets":[["mfa"]]}`), Enabled: true,
	})
	linkOn(t, auth, ctx, "strict", "env-user", password)
	idp.AuthTime = time.Now()
	idp.AMR = []string{"mfa", "otp"}

	samlIdP := configureSAMLProvider(t, auth, admin, "urn:example:mfa")
	local, err := auth.LocalLogin(ctx, "oidc-admin", password, service.ArtifactCLI)
	if err != nil {
		t.Fatal(err)
	}
	link, err := auth.SAMLStart(ctx, "saml-idp", "link", "", local.SessionToken, password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.SAMLACS(ctx, "saml-idp", samlResponseForStart(t, samlIdP, link, "_response_link", "_assertion_link"),
		samlAuditRelayState(t, link.RedirectURL), link.InitiatorCookie); err != nil {
		t.Fatalf("SAML link: %v", err)
	}
	signIn, err := auth.SAMLStart(ctx, "saml-idp", "login", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	saml, err := auth.SAMLACS(ctx, "saml-idp", samlResponseForStart(t, samlIdP, signIn, "_response_login", "_assertion_login"),
		samlAuditRelayState(t, signIn.RedirectURL), signIn.InitiatorCookie)
	if err != nil {
		t.Fatalf("SAML login: %v", err)
	}
	local, err = auth.LocalLogin(ctx, "oidc-admin", password, service.ArtifactCLI)
	if err != nil {
		t.Fatal(err)
	}
	federated := oidcLogin(t, auth, ctx, "strict", "env-user")

	for _, environment := range []string{"env_prod", "env_absent"} {
		if _, err := auth.OIDCStart(ctx, "strict", "reauth", "", "", environment, federated.SessionToken, "", false); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("OIDC reauth start on %s without read = %v, want not found", environment, err)
		}
		if _, err := auth.SAMLStart(ctx, "saml-idp", "reauth", environment, saml.SessionToken, ""); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("SAML reauth start on %s without read = %v, want not found", environment, err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	// A missing environment is refused by the same check, denial record and all.
	if got := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type = 'grant.denied' AND payload LIKE '%env_absent%'"); got != 2 {
		t.Fatalf("denial records for a missing environment = %d, want 2", got)
	}

	// The CLI handoff start answers a missing environment the same way, with the
	// same work.
	cliStart := func(environment string) func() error {
		return func() error {
			digest := sha256.Sum256([]byte("cli-reauth"))
			challenge := base64.RawURLEncoding.EncodeToString(digest[:])
			_, err := auth.StartCLIReauth(ctx, local.SessionToken, disclosureReauthIntent(t, service.PurposeReveal, environment, []string{"key_a"}), challenge, "http://127.0.0.1:40128/callback")
			return err
		}
	}
	if unreadable, missing := serviceQueryCount(t, cliStart("env_prod")), serviceQueryCount(t, cliStart("env_absent")); unreadable != missing {
		t.Fatalf("CLI reauth start queries: unreadable %d, missing %d", unreadable, missing)
	}

	grant := func() { grantReauthRead(t, db, admin, "env_prod") }
	revoke := "DELETE FROM grants WHERE principal_id = '" + string(admin) + "' AND env_id = 'env_prod'"
	windows := func() int64 {
		return queryInt(t, db, "SELECT COUNT(*) FROM reauth_windows WHERE environment_id = 'env_prod'")
	}

	// Read is revoked between start and callback.
	grant()
	started, err := auth.OIDCStart(ctx, "strict", "reauth", "", "", "env_prod", federated.SessionToken, "", false)
	if err != nil {
		t.Fatalf("OIDC reauth start with read: %v", err)
	}
	samlStarted, err := auth.SAMLStart(ctx, "saml-idp", "reauth", "env_prod", saml.SessionToken, "")
	if err != nil {
		t.Fatalf("SAML reauth start with read: %v", err)
	}
	execRaw(t, db, revoke)
	code, state := driveIdP(t, started.AuthURL+"&sub=env-user")
	if _, err := auth.OIDCCallback(ctx, "strict", code, state, "", "", "", federated.SessionToken); !errors.Is(err, domain.ErrUnauthenticated) {
		t.Errorf("OIDC callback after read was revoked = %v, want unauthenticated", err)
	}
	if _, err := auth.SAMLACS(ctx, "saml-idp", samlResponseForStart(t, samlIdP, samlStarted, "_response_revoked", "_assertion_revoked"),
		samlAuditRelayState(t, samlStarted.RedirectURL), samlStarted.InitiatorCookie); !errors.Is(err, domain.ErrUnauthenticated) {
		t.Errorf("SAML callback after read was revoked = %v, want unauthenticated", err)
	}
	if got := windows(); got != 0 {
		t.Fatalf("windows opened without read = %d, want 0", got)
	}

	// With read, both flows open a window, one per session.
	grant()
	// Only a session the provider opened may use it, so that deleting the
	// provider ends that session and its windows.
	if _, err := auth.SAMLStart(ctx, "saml-idp", "reauth", "env_prod", local.SessionToken, ""); !errors.Is(err, domain.ErrUnauthenticated) {
		t.Errorf("SAML reauth start from a password session = %v, want unauthenticated", err)
	}
	samlStarted, err = auth.SAMLStart(ctx, "saml-idp", "reauth", "env_prod", saml.SessionToken, "")
	if err != nil {
		t.Fatalf("SAML reauth start with read: %v", err)
	}
	if _, err := auth.SAMLACS(ctx, "saml-idp", samlResponseForStart(t, samlIdP, samlStarted, "_response_read", "_assertion_read"),
		samlAuditRelayState(t, samlStarted.RedirectURL), samlStarted.InitiatorCookie); err != nil {
		t.Fatalf("SAML reauth with read: %v", err)
	}
	if got := queryInt(t, db, "SELECT COUNT(*) FROM reauth_windows WHERE environment_id = 'env_prod' AND factor_class = 'saml'"); got != 1 {
		t.Fatalf("SAML windows with read = %d, want 1", got)
	}
	if err := reauthOn(t, auth, ctx, "strict", "env-user", federated.SessionToken); err != nil {
		t.Fatalf("OIDC reauth with read: %v", err)
	}
	if got := windows(); got != 2 {
		t.Fatalf("windows with read = %d, want 2", got)
	}

	// reveal or reveal-history admits a federated session without read.
	for _, capability := range []string{"reveal", "reveal-history"} {
		execRaw(t, db, revoke)
		execRaw(t, db, "DELETE FROM reauth_windows")
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_only_"+
			capability+"', '"+string(admin)+"', '"+capability+"', 'org_a', 'prj_a1', 'env_prod', "+ts+")")
		signIn, err := auth.SAMLStart(ctx, "saml-idp", "login", "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		saml, err := auth.SAMLACS(ctx, "saml-idp", samlResponseForStart(t, samlIdP, signIn, "_response_in_"+capability, "_assertion_in_"+capability),
			samlAuditRelayState(t, signIn.RedirectURL), signIn.InitiatorCookie)
		if err != nil {
			t.Fatalf("SAML login: %v", err)
		}
		started, err := auth.SAMLStart(ctx, "saml-idp", "reauth", "env_prod", saml.SessionToken, "")
		if err != nil {
			t.Fatalf("SAML reauth start with only %s: %v", capability, err)
		}
		if _, err := auth.SAMLACS(ctx, "saml-idp", samlResponseForStart(t, samlIdP, started, "_response_"+capability, "_assertion_"+capability),
			samlAuditRelayState(t, started.RedirectURL), started.InitiatorCookie); err != nil {
			t.Fatalf("SAML reauth with only %s: %v", capability, err)
		}
		if err := reauthOn(t, auth, ctx, "strict", "env-user", oidcLogin(t, auth, ctx, "strict", "env-user").SessionToken); err != nil {
			t.Fatalf("OIDC reauth with only %s: %v", capability, err)
		}
		if got := windows(); got != 2 {
			t.Fatalf("windows with only %s = %d, want 2", capability, got)
		}
	}
}

func TestFederatedReauthEnvironmentAccess(t *testing.T) {
	// Sequential: it counts queries through a process-wide observer.
	forEnginesSequential(t, runFederatedReauthEnvironmentAccess)
}
