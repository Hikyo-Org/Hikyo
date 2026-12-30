package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// A report asked for by display name stays not found and names the ids the
// caller's own listings show, without picking one.
func TestOffboardingReportSuggestsMemberIDs(t *testing.T) {
	dana, other := "Dana Dev", "Someone Else"
	const (
		invited = "prn_01920000-0000-7000-8000-000000000001"
		first   = "usr_01920000-0000-7000-8000-000000000002"
		machine = "mch_01920000-0000-7000-8000-000000000003"
		someone = "prn_01920000-0000-7000-8000-000000000004"
	)
	refuseProject, orgReads := false, 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == api.PathPrefix+"/meta":
			_ = jsonwire.Encode(w, apigen.Meta{ServerVersion: "fixture-current", ApiRevision: api.Revision})
		case r.URL.Path == api.PathPrefix+"/orgs/org_one/grants":
			orgReads++
			_ = jsonwire.Encode(w, apigen.GrantList{Items: []apigen.Grant{{PrincipalId: first, PrincipalName: &dana}}})
		case !refuseProject && strings.HasSuffix(r.URL.Path, "/projects/prj_one/grants"):
			_ = jsonwire.Encode(w, apigen.GrantList{Items: []apigen.Grant{
				{PrincipalId: invited, PrincipalName: &dana},
				{PrincipalId: invited, PrincipalName: &dana},
				{PrincipalId: someone, PrincipalName: &other},
				{PrincipalId: machine, PrincipalName: &dana},
				{PrincipalId: "prn_x; rm", PrincipalName: &dana},
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"not found"}}`))
		}
	}))
	defer srv.Close()
	st, stateDir := machineState(t, srv.URL, SPKIFingerprint(srv.Certificate()))
	if err := st.PutSession(SessionArtifact{Instance: "local", Origin: srv.URL, Token: "fixture-human", SessionID: "ses_fixture", Principal: "usr_fixture", ExpiresAt: "2030-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	ios, _, stderr := composeIO(stateDir, t.TempDir(), "", nil)
	code := Run(t.Context(), ios, []string{"personal", "offboarding-report", "dana dev", "--instance", "local", "--org", "org_one", "--project", "prj_one"})

	out := stderr.String()
	const target = " --instance local --org org_one --project prj_one\n"
	if code != ExitNotFound || strings.Count(out, "offboarding-report "+invited+target) != 1 ||
		strings.Count(out, "offboarding-report "+first+target) != 1 || strings.Count(out, "a member you can list") != 2 {
		t.Fatalf("code = %d, stderr = %q", code, out)
	}

	// A refused project listing is an audited denial: the organisation's is not
	// tried after it.
	refuseProject, orgReads = true, 0
	ios, _, stderr = composeIO(stateDir, t.TempDir(), "", nil)
	Run(t.Context(), ios, []string{"personal", "offboarding-report", "dana dev", "--instance", "local", "--org", "org_one", "--project", "prj_one"})
	if orgReads != 0 || strings.Contains(stderr.String(), "a member you can list") {
		t.Fatalf("org reads = %d, stderr = %q", orgReads, stderr.String())
	}

	// An id is not a display name: nothing is searched.
	refuseProject, orgReads = false, 0
	ios, _, _ = composeIO(stateDir, t.TempDir(), "", nil)
	Run(t.Context(), ios, []string{"personal", "offboarding-report", someone, "--instance", "local", "--org", "org_one", "--project", "prj_one"})
	if orgReads != 0 {
		t.Fatalf("org reads = %d", orgReads)
	}
}
