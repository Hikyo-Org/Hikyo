package isolation

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A responder with no password and no authenticator resumes after a fresh OIDC
// sign-in made for that incident, once (#1590). Nothing else stands in.
func TestIncidentResumeByFreshOIDCSignIn(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		administrator := oidcAdmin(t, db)
		auth, principal, password := administrator.auth, administrator.boot.PrincipalID, administrator.password
		_, idp := configureProvider(t, auth, ctx, principal, "strict", service.ProviderInput{
			DisplayName: "Strict", ClientID: "c", ClientSecret: "s", Scopes: "openid",
			AssurancePolicy: strptr(`{"amr_sets":[["mfa"]]}`), Enabled: true,
		})
		linkOn(t, auth, ctx, "strict", "responder", password)
		idp.AuthTime, idp.AMR = time.Now(), []string{"mfa", "otp"}
		session := oidcLogin(t, auth, ctx, "strict", "responder")

		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_resume_oidc', '`+string(principal)+`', 'credential-reset', 'org_a', `+ts+`)`)
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_oidc_member', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_oidc_member', 'usr_oidc_member', 'read', 'org_a', `+ts+`)`)
		execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, email, email_verified_at, created_at) VALUES ('acc_oidc_member', 'usr_oidc_member', 'oidc-member', 'Member', 'oidc-member@example.test', `+ts+`, `+ts+`)`)
		execRaw(t, db, `INSERT INTO sessions (id, principal_id, verifier, artifact, session_generation, credential_epoch, auth_method, factors, authenticated_at, created_at, last_seen_at, idle_expires_at, absolute_expires_at, source_ip, user_agent) `+
			`VALUES ('ses_oidc_member', 'usr_oidc_member', `+blobLit(db, []byte("verifier-oidc-member"))+`, 'cli', 1, 0, 'local', '[]', `+ts+`, `+ts+`, `+ts+`, '2099-01-01T00:00:00.000000Z', '2099-01-01T00:00:00.000000Z', '', '')`)
		incidents := &service.Incidents{DB: db, Auth: auth, Adapters: &service.Adapters{DB: db}, Dynamic: &service.Dynamic{DB: db}, SCIM: &service.SCIM{DB: db}}
		opened, err := incidents.Open(ctx, service.Bearer(session.SessionToken), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: "usr_oidc_member"})
		if err != nil {
			t.Fatal(err)
		}
		id := opened.Incident.ID

		token := session.SessionToken
		signInAt := func(target string) {
			t.Helper()
			start, err := auth.OIDCStart(ctx, "strict", "reauth", "", "", target, token, "", true)
			if err != nil {
				t.Fatalf("reauth start: %v", err)
			}
			code, state := driveIdP(t, start.AuthURL+"&sub=responder")
			done, err := auth.OIDCCallback(ctx, "strict", code, state, "", "", "", token)
			if err != nil {
				t.Fatalf("reauth callback: %v", err)
			}
			token = done.Login.SessionToken
		}
		signIn := func(target string) {
			t.Helper()
			idp.AuthTime = time.Now()
			signInAt(target)
		}
		resume := func(digest *string) error {
			_, err := incidents.Resume(ctx, service.Bearer(token), id, "", digest)
			return err
		}
		refusedAs := func(label string, want error) {
			t.Helper()
			if err := resume(nil); !errors.Is(err, want) {
				t.Fatalf("%s: resume = %v, want the proof refusal", label, err)
			}
		}

		refused := func(label string) {
			t.Helper()
			refusedAs(label, service.ErrNoProofCredential)
		}

		// An account that has a password proves with it, never with the sign-in.
		signIn("incident:" + id)
		refusedAs("account with a password", service.ErrReauthProofRequired)
		execRaw(t, db, `DELETE FROM password_credentials WHERE account_id IN (SELECT id FROM accounts WHERE principal_id = '`+string(principal)+`')`)
		// So does an account with only an authenticator.
		execRaw(t, db, `INSERT INTO totp_credentials (id, account_id, seed, dek_version, credential_epoch, row_version, last_step, created_step, confirmed_at, created_at) `+
			`SELECT 'totp_resume', id, `+blobLit(db, []byte("seed"))+`, 1, (SELECT MAX(credential_epoch) FROM sessions), 1, 0, 0, `+ts+`, `+ts+` FROM accounts WHERE principal_id = '`+string(principal)+`'`)
		refusedAs("account with an authenticator", service.ErrReauthProofRequired)
		execRaw(t, db, `DELETE FROM totp_credentials WHERE id = 'totp_resume'`)
		execRaw(t, db, `DELETE FROM reauth_windows WHERE environment_id LIKE 'incident:%'`)
		refused("no sign-in for the incident")
		signIn("incident:" + wireNoIncId)
		refused("sign-in for another incident")

		// Only an incident ID in its canonical form is a target.
		raw := strings.TrimPrefix(id, "inc_")
		for _, target := range []string{"", "inc_other", raw, "inc_" + strings.ToUpper(raw), "inc_{" + raw + "}", id + " ", id + "\n"} {
			if _, err := auth.OIDCStart(ctx, "strict", "reauth", "", "", "incident:"+target, token, "", true); !errors.Is(err, service.ErrReauthNoEnvironment) {
				t.Fatalf("reauth start for incident %q = %v, want the target refused", target, err)
			}
		}

		signIn("incident:" + id)
		execRaw(t, db, `UPDATE reauth_windows SET window_expires_at = '2000-01-01T00:00:00.000000Z' WHERE environment_id = 'incident:`+id+`'`)
		refused("stale sign-in")

		// An auth_time that is old or missing opens no window at all.
		for label, at := range map[string]time.Time{"old auth_time": time.Now().Add(-6 * time.Minute), "no auth_time": {}} {
			idp.AuthTime = at
			start, err := auth.OIDCStart(ctx, "strict", "reauth", "", "", "incident:"+id, token, "", true)
			if err != nil {
				t.Fatalf("reauth start: %v", err)
			}
			code, state := driveIdP(t, start.AuthURL+"&sub=responder")
			if _, err := auth.OIDCCallback(ctx, "strict", code, state, "", "", "", token); !isUnauth(err) {
				t.Fatalf("%s: callback = %v, want a refusal", label, err)
			}
			refused(label)
		}
		// The window ends five minutes after auth_time, not after the callback.
		idp.AuthTime = time.Now().Add(-4 * time.Minute)
		signInAt("incident:" + id)
		// auth_time travels in whole seconds.
		const at = "2006-01-02T15:04:05.000000Z"
		end := idp.AuthTime.Add(5 * time.Minute).UTC().Truncate(time.Second)
		if n := queryInt(t, db, `SELECT COUNT(*) FROM reauth_windows WHERE environment_id = 'incident:`+id+`' AND window_expires_at >= '`+end.Format(at)+`' AND window_expires_at < '`+end.Add(time.Second).Format(at)+`'`); n != 1 {
			t.Fatalf("the window does not end five minutes after auth_time")
		}
		// Both events of a completed sign-in name the incident.
		for _, event := range []string{"auth.reauthenticated", "auth.oidc_login"} {
			if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = '`+event+`' AND correlation_id = '`+id+`'`); n == 0 {
				t.Fatalf("no %s event is correlated to the incident", event)
			}
		}
		// A passkey is a proof of its own kind: no sign-in stands in for it.
		execRaw(t, db, `INSERT INTO webauthn_credentials (id, account_id, credential_id, public_key, aaguid, sign_count, transports, discoverable, backup_eligible, backup_state, label, credential_epoch, row_version, created_at) `+
			`SELECT 'pk_resume', id, `+blobLit(db, []byte("cred-resume"))+`, `+blobLit(db, []byte("key"))+`, `+blobLit(db, []byte("aaguid"))+`, 0, '[]', 1, 0, 0, 'key', (SELECT MAX(credential_epoch) FROM sessions), 1, `+ts+` FROM accounts WHERE principal_id = '`+string(principal)+`'`)
		signIn("incident:" + id)
		refusedAs("account with a passkey", service.ErrNoProofCredential)
		execRaw(t, db, `DELETE FROM webauthn_credentials WHERE id = 'pk_resume'`)

		// Over HTTP: start the sign-in, then resume with an empty proof and the listed
		// items. The conflict before it spends nothing, and the sign-in works once.
		srv := httptest.NewTLSServer(server.New(&server.API{Auth: auth, Incidents: incidents}, nil))
		t.Cleanup(srv.Close)
		env := accessWireEnv{srv: srv}
		idp.AuthTime = time.Now()
		status, body := env.callAs(t, token, http.MethodPost, api.PathPrefix+"/auth/oidc/strict/start", map[string]any{"purpose": "reauth", "environment_id": "incident:" + id, "browser": true})
		if status != http.StatusOK {
			t.Fatalf("sign-in start over HTTP = %d %s", status, body)
		}
		code, state := driveIdP(t, decodeWire[apigen.OidcStartResult](t, body).AuthorizationUrl+"&sub=responder")
		done, err := auth.OIDCCallback(ctx, "strict", code, state, "", "", "", token)
		if err != nil {
			t.Fatalf("reauth callback: %v", err)
		}
		token = done.Login.SessionToken
		open := strings.Fields(queryStrings(t, db, `SELECT id || ' ' FROM incident_items WHERE incident_id='`+id+`' AND outcome IN ('pending','unknown','blocked')`))
		send := func(digest string) (int, []byte) {
			return env.callAs(t, token, http.MethodPost, api.PathPrefix+"/incidents/"+id+"/resume", map[string]any{"proof": "", "items_digest": digest})
		}
		if status, body = send(strings.Repeat("0", 64)); status != http.StatusConflict {
			t.Fatalf("resume of another open set = %d %s, want a conflict", status, body)
		}
		if status, body = send(api.IncidentItemsDigest(open)); status != http.StatusOK {
			t.Fatalf("resume after a fresh sign-in (unspent by the conflict) = %d %s", status, body)
		}
		if got := decodeWire[apigen.IncidentResumeResult](t, body); len(open) == 0 || int(got.Examined+got.Skipped) != len(open) {
			t.Fatalf("examined+skipped = %d, want the %d open items", got.Examined+got.Skipped, len(open))
		}
		refused("replayed sign-in")
	})
}
