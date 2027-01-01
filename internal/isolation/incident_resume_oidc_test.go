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
		incidents.Owners = service.NewIncidentOwners(incidents, service.IncidentOwnerServices{
			Identities: &service.Identities{DB: db}, Invites: &service.EmailInvitations{DB: db},
			SCIM: incidents.SCIM, Dynamic: incidents.Dynamic, Adapters: incidents.Adapters,
		})
		opened, err := incidents.Open(ctx, service.Bearer(session.SessionToken), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: "usr_oidc_member"})
		if err != nil {
			t.Fatal(err)
		}
		id := opened.Incident.ID

		const at = "2006-01-02T15:04:05.000000Z"
		token := session.SessionToken
		// signInAt completes a sign-in that was started `ago` before now, at a
		// provider that reports authTime.
		signInAt := func(target string, authTime time.Time, ago time.Duration) error {
			t.Helper()
			idp.AuthTime = authTime
			start, err := auth.OIDCStart(ctx, "strict", "reauth", "", "", target, token, "", true)
			if err != nil {
				t.Fatalf("reauth start: %v", err)
			}
			code, state := driveIdP(t, start.AuthURL+"&sub=responder")
			if ago > 0 {
				execRaw(t, db, `UPDATE oidc_transactions SET created_at = '`+time.Now().Add(-ago).UTC().Format(at)+`' WHERE environment_id = '`+target+`' AND consumed_at IS NULL`)
			}
			done, err := auth.OIDCCallback(ctx, "strict", code, state, "", "", "", token)
			if err == nil {
				token = done.Login.SessionToken
			}
			return err
		}
		signIn := func(target string) {
			t.Helper()
			if err := signInAt(target, time.Now(), 0); err != nil {
				t.Fatalf("reauth callback: %v", err)
			}
		}
		// events counts one type of audit event by its correlation.
		events := func(event, correlation string) int64 {
			t.Helper()
			return queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = '`+event+`' AND COALESCE(correlation_id, '') = '`+correlation+`'`)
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
		// Each of these alone makes a live sign-in worthless.
		for _, change := range []string{`factor_class = 'totp'`, `credential_epoch = credential_epoch + 1`, `hard_expires_at = '2000-01-01T00:00:00.000000Z'`} {
			signIn("incident:" + id)
			execRaw(t, db, `UPDATE reauth_windows SET `+change+` WHERE environment_id = 'incident:`+id+`'`)
			refused("sign-in with " + change)
		}

		// An auth_time that is old or missing opens no window at all, and neither
		// does one from before this sign-in: the provider signed nobody in for it.
		execRaw(t, db, `DELETE FROM reauth_windows WHERE environment_id LIKE 'incident:%'`)
		for _, bad := range []struct {
			label    string
			authTime time.Time
			ago      time.Duration
		}{
			{"old auth_time", time.Now().Add(-6 * time.Minute), 7 * time.Minute},
			{"no auth_time", time.Time{}, 0},
			{"auth_time before the sign-in", time.Now().Add(-2 * time.Minute), 0},
		} {
			correlated, plain := events("auth.oidc_refused", id), events("auth.oidc_refused", "")
			if err := signInAt("incident:"+id, bad.authTime, bad.ago); !isUnauth(err) {
				t.Fatalf("%s: callback = %v, want a refusal", bad.label, err)
			}
			if events("auth.oidc_refused", id) != correlated || events("auth.oidc_refused", "") != plain+1 {
				t.Fatalf("%s: want one refusal event without the incident", bad.label)
			}
			refused(bad.label)
		}
		// An environment keeps the plain five-minute rule, and names no incident.
		plain := events("auth.reauthenticated", "")
		auth.ReauthWindow = 5 * time.Minute
		if err := signInAt("env_a1", time.Now().Add(-2*time.Minute), 0); err != nil {
			t.Fatalf("environment sign-in with an auth_time from before it: %v", err)
		}
		auth.ReauthWindow = 0
		if events("auth.reauthenticated", "") != plain+1 {
			t.Fatal("the environment sign-in is not recorded without a correlation")
		}
		// The window ends five minutes after auth_time, not after the callback.
		before := map[string]int64{"auth.reauthenticated": 0, "auth.oidc_login": 0}
		for event := range before {
			before[event] = events(event, id)
		}
		if err := signInAt("incident:"+id, time.Now().Add(-4*time.Minute), 4*time.Minute); err != nil {
			t.Fatalf("reauth callback: %v", err)
		}
		// auth_time travels in whole seconds.
		end := idp.AuthTime.Add(5 * time.Minute).UTC().Truncate(time.Second)
		if n := queryInt(t, db, `SELECT COUNT(*) FROM reauth_windows WHERE environment_id = 'incident:`+id+`' AND window_expires_at >= '`+end.Format(at)+`' AND window_expires_at < '`+end.Add(time.Second).Format(at)+`'`); n != 1 {
			t.Fatalf("the window does not end five minutes after auth_time")
		}
		// Both events of a completed sign-in name the incident.
		for event, n := range before {
			if got := events(event, id); got != n+1 {
				t.Fatalf("%s events correlated to the incident = %d, want %d", event, got, n+1)
			}
		}
		// A passkey is a proof of its own kind: no sign-in stands in for it.
		execRaw(t, db, `INSERT INTO webauthn_credentials (id, account_id, credential_id, public_key, aaguid, sign_count, transports, discoverable, backup_eligible, backup_state, label, credential_epoch, row_version, created_at) `+
			`SELECT 'pk_resume', id, `+blobLit(db, []byte("cred-resume"))+`, `+blobLit(db, []byte("key"))+`, `+blobLit(db, []byte("aaguid"))+`, 0, '[]', 1, 0, 0, 'key', (SELECT MAX(credential_epoch) FROM sessions), 1, `+ts+` FROM accounts WHERE principal_id = '`+string(principal)+`'`)
		signIn("incident:" + id)
		refusedAs("account with a passkey", service.ErrNoProofCredential)
		execRaw(t, db, `DELETE FROM webauthn_credentials WHERE id = 'pk_resume'`)
		// The sign-in is checked again in the transaction that spends it: one that ends while
		// the scope is listed again counts no more.
		checks := 0
		auth.Now = func() time.Time {
			if checks++; checks > 1 {
				return time.Now().Add(6 * time.Minute)
			}
			return time.Now()
		}
		refused("sign-in that ended during the listing")
		auth.Now = nil
		if checks != 2 {
			t.Fatalf("the sign-in was checked %d times, want before the listing and when it is spent", checks)
		}
		// Release takes no sign-in, and another session of the account cannot spend it.
		if err := incidents.ReleasePrincipal(ctx, service.Bearer(token), id, "usr_oidc_member", ""); !errors.Is(err, service.ErrNoProofCredential) {
			t.Fatalf("release with a live incident sign-in = %v, want the proof refusal", err)
		}
		other := oidcLogin(t, auth, ctx, "strict", "responder")
		if _, err := incidents.Resume(ctx, service.Bearer(other.SessionToken), id, "", nil); !errors.Is(err, service.ErrNoProofCredential) {
			t.Fatalf("resume from another session = %v, want the proof refusal", err)
		}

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
		// A credential that appeared since the listing joins the incident and stops the
		// resume, which spends nothing. Without a live sign-in nothing joins.
		insertDeveloperCredential(t, db, "devc_oidc_late", "devp_oidc_late", "usr_oidc_member", "org_a", "prj_a1", "env_a1", "2099-01-01T00:00:00.000000Z")
		late := func() int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM incident_items WHERE incident_id='`+id+`' AND object_id='devc_oidc_late'`)
		}
		if _, err := incidents.Resume(ctx, service.Bearer(other.SessionToken), id, "", nil); !errors.Is(err, service.ErrNoProofCredential) || late() != 0 {
			t.Fatalf("resume without the sign-in = %v, items added = %d, want the proof refusal and none", err, late())
		}
		execRaw(t, db, `UPDATE reauth_windows SET consumed_at = `+ts+` WHERE environment_id = 'incident:`+id+`'`)
		if refused("spent sign-in with a new credential"); late() != 0 {
			t.Fatal("a spent sign-in added the new credential to the incident")
		}
		execRaw(t, db, `UPDATE reauth_windows SET consumed_at = NULL WHERE environment_id = 'incident:`+id+`'`)
		if status, body = send(api.IncidentItemsDigest(open)); status != http.StatusConflict || late() == 0 {
			t.Fatalf("resume with a new credential = %d %s, items added = %d, want a conflict and the credential listed", status, body, late())
		}
		open = strings.Fields(queryStrings(t, db, `SELECT id || ' ' FROM incident_items WHERE incident_id='`+id+`' AND outcome IN ('pending','unknown','blocked')`))
		if status, body = send(api.IncidentItemsDigest(open)); status != http.StatusOK {
			t.Fatalf("resume after a fresh sign-in (unspent by the conflict) = %d %s", status, body)
		}
		if got := decodeWire[apigen.IncidentResumeResult](t, body); len(open) == 0 || int(got.Examined) != len(open) {
			t.Fatalf("examined = %d, want the %d open items", got.Examined, len(open))
		}
		if s := queryString(t, db, `SELECT containment_state FROM principals WHERE id = 'usr_oidc_member'`); s != "contained" {
			t.Fatalf("containment_state after the resume = %q, want contained", s)
		}
		refused("replayed sign-in")
		// A provider that returns silently reports the same auth_time again: one real
		// authentication proves one resume.
		if err := signInAt("incident:"+id, idp.AuthTime, 0); !isUnauth(err) {
			t.Fatalf("second sign-in with the spent auth_time: callback = %v, want a refusal", err)
		}
		refused("second sign-in with the spent auth_time")
		// Later than the spent one, also in whole seconds.
		if err := signInAt("incident:"+id, time.Now().Add(2*time.Second), 0); err != nil {
			t.Fatalf("reauth callback: %v", err)
		}
		if err := resume(nil); err != nil {
			t.Fatalf("resume after a new authentication = %v", err)
		}

		// Without a live sign-in the scope is not listed again, which would leave an
		// adapter.inspect event behind.
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_resume_adapters', '`+string(principal)+`', 'manage-adapters', 'org_a', `+ts+`)`)
		id = openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		refused("project incident without a sign-in")
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'adapter.inspect'`); n != 0 {
			t.Fatalf("adapter.inspect events after a refused resume = %d, want none", n)
		}
	})
}
