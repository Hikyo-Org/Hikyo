package isolation

import (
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
// answer stays 401, so a spent allowance does not show that a token is live.
func TestAllowedNetworksPrecedeTheRefusalAllowance(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		rig := newFedRig(t, db)
		shape := oidctest.KubernetesShape("prod", "deployer", "uid-9f2c", "https://kubernetes.default.svc")
		rig.configureIssuer(t, domain.IssuerKubernetes, []string{shape.DefaultAudience})
		sa, _ := rig.bindShape(t, "wl-spent", shape, hikyoAudience)
		admin := service.LocalPrincipal(identAdmin)
		minted, err := rig.ident.MintCredential(t.Context(), admin, prjScope(), sa.ID, service.MintRequest{})
		if err != nil {
			t.Fatal(err)
		}
		federated, err := rig.idp.MintShape(shape, hikyoAudience, rig.clk.Now(), 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err := setNetworks(t, rig.ident, admin, sa.ID, true, "192.0.2.0/24"); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		budget := service.NewBudgetWithClock(func() time.Time { return now })
		for range service.BudgetMachineFetchPrincipalBurst {
			budget.ChargeMachineRefusal(string(sa.Principal))
		}
		handler := server.New(&server.API{Auth: authService(t, db), Delivery: rig.del, RequestBudget: budget}, nil)
		const path = api.PathPrefix + "/orgs/org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fee/projects/prj_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fdd/environments/env_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fcc/delivery"
		for kind, token := range map[string]string{"bearer": minted.Value, "federated": federated} {
			for address, want := range map[string]int{insideAddr: http.StatusTooManyRequests, outsideAddr: http.StatusUnauthorized} {
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
				r.RemoteAddr = address
				r.Header.Set("Authorization", "Bearer "+token)
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != want {
					t.Errorf("%s from %s = %d, want %d", kind, address, w.Code, want)
				}
			}
		}
	})
}
