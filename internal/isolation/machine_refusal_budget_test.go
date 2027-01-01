package isolation

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/oidctest"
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

// Allowed networks are checked before the allowance: from another network the
// answer stays 401, so a spent allowance does not show that a token is live. A
// federated token authenticates only in the project that binds it, so elsewhere
// its answer is 401 as well, whatever is left of the allowance.
func TestAllowedNetworksPrecedeTheRefusalAllowance(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		rig := newFedRig(t, db)
		seedSecondOrg(t, db)
		shape := oidctest.KubernetesShape("prod", "deployer", "uid-9f2c", "https://kubernetes.default.svc")
		rig.configureIssuer(t, domain.IssuerKubernetes, []string{shape.DefaultAudience})
		// The project with wire-shaped ids, so that a request can name it.
		admin, project := service.LocalPrincipal(scopeAdmin), scopeProject(scopeOrg, scopeProj)
		sa, _ := rig.bindShapeIn(t, admin, project, "wl-spent", shape, hikyoAudience)
		minted, err := rig.ident.MintCredential(t.Context(), admin, project, sa.ID, service.MintRequest{})
		if err != nil {
			t.Fatal(err)
		}
		federated, err := rig.idp.MintShape(shape, hikyoAudience, rig.clk.Now(), 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.ident.SetAllowedNetworks(t.Context(), admin, project, sa.ID, []string{"192.0.2.0/24"}, true); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		budget := service.NewBudgetWithClock(func() time.Time { return now })
		handler := server.New(&server.API{Auth: authService(t, db), Delivery: rig.del, RequestBudget: budget}, nil)
		own := fmt.Sprintf("%s/orgs/%s/projects/%s/environments/%s/delivery", api.PathPrefix, scopeOrg, scopeProj, scopeEnvID)
		const foreign = api.PathPrefix + "/orgs/org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fee/projects/prj_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fdd/environments/env_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fcc/delivery"
		check := func(name, token, path, address string, want int) {
			t.Helper()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			r.RemoteAddr = address
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != want {
				t.Errorf("%s = %d, want %d", name, w.Code, want)
			}
		}
		check("federated, foreign project, unspent", federated, foreign, insideAddr, http.StatusUnauthorized)
		for range service.BudgetMachineFetchPrincipalBurst {
			budget.ChargeMachineRefusal(string(sa.Principal))
		}
		check("bearer inside", minted.Value, foreign, insideAddr, http.StatusTooManyRequests)
		check("bearer outside", minted.Value, foreign, outsideAddr, http.StatusUnauthorized)
		check("federated inside", federated, own, insideAddr, http.StatusTooManyRequests)
		check("federated outside", federated, own, outsideAddr, http.StatusUnauthorized)
		check("federated, foreign project", federated, foreign, insideAddr, http.StatusUnauthorized)
	})
}
