package cli

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// A repeat revoke reads "already revoked" only for a caller whose own listing
// shows the revoked row; anyone else keeps the server's uniform not found.
func TestServiceAccountRevokeAndDeleteConfirm(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	revoked, listable, shown := false, true, true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		notFound := func() {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"not found"}}`))
		}
		switch {
		case r.URL.Path == api.PathPrefix+"/meta":
			_ = jsonwire.Encode(w, apigen.Meta{ServerVersion: "fixture-current", ApiRevision: api.Revision})
		case r.URL.Path == api.PathPrefix+"/auth/whoami":
			name := "Dana Dev"
			_ = jsonwire.Encode(w, apigen.WhoAmI{Principal: apigen.Principal{Id: "usr_dana", Kind: "human", DisplayName: &name}})
		case r.Method == http.MethodGet:
			if !listable {
				notFound()
				return
			}
			c := apigen.MachineCredential{Id: "mcr_1"}
			if revoked && shown {
				c.RevokedAt = &at
			}
			_ = jsonwire.Encode(w, apigen.MachineCredentialList{Items: []apigen.MachineCredential{c}, Count: 1})
		case revoked && strings.HasSuffix(r.URL.Path, "/credentials/mcr_1"):
			notFound()
		case r.Method == http.MethodPost:
			_ = jsonwire.Encode(w, apigen.MintCredentialResult{})
		default:
			revoked = revoked || strings.HasSuffix(r.URL.Path, "/credentials/mcr_1")
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	st, stateDir := machineState(t, srv.URL, SPKIFingerprint(srv.Certificate()))
	if err := st.PutSession(SessionArtifact{Instance: "local", Origin: srv.URL, Token: "fixture-human", SessionID: "ses_fixture", Principal: "usr_fixture", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string) {
		ios, stdout, stderr := composeIO(stateDir, t.TempDir(), "", nil)
		code := Run(t.Context(), ios, append(args, "--instance", "local", "--org", "org_one", "--project", "prj_one"))
		return code, stdout.String() + stderr.String()
	}
	revoke := []string{"sa", "credential", "revoke", "--sa", "sa_1", "--id", "mcr_1"}
	for _, step := range []struct {
		name     string
		args     []string
		listable bool
		code     int
		want     string
	}{
		{"revoke", revoke, true, ExitOK, "revoked credential mcr_1"},
		{"repeat", revoke, true, ExitNotFound, "credential mcr_1 is already revoked (at 2026-01-02T03:04:05Z)"},
		{"repeat without sight", revoke, false, ExitNotFound, "not found"},
		{"delete", []string{"sa", "delete", "--id", "sa_1"}, true, ExitOK, "deleted service account sa_1"},
	} {
		listable = step.listable
		code, out := run(step.args...)
		if code != step.code || !strings.Contains(out, step.want) {
			t.Errorf("%s: exit %d, output %q; want exit %d with %q", step.name, code, out, step.code, step.want)
		}
		if !step.listable && strings.Contains(out, "already revoked") {
			t.Errorf("%s: told a caller who cannot list: %q", step.name, out)
		}
	}
	// The listing works but does not show the row revoked: not found stays.
	listable, shown = true, false
	if code, out := run(revoke...); code != ExitNotFound || strings.Contains(out, "already revoked") {
		t.Errorf("unshown: exit %d, output %q", code, out)
	}
	shown = true
	// Rotating away from a revoked credential must not claim both are live.
	code, out := run("sa", "credential", "rotate", "--sa", "sa_1", "--id", "mcr_1",
		"--output-file", filepath.Join(t.TempDir(), "token"))
	if code != ExitOK || !strings.Contains(out, "note: credential mcr_1 is already revoked") || strings.Contains(out, "both credentials are live") {
		t.Errorf("rotate: exit %d, output %q", code, out)
	}
	ios, stdout, stderr := composeIO(stateDir, t.TempDir(), "", nil)
	if code := Run(t.Context(), ios, []string{"whoami", "--instance", "local"}); code != ExitOK || !strings.Contains(stdout.String(), "usr_dana (Dana Dev)") {
		t.Errorf("whoami: exit %d, output %q %q", code, stdout, stderr)
	}
}

func TestGrantOriginNamesGranter(t *testing.T) {
	name := `Dana"),break-glass`
	table := grantTable(apigen.GrantList{Items: []apigen.Grant{
		{PrincipalId: "usr_dana", PrincipalName: &name, Origins: []apigen.GrantOrigin{{Kind: "structural", Subject: "x"}}},
		{PrincipalId: "usr_sam", Origins: []apigen.GrantOrigin{{Kind: "manual", Subject: "usr_dana"}, {Kind: "manual", Subject: "usr_gone"}}},
	}})
	if got, want := table.Rows[1][3], `manual(usr_dana "Dana\"),break-glass"),manual(usr_gone)`; got != want {
		t.Fatalf("origins = %q, want %q", got, want)
	}
}

// A display name is never resolved, only answered with the ids the caller's own
// listing shows under it.
func TestOffboardingReportSuggestsIDsForADisplayName(t *testing.T) {
	// The second namesake differs only by a character tables do not print.
	name, hidden, other := "Dana Dev", "Dana\u200b Dev", "Sam"
	orgListable := true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		notFound := func() {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"not found"}}`))
		}
		switch {
		case r.URL.Path == api.PathPrefix+"/meta":
			_ = jsonwire.Encode(w, apigen.Meta{ServerVersion: "fixture-current", ApiRevision: api.Revision})
		case r.URL.Path == api.PathPrefix+"/orgs/org_one/grants" && orgListable,
			r.URL.Path == api.PathPrefix+"/orgs/org_one/projects/prj_one/grants":
			_ = jsonwire.Encode(w, apigen.GrantList{Items: []apigen.Grant{
				{PrincipalId: "usr_a", PrincipalName: &name}, {PrincipalId: "usr_a", PrincipalName: &name},
				{PrincipalId: "usr_b", PrincipalName: &hidden}, {PrincipalId: "usr_c", PrincipalName: &other},
			}})
		default:
			notFound()
		}
	}))
	defer srv.Close()
	st, stateDir := machineState(t, srv.URL, SPKIFingerprint(srv.Certificate()))
	if err := st.PutSession(SessionArtifact{Instance: "local", Origin: srv.URL, Token: "fixture-human", SessionID: "ses_fixture", Principal: "usr_fixture", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	run := func(member string) (int, string) {
		ios, stdout, stderr := composeIO(stateDir, t.TempDir(), "", nil)
		code := Run(t.Context(), ios, []string{"personal", "offboarding-report", member, "--instance", "local", "--org", "org_one", "--project", "prj_one"})
		return code, stdout.String() + stderr.String()
	}
	for _, listable := range []bool{true, false} {
		orgListable = listable
		if code, out := run(name); code != ExitNotFound || !strings.Contains(out, `display name "Dana Dev": usr_a, usr_b`+"\n") {
			t.Errorf("org listable %v: exit %d, output %q", listable, code, out)
		}
	}
	if code, out := run("Nobody"); code != ExitNotFound || strings.Contains(out, "display name") {
		t.Errorf("unknown name: exit %d, output %q", code, out)
	}
}

// A report for someone else than the id asked for is refused.
func TestOffboardingReportRefusesAnotherSubjectForAnID(t *testing.T) {
	const asked = "prn_01989abc-def0-7123-8123-0000000000a1"
	const answered = "prn_01989abc-def0-7123-8123-0000000000b2"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == api.PathPrefix+"/meta" {
			_ = jsonwire.Encode(w, apigen.Meta{ServerVersion: "fixture-current", ApiRevision: api.Revision})
			return
		}
		_ = jsonwire.Encode(w, apigen.PersonalOffboardingReport{PrincipalId: answered, Received: []apigen.PersonalOffboardingReceipt{}, ServiceAccounts: []apigen.PersonalOffboardingServiceAccount{}, Limits: []string{}})
	}))
	defer srv.Close()
	st, stateDir := machineState(t, srv.URL, SPKIFingerprint(srv.Certificate()))
	if err := st.PutSession(SessionArtifact{Instance: "local", Origin: srv.URL, Token: "fixture-human", SessionID: "ses_fixture", Principal: "usr_fixture", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	ios, stdout, stderr := composeIO(stateDir, t.TempDir(), "", nil)
	code := Run(t.Context(), ios, []string{"personal", "offboarding-report", asked, "--instance", "local", "--org", "org_one", "--project", "prj_one"})
	if code != ExitRefused || stdout.Len() != 0 || !strings.Contains(stderr.String(), "answered for another account") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}
