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
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == api.PathPrefix+"/meta":
			_ = jsonwire.Encode(w, apigen.Meta{ServerVersion: "fixture-current", ApiRevision: api.Revision})
		case strings.HasSuffix(r.URL.Path, "/projects/prj_one/grants"):
			_ = jsonwire.Encode(w, apigen.GrantList{Items: []apigen.Grant{
				{PrincipalId: "usr_dana", PrincipalName: &dana},
				{PrincipalId: "usr_dana", PrincipalName: &dana},
				{PrincipalId: "usr_other", PrincipalName: &other},
				{PrincipalId: "sa_dana", PrincipalName: &dana},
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
	if code != ExitNotFound || strings.Count(out, "offboarding-report usr_dana") != 1 ||
		strings.Contains(out, "usr_other") || strings.Contains(out, "sa_dana") {
		t.Fatalf("code = %d, stderr = %q", code, out)
	}
}
