package isolation

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// The real network gate must admit the inventory read needed before TOTP
// enrolment. In-process service calls and mocked CLI responses miss this gate.
func TestEnrolmentGateCredentialInventory(t *testing.T) {
	t.Parallel()
	for _, artifact := range []service.Artifact{service.ArtifactCLI, service.ArtifactBrowser} {
		t.Run(string(artifact), func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				auth := authService(t, db)
				auth.SecondFactorRequired = true
				administrator := bootstrapAdmin(t, db, adminOpts{
					username: "inventory-admin", displayName: "Inventory Admin",
					password: "inventory ordinary passphrase", auth: auth,
				})
				login, err := auth.LocalLogin(t.Context(), "inventory-admin", administrator.password, artifact)
				if err != nil {
					t.Fatal(err)
				}
				srv := httptest.NewServer(server.New(&server.API{Auth: auth, Orgs: &service.Orgs{DB: db}, Admission: auth.Admission}, nil))
				t.Cleanup(srv.Close)
				get := func(path string) *http.Response {
					t.Helper()
					req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+api.PathPrefix+path, nil)
					if err != nil {
						t.Fatal(err)
					}
					if artifact == service.ArtifactBrowser {
						req.AddCookie(&http.Cookie{Name: "__Host-hikyo", Value: login.SessionToken})
					} else {
						req.Header.Set("Authorization", "Bearer "+login.SessionToken)
					}
					response, err := srv.Client().Do(req)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { response.Body.Close() })
					return response
				}
				response := get("/auth/totp")
				if response.StatusCode != http.StatusOK {
					t.Fatalf("gated credential inventory = %d, want 200", response.StatusCode)
				}
				var status apigen.TotpStatus
				if err := json.UnmarshalRead(response.Body, &status); err != nil {
					t.Fatal(err)
				}
				if !status.HasPassword || status.Confirmed || status.Pending || status.HasPasskey || status.CanReauthOidc || status.Establish != nil {
					t.Fatalf("password-only credential inventory = %+v", status)
				}
				if response := get("/me/profile"); response.StatusCode != http.StatusForbidden {
					t.Fatalf("gated ordinary account read = %d, want 403", response.StatusCode)
				}
				// #1853: an administrator's instance-scope operation gets the same
				// refusal, not a "not found" that hides why.
				if response := get("/orgs"); response.StatusCode != http.StatusForbidden {
					t.Fatalf("gated administrator org list = %d, want 403", response.StatusCode)
				}
				// Handlers that sort refusals by wire code must not answer the gate 500.
				reauth, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+api.PathPrefix+"/auth/reauth/totp",
					strings.NewReader(`{"environment_id":"env_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fcc","code":"123456"}`))
				if err != nil {
					t.Fatal(err)
				}
				reauth.Header.Set("Content-Type", "application/json")
				if artifact == service.ArtifactBrowser {
					reauth.AddCookie(&http.Cookie{Name: "__Host-hikyo", Value: login.SessionToken})
				} else {
					reauth.Header.Set("Authorization", "Bearer "+login.SessionToken)
				}
				reauthResponse, err := srv.Client().Do(reauth)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = reauthResponse.Body.Close() })
				// A browser request without its CSRF proof is refused earlier.
				if want := http.StatusForbidden; artifact == service.ArtifactCLI && reauthResponse.StatusCode != want || reauthResponse.StatusCode >= http.StatusInternalServerError {
					t.Fatalf("gated TOTP reauth = %d, want 403 for the CLI and never a 5xx", reauthResponse.StatusCode)
				}
				identity, err := auth.Identity(t.Context(), login.SessionToken)
				if err != nil || !identity.EnrolmentRequired {
					t.Fatalf("inventory lifted or revoked the enrolment gate: %+v, %v", identity, err)
				}
			})
		})
	}
}
