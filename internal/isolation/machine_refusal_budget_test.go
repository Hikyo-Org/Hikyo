package isolation

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Every refused machine request writes its own audit row, so the rate of those
// rows is bounded per principal, on every route and for every refusal shape
// (audit-model ADR, Denials).
func TestMachineRefusalsAreBoundedPerPrincipal(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e := newAccessWireEnv(t, db)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES (`+
			`'g_refusal_admin', '`+string(e.admin)+`', 'manage-identities', '`+e.org+`', '`+e.project+`', NULL, `+ts+`)`)
		execRaw(t, db, `INSERT INTO grant_origins (id, grant_id, kind, subject, created_at) VALUES (`+
			`'gor_refusal_admin', 'g_refusal_admin', 'manual', '`+string(e.admin)+`', `+ts+`)`)
		identities := &service.Identities{DB: db, Auth: e.auth}
		project := domain.Scope{Org: domain.OrgID(e.org), Project: domain.ProjectID(e.project)}
		mint := func(name string) (domain.PrincipalID, string) {
			account, err := identities.CreateServiceAccount(t.Context(), service.Bearer(e.token), project, name, domain.ClassWorkload)
			if err != nil {
				t.Fatal(err)
			}
			credential, err := identities.MintCredential(t.Context(), service.Bearer(e.token), project, account.ID, service.MintRequest{})
			if err != nil {
				t.Fatal(err)
			}
			return account.Principal, credential.Value
		}
		refused, refusedToken := mint("refused")
		granted, grantedToken := mint("granted")
		if _, err := (&service.Grants{DB: db, Auth: e.auth}).Create(t.Context(), service.Bearer(e.token), service.GrantSpec{
			Target: granted, Capability: domain.CapRead, Scope: domain.Scope{Org: project.Org, Project: project.Project, Env: domain.EnvID(e.env)},
		}); err != nil {
			t.Fatal(err)
		}

		now := time.Now()
		budget := service.NewBudgetWithClock(func() time.Time { return now })
		handler := server.New(&server.API{
			Auth: e.auth, Environments: &service.Environments{DB: db, Keyring: e.auth.Keyring},
			Delivery: &service.Delivery{DB: db, Keyring: e.auth.Keyring, Budget: budget}, RequestBudget: budget,
		}, nil)
		get := func(token, path string) *httptest.ResponseRecorder {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, api.PathPrefix+path, nil)
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}
		environment := "/orgs/" + e.org + "/projects/" + e.project + "/environments/" + e.env
		targets := []string{
			environment + "/delivery",
			"/orgs/org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0faa/projects/" + e.project + "/environments/" + e.env + "/delivery",
			"/orgs/" + e.org + "/projects/" + e.project + "/environments",
			"/auth/whoami",
		}
		rows := func() int64 {
			return queryInt(t, db, `SELECT (SELECT COUNT(*) FROM audit_tenant_events WHERE actor_id = '`+string(refused)+`') + `+
				`(SELECT COUNT(*) FROM audit_instance_events WHERE actor_id = '`+string(refused)+`')`)
		}

		for i := range service.BudgetMachineFetchPrincipalBurst {
			if got := get(refusedToken, targets[i%len(targets)]).Code; got != http.StatusNotFound {
				t.Fatalf("refused request %d = %d, want 404", i, got)
			}
		}
		if got := rows(); got != service.BudgetMachineFetchPrincipalBurst {
			t.Fatalf("audit rows = %d, want one per refusal (%d)", got, service.BudgetMachineFetchPrincipalBurst)
		}
		for _, target := range append(targets, environment) {
			response := get(refusedToken, target)
			if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" {
				t.Errorf("%s past the bound = %d, want 429 with Retry-After", target, response.Code)
			}
		}
		if got := rows(); got != service.BudgetMachineFetchPrincipalBurst {
			t.Errorf("audit rows past the bound = %d, want %d", got, service.BudgetMachineFetchPrincipalBurst)
		}

		// The bound belongs to the refused principal, not to the org it named.
		if got := get(grantedToken, environment).Code; got != http.StatusOK {
			t.Errorf("another principal in the addressed org = %d, want 200", got)
		}
		now = now.Add(2 * time.Second)
		if got := get(refusedToken, targets[0]).Code; got != http.StatusNotFound {
			t.Errorf("after the refill = %d, want 404", got)
		}
		if got := get(refusedToken, targets[0]).Code; got != http.StatusTooManyRequests {
			t.Errorf("second request after one refill = %d, want 429", got)
		}
	})
}
