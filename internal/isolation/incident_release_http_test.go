package isolation

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

const releaseMember = "usr_resume_member"

func releaseBody(principal, proof string) map[string]any {
	return map[string]any{"principal": principal, "proof": proof}
}

// Release over the wire: it needs a fresh account-security proof of its own, spent by
// the one call that releases; each refusal leaves the principal contained and spends
// nothing; and an unknown incident, an unknown account and an account the incident did
// not contain answer the same 404.
func TestIncidentReleaseOverHTTPWithAValidProof(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := newResumeFixture(t, db)
		ctx := t.Context()
		f.incidents.Owners = service.NewIncidentOwners(f.incidents, service.IncidentOwnerServices{
			Identities: &service.Identities{DB: db}, Invites: &service.EmailInvitations{DB: db},
			SCIM: &service.SCIM{DB: db}, Dynamic: &service.Dynamic{DB: db}, Adapters: &service.Adapters{DB: db},
		})
		execRaw(t, db, `INSERT INTO password_credentials (account_id, verifier, kdf_memory_kib, kdf_time, kdf_parallelism, dek_version, credential_epoch, row_version, updated_at) VALUES ('acc_resume_member', `+blobLit(db, []byte("pw-verifier"))+`, 1, 1, 1, 1, `+acctEpoch(t, db)+`, 1, `+ts+`)`)
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_http_other', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_http_other', 'usr_http_other', 'read', 'org_a', `+ts+`)`)
		execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, email, email_verified_at, created_at) VALUES ('acc_http_other', 'usr_http_other', 'http-other', 'Other', 'http-other@example.test', `+ts+`, `+ts+`)`)
		*f.clk = f.base.Add(120 * time.Second)
		if _, err := f.incidents.Resume(ctx, f.actor, f.id, totpCode(t, f.uri, *f.clk), nil); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewTLSServer(server.New(&server.API{Auth: f.auth, Incidents: f.incidents}, nil))
		t.Cleanup(srv.Close)
		env := accessWireEnv{srv: srv}
		path := api.PathPrefix + "/incidents/" + f.id + "/release"
		*f.clk = f.base.Add(200 * time.Second)
		code := totpCode(t, f.uri, *f.clk)
		state := func() string {
			return queryString(t, db, `SELECT containment_state FROM principals WHERE id='`+releaseMember+`'`)
		}

		// Authorization comes before any proof: three different misses, one answer.
		unknownIncident, unknownBody := env.callAs(t, f.token, http.MethodPost, api.PathPrefix+"/incidents/"+wireNoIncId+"/release", releaseBody(releaseMember, ""))
		unknownAccount, unknownAccountBody := env.callAs(t, f.token, http.MethodPost, path, releaseBody("usr_nobody", code))
		outside, outsideBody := env.callAs(t, f.token, http.MethodPost, path, releaseBody("usr_http_other", code))
		for name, got := range map[string]int{"unknown incident": unknownIncident, "unknown account": unknownAccount, "account outside the incident": outside} {
			if got != http.StatusNotFound {
				t.Fatalf("release of %s = %d, want 404", name, got)
			}
		}
		if string(unknownBody) != string(unknownAccountBody) || string(unknownBody) != string(outsideBody) {
			t.Fatalf("the three 404 bodies differ: %s | %s | %s", unknownBody, unknownAccountBody, outsideBody)
		}
		// Within an incident the caller may act on, the proof is checked before the
		// principal: without one, an unknown account is refused as a bad request, so
		// no caller learns which principals exist without a proof.
		if status, body := env.callAs(t, f.token, http.MethodPost, path, releaseBody("usr_nobody", "")); status != http.StatusBadRequest {
			t.Fatalf("release of an unknown account without a proof = %d %s, want 400", status, body)
		}

		// A wrong proof is refused and the account stays contained.
		if status, body := env.callAs(t, f.token, http.MethodPost, path, releaseBody(releaseMember, "000000")); status != http.StatusUnauthorized {
			t.Fatalf("release with a wrong proof = %d %s, want 401", status, body)
		}
		// A missing proof is a refusal too, before anything is released.
		if status, body := env.callAs(t, f.token, http.MethodPost, path, releaseBody(releaseMember, "")); status == http.StatusNoContent {
			t.Fatalf("release without a proof = %d %s", status, body)
		}
		// No establishment yet: refused with 409, and the refusal spends nothing.
		if status, body := env.callAs(t, f.token, http.MethodPost, path, releaseBody(releaseMember, code)); status != http.StatusConflict {
			t.Fatalf("release before an establishment = %d %s, want 409", status, body)
		}
		if s := state(); s != "contained" {
			t.Fatalf("containment_state = %q after the refusals, want contained", s)
		}
		r, err := f.auth.ResetCredential(ctx, f.actor, releaseMember, "response")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.auth.EstablishCredential(ctx, r.Authority, "a fresh password"); err != nil {
			t.Fatal(err)
		}
		if status, body := env.callAs(t, f.token, http.MethodPost, path, releaseBody(releaseMember, code)); status != http.StatusNoContent {
			t.Fatalf("release with a valid proof = %d %s, want 204", status, body)
		}
		if s := state(); s != "none" {
			t.Fatalf("containment_state = %q after the release, want none", s)
		}
		// The proof was spent by the release: replaying it is refused as spent, before
		// the principal (no longer contained) is looked at.
		if status, body := env.callAs(t, f.token, http.MethodPost, path, releaseBody(releaseMember, code)); status != http.StatusConflict || !strings.Contains(string(body), "already used for its time step") {
			t.Fatalf("a replayed proof = %d %s, want 409 naming the spent code", status, body)
		}
	})
}

// A responder with neither a password nor an authenticator cannot release: the 400
// names no_proof_credential, nothing is spent and the account stays contained.
func TestIncidentReleaseRefusesAResponderWithNoProofCredentialOverHTTP(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := newResumeFixture(t, db)
		f.incidents.Owners = service.NewIncidentOwners(f.incidents, service.IncidentOwnerServices{
			Identities: &service.Identities{DB: db}, Invites: &service.EmailInvitations{DB: db},
			SCIM: &service.SCIM{DB: db}, Dynamic: &service.Dynamic{DB: db}, Adapters: &service.Adapters{DB: db},
		})
		execRaw(t, db, `INSERT INTO password_credentials (account_id, verifier, kdf_memory_kib, kdf_time, kdf_parallelism, dek_version, credential_epoch, row_version, updated_at) VALUES ('acc_resume_member', `+blobLit(db, []byte("pw-verifier"))+`, 1, 1, 1, 1, `+acctEpoch(t, db)+`, 1, `+ts+`)`)
		*f.clk = f.base.Add(120 * time.Second)
		if _, err := f.incidents.Resume(t.Context(), f.actor, f.id, totpCode(t, f.uri, *f.clk), nil); err != nil {
			t.Fatal(err)
		}
		execRaw(t, db, `DELETE FROM totp_credentials WHERE account_id='`+f.accountID+`'`)
		execRaw(t, db, `DELETE FROM password_credentials WHERE account_id='`+f.accountID+`'`)
		srv := httptest.NewTLSServer(server.New(&server.API{Auth: f.auth, Incidents: f.incidents}, nil))
		t.Cleanup(srv.Close)
		env := accessWireEnv{srv: srv}
		status, body := env.callAs(t, f.token, http.MethodPost, api.PathPrefix+"/incidents/"+f.id+"/release", releaseBody(releaseMember, "anything"))
		if status != http.StatusBadRequest {
			t.Fatalf("release without a proof credential = %d %s, want 400", status, body)
		}
		refusal := decodeWire[apigen.Error](t, body)
		if refusal.Error.Code != apigen.ErrorCodeBadRequest || refusal.Error.Detail == nil || *refusal.Error.Detail != "no_proof_credential" {
			t.Fatalf("the 400 body = %s, want code bad_request and detail no_proof_credential", body)
		}
		if s := queryString(t, db, `SELECT containment_state FROM principals WHERE id='`+releaseMember+`'`); s != "contained" {
			t.Fatalf("containment_state = %q, want contained", s)
		}
	})
}

// Another open incident that also recorded the account contained holds the
// release. Its ID reaches the client in the 409 detail only when the caller can
// read that incident; one in an org outside the caller's scope stays unnamed.
func TestIncidentReleaseNamesTheOtherHolderOnlyToACallerWhoCanReadIt(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := newResumeFixture(t, db)
		f.incidents.Owners = service.NewIncidentOwners(f.incidents, service.IncidentOwnerServices{
			Identities: &service.Identities{DB: db}, Invites: &service.EmailInvitations{DB: db},
			SCIM: &service.SCIM{DB: db}, Dynamic: &service.Dynamic{DB: db}, Adapters: &service.Adapters{DB: db},
		})
		*f.clk = f.base.Add(120 * time.Second)
		if _, err := f.incidents.Resume(t.Context(), f.actor, f.id, totpCode(t, f.uri, *f.clk), nil); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewTLSServer(server.New(&server.API{Auth: f.auth, Incidents: f.incidents}, nil))
		t.Cleanup(srv.Close)
		env := accessWireEnv{srv: srv}
		path := api.PathPrefix + "/incidents/" + f.id + "/release"
		*f.clk = f.base.Add(200 * time.Second)
		code := totpCode(t, f.uri, *f.clk)
		hold := func(incident, org string) {
			execRaw(t, db, `INSERT INTO incidents (id, scope_kind, scope_id, org_id, status, opened_by, opened_at) VALUES ('`+incident+`', 'org', '`+org+`', '`+org+`', 'open', 'usr_resume_member', `+ts+`)`)
			execRaw(t, db, `INSERT INTO incident_items (id, incident_id, owner_function, object_kind, object_id, scope, outcome, reason, row_version, created_at, updated_at) VALUES ('itm_`+incident+`', '`+incident+`', 'account.contain', 'account', '`+releaseMember+`', 'org/`+org+`', 'done', '', 1, `+ts+`, `+ts+`)`)
		}
		release := func() (int, string) {
			status, body := env.callAs(t, f.token, http.MethodPost, path, releaseBody(releaseMember, code))
			return status, string(body)
		}

		hold("inc_readable_holder", "org_a")
		if status, body := release(); status != http.StatusConflict || !strings.Contains(body, "inc_readable_holder") {
			t.Fatalf("release held by a readable incident = %d %s, want 409 naming inc_readable_holder", status, body)
		}
		execRaw(t, db, `UPDATE incidents SET status='closed', closed_at=`+ts+`, closed_by='usr_resume_member' WHERE id='inc_readable_holder'`)

		if queryInt(t, db, `SELECT COUNT(*) FROM orgs WHERE id='org_b'`) == 0 {
			execRaw(t, db, `INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('org_b', 'org-b', TRUE, '{}', `+ts+`)`)
		}
		hold("inc_foreign_holder", "org_b")
		status, body := release()
		if status != http.StatusConflict || strings.Contains(body, "inc_foreign_holder") {
			t.Fatalf("release held by an incident outside the caller's scope = %d %s, want an unnamed 409", status, body)
		}
		if got := queryString(t, db, `SELECT containment_state FROM principals WHERE id='`+releaseMember+`'`); got != "contained" {
			t.Fatalf("containment_state = %q after the refusals, want contained", got)
		}

		// A holder whose org was deleted is readable under instance authority alone
		// (#1714), so only such a caller is told its ID.
		execRaw(t, db, `UPDATE incidents SET status='closed', closed_at=`+ts+`, closed_by='usr_resume_member' WHERE id='inc_foreign_holder'`)
		execRaw(t, db, `INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('org_it_del', 'it-del', TRUE, '{}', `+ts+`)`)
		hold("inc_deleted_holder", "org_it_del")
		execRaw(t, db, `DELETE FROM orgs WHERE id='org_it_del'`)
		if status, body := release(); status != http.StatusConflict || strings.Contains(body, "inc_deleted_holder") {
			t.Fatalf("release by an org holder, held by a deleted org's incident = %d %s, want an unnamed 409", status, body)
		}
		operator := queryString(t, db, `SELECT principal_id FROM grants WHERE id='g_resume_reauth'`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_resume_instance', '`+operator+`', 'credential-reset', NULL, `+ts+`)`)
		if status, body := release(); status != http.StatusConflict || !strings.Contains(body, "inc_deleted_holder") {
			t.Fatalf("release by an instance holder, held by a deleted org's incident = %d %s, want 409 naming it", status, body)
		}
	})
}

// Two releases racing with the same authenticator code, for two distinct accounts
// each ready to release: the code is spent by exactly one. The other is refused as
// spent, and only one account leaves containment. Distinct targets keep the
// containment guard from masking a proof that was not consumed atomically.
func TestIncidentConcurrentReleasesSpendOneProofOnce(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := newResumeFixture(t, db)
		ctx := t.Context()
		f.incidents.Owners = service.NewIncidentOwners(f.incidents, service.IncidentOwnerServices{
			Identities: &service.Identities{DB: db}, Invites: &service.EmailInvitations{DB: db},
			SCIM: &service.SCIM{DB: db}, Dynamic: &service.Dynamic{DB: db}, Adapters: &service.Adapters{DB: db},
		})
		const second = "usr_resume_member2"
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+second+`', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_resume_member2', '`+second+`', 'read', 'org_a', `+ts+`)`)
		execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, email, email_verified_at, created_at) VALUES ('acc_resume_member2', '`+second+`', 'resume-member2', 'Resume Member 2', 'resume-member2@example.test', `+ts+`, `+ts+`)`)
		for _, account := range []string{"acc_resume_member", "acc_resume_member2"} {
			execRaw(t, db, `INSERT INTO password_credentials (account_id, verifier, kdf_memory_kib, kdf_time, kdf_parallelism, dek_version, credential_epoch, row_version, updated_at) VALUES ('`+account+`', `+blobLit(db, []byte("pw-verifier"))+`, 1, 1, 1, 1, `+acctEpoch(t, db)+`, 1, `+ts+`)`)
		}
		opened, err := f.incidents.Open(ctx, f.actor, service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: second})
		if err != nil {
			t.Fatal(err)
		}
		incidents := map[domain.PrincipalID]string{releaseMember: f.id, second: opened.Incident.ID}
		at := 120 * time.Second
		for target, id := range incidents {
			*f.clk = f.base.Add(at)
			at += 40 * time.Second
			if _, err := f.incidents.Resume(ctx, f.actor, id, totpCode(t, f.uri, *f.clk), nil); err != nil {
				t.Fatalf("resume %s: %v", id, err)
			}
			r, err := f.auth.ResetCredential(ctx, f.actor, string(target), "response")
			if err != nil {
				t.Fatal(err)
			}
			if err := f.auth.EstablishCredential(ctx, r.Authority, "a fresh password"); err != nil {
				t.Fatal(err)
			}
		}
		srv := httptest.NewTLSServer(server.New(&server.API{Auth: f.auth, Incidents: f.incidents}, nil))
		t.Cleanup(srv.Close)
		*f.clk = f.base.Add(at + 40*time.Second)
		code := totpCode(t, f.uri, *f.clk)

		type result struct {
			status int
			body   string
			err    error
		}
		start := make(chan struct{})
		results := make(chan result, len(incidents))
		for target, id := range incidents {
			raw, err := json.Marshal(releaseBody(string(target), code), jsonwire.Stable)
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+api.PathPrefix+"/incidents/"+id+"/release", bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+f.token)
			req.Header.Set("Content-Type", "application/json")
			go func() {
				<-start
				resp, err := srv.Client().Do(req)
				if err != nil {
					results <- result{err: err}
					return
				}
				defer func() { _ = resp.Body.Close() }()
				out, err := io.ReadAll(resp.Body)
				results <- result{status: resp.StatusCode, body: string(out), err: err}
			}()
		}
		close(start)
		var released, spent int
		for range incidents {
			r := <-results
			switch {
			case r.err != nil:
				t.Fatal(r.err)
			case r.status == http.StatusNoContent:
				released++
			case r.status == http.StatusConflict && strings.Contains(r.body, "already used for its time step"):
				spent++
			default:
				t.Errorf("a racing release = %d %s, want 204 or 409 naming the spent code", r.status, r.body)
			}
		}
		if released != 1 || spent != 1 {
			t.Fatalf("racing releases with one code: %d released, %d refused as spent; want exactly one of each", released, spent)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM principals WHERE id IN ('`+releaseMember+`', '`+second+`') AND containment_state = 'none'`); n != 1 {
			t.Fatalf("%d accounts left containment, want exactly 1", n)
		}
	})
}
