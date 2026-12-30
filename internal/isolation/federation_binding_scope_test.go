package isolation

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/oidctest"
	opclient "github.com/Hikyo-Org/hikyo/internal/operator/client"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// A federation binding belongs to the project of its service account
// (machine-identities ADR, amendment "bindings are unique per project"): the
// same external identity may be bound once in each project, and a token
// resolves only through the binding of the project the request names.

const (
	scopeOrg     = domain.OrgID("org_0198f000-0000-7000-8000-0000000000b1")
	scopeProj    = domain.ProjectID("prj_0198f000-0000-7000-8000-0000000000b2")
	scopeEnvID   = domain.EnvID("env_0198f000-0000-7000-8000-0000000000b3")
	scopeAdmin   = domain.PrincipalID("usr_scope_admin")
	scopeConfig  = "SECOND_ORG_URL"
	scopeContent = "postgres://second-org"
)

// seedSecondOrg adds an organization with wire-shaped ids, its own
// administrator and one published config value.
func seedSecondOrg(t *testing.T, db *store.DB) {
	t.Helper()
	for _, stmt := range []string{
		fmt.Sprintf(`INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('%s', 'second-org', TRUE, '{}', %s)`, scopeOrg, ts),
		fmt.Sprintf(`INSERT INTO projects (id, org_id, name, created_at) VALUES ('%s', '%s', 'second-project', %s)`, scopeProj, scopeOrg, ts),
		fmt.Sprintf(`INSERT INTO project_schema_revisions (org_id, project_id, revision) VALUES ('%s', '%s', 0)`, scopeOrg, scopeProj),
		fmt.Sprintf(`INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('%s', '%s', '%s', 'dev', '', %s, 0)`, scopeEnvID, scopeOrg, scopeProj, ts),
		fmt.Sprintf(`INSERT INTO keys (id, org_id, project_id, name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, group_id, created_at)
		 VALUES ('key_scope_url', '%s', '%s', '%s', '', 'config', '', FALSE, '', '{"rule":{"type":"string"}}', 'none', 'none', NULL, %s)`, scopeOrg, scopeProj, scopeConfig, ts),
		fmt.Sprintf(`INSERT INTO principals (id, kind, created_at) VALUES ('%s', 'human', %s)`, scopeAdmin, ts),
	} {
		execRaw(t, db, stmt)
	}
	for i, capability := range []string{"manage-identities", "manage-members", "read", "edit", "publish"} {
		execRaw(t, db, fmt.Sprintf(
			`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_scope_%d', '%s', '%s', '%s', '%s', NULL, %s)`,
			i, scopeAdmin, capability, scopeOrg, scopeProj, ts))
	}
	seedOrigins(t, db)

	actor, scope := service.LocalPrincipal(scopeAdmin), scopeEnv(scopeOrg, scopeProj, scopeEnvID)
	staged, err := valueSvc(t, db).Set(t.Context(), actor, scope, scopeConfig, scopeContent, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := revisionSvc(t, db).PublishPlanned(t.Context(), actor, scope,
		service.PublishRequest{VersionIDs: []string{staged.VersionID}}); err != nil {
		t.Fatal(err)
	}
}

// secondOrgAccount creates a service account in the second organization that may
// read its environment.
func secondOrgAccount(t *testing.T, r *fedRig) service.ServiceAccountView {
	t.Helper()
	sa, err := r.ident.CreateServiceAccount(t.Context(), service.LocalPrincipal(scopeAdmin),
		scopeProject(scopeOrg, scopeProj), "second-workload", domain.ClassWorkload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := grantSvcWithAuth(r.db).Create(t.Context(), service.LocalPrincipal(scopeAdmin), service.GrantSpec{
		Target: sa.Principal, Capability: domain.CapRead, Scope: scopeEnv(scopeOrg, scopeProj, scopeEnvID),
	}); err != nil {
		t.Fatal(err)
	}
	return sa
}

// deliveredValues maps the plaintext a fetch handed to its caller.
func deliveredValues(res service.FetchResult) map[string]string {
	out := map[string]string{}
	for _, k := range res.Keys {
		if k.Value != nil {
			out[k.Name] = *k.Value
		}
	}
	return out
}

// refusalsNaming counts the federated refusals recorded for a request that
// named scope.
func refusalsNaming(t *testing.T, db *store.DB, scope domain.Scope) int64 {
	t.Helper()
	return queryInt(t, db, fmt.Sprintf(
		`SELECT COUNT(*) FROM audit_instance_events WHERE type = 'identity.federation_refused'
		 AND payload LIKE '%%"claimed_org":"%s"%%' AND payload LIKE '%%"claimed_project":"%s"%%'`, scope.Org, scope.Project))
}

func TestFederationBindingAcrossOrganizations(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newFedRig(t, db)
		seedSecondOrg(t, db)
		shape := oidctest.GitHubActionsShape("acme/service", 4242, 77, "refs/heads/main", "push")
		r.configureIssuer(t, domain.IssuerGitHubActions, []string{shape.DefaultAudience})
		firstSA, _ := r.bindShape(t, "first-workload", shape, hikyoAudience)
		secondSA := secondOrgAccount(t, r)
		firstScope, secondScope := scopeEnv(orgA, prjA1, envA1), scopeEnv(scopeOrg, scopeProj, scopeEnvID)

		srv := httptest.NewTLSServer(server.New(&server.API{Auth: authService(t, db), Federation: r.fed, Delivery: r.del}, nil))
		defer srv.Close()
		session := seedSessionFactors(t, db, scopeAdmin, `["password","totp"]`)
		// bind creates a binding for the second organization's account over HTTP.
		bind := func(s oidctest.Shape) (int, apigen.FederatedBinding) {
			t.Helper()
			pins := make([]map[string]any, 0, len(s.Pinned))
			for claim, value := range s.Pinned {
				pins = append(pins, map[string]any{"claim": claim, "string_value": value})
			}
			issuer := r.idp.Issuer()
			raw, err := json.Marshal(map[string]any{
				"issuer": issuer, "subject": s.Subject, "audience": hikyoAudience, "required_claims": pins,
			})
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fmt.Sprintf("%s%s/orgs/%s/projects/%s/service-accounts/%s/bindings",
				srv.URL, api.PathPrefix, scopeOrg, scopeProj, secondSA.ID), bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+session)
			req.Header.Set("Content-Type", "application/json")
			res, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			var out apigen.FederatedBinding
			if res.StatusCode == http.StatusCreated {
				if err := json.UnmarshalRead(res.Body, &out); err != nil {
					t.Fatal(err)
				}
			}
			return res.StatusCode, out
		}
		// operatorFetch is the operator's own client against the real handler.
		operatorFetch := func(token string, scope domain.Scope) (opclient.Outcome, error) {
			t.Helper()
			c, err := opclient.NewClient(srv.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), "test")
			if err != nil {
				t.Fatal(err)
			}
			_, outcome, err := c.Fetch(t.Context(), opclient.FetchRequest{
				Org: string(scope.Org), Project: string(scope.Project), Environment: string(scope.Env), Bearer: token,
			})
			return outcome, err
		}
		token, err := r.idp.MintShape(shape, hikyoAudience, r.clk.Now(), 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}

		// The identity is bound in the first organization only, so it is unbound in
		// the second one. The operator keeps the delivered Secret on this answer.
		if outcome, err := operatorFetch(token, secondScope); outcome != opclient.OutcomeFetchFailed || !errors.Is(err, opclient.ErrUnauthorized) {
			t.Fatalf("fetch where the identity is unbound = %v, %v, want the retained 401", outcome, err)
		}
		if n := refusalsNaming(t, db, secondScope); n != 1 {
			t.Errorf("%d refusals name the second organization, want 1", n)
		}
		if n := queryInt(t, db, fmt.Sprintf("SELECT COUNT(*) FROM audit_tenant_events WHERE org_id = '%s' AND actor_id = '%s'",
			scopeOrg, firstSA.Principal)); n != 0 {
			t.Errorf("second organization's trail has %d events by the first one's account", n)
		}

		// Every operation that takes a federated token refuses it the same way.
		// The budget's entry check resolves the caller too, so it is wired here.
		r.del.Budget = service.NewBudget()
		now := r.clk.Now()
		report := dtReport(1, 1, now)
		offline := []service.OfflineRecord{{
			RecordID: "offline-001", KeyID: "key_scope_url", KeyName: scopeConfig, Classification: "config",
			OccurredAt: now.Add(-time.Minute), CredentialID: "mcr_none",
			Generation: "v1-0123456789abcdef0123456789abcdef", ServedFrom: now.Add(-time.Hour),
		}}
		for name, call := range map[string]func() error{
			"offline records": func() error {
				_, err := r.del.ReconcileOfflineRecords(t.Context(), token, secondScope, offline)
				return err
			},
			"target report": func() error { return r.del.ReportTarget(t.Context(), token, secondScope, report) },
			"target tombstone": func() error {
				return r.del.TombstoneTarget(t.Context(), token, secondScope,
					service.DeliveryTargetKey{ClusterID: report.Target.ClusterID, InstanceUID: report.Target.InstanceUID, UID: report.Target.UID})
			},
			"oversize report": func() error { return r.del.RefuseOversizeReport(t.Context(), token, secondScope) },
			"file target report": func() error {
				return r.del.ReportFileTarget(t.Context(), token, secondScope, "ftg_none",
					service.FileTargetReport{State: service.FileTargetApplied, Generation: 1, ReportedAt: now})
			},
		} {
			before := refusalsNaming(t, db, secondScope)
			if err := call(); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Errorf("%s = %v, want the uniform refusal", name, err)
			}
			if n := refusalsNaming(t, db, secondScope); n != before+1 {
				t.Errorf("%s recorded %d refusals, want 1", name, n-before)
			}
		}

		// The second organization binds the same identity for itself.
		status, secondBinding := bind(shape)
		if status != http.StatusCreated {
			t.Fatalf("bind the identity in a second organization = %d, want 201", status)
		}
		// One token, two projects: each request gets that project's own account.
		first, err := r.del.Fetch(t.Context(), token, firstScope, "", service.FetchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := deliveredValues(first); got["DATABASE_URL"] != "postgres://dev" || got[scopeConfig] != "" {
			t.Errorf("delivered in the first organization = %v", got)
		}
		second, err := r.del.Fetch(t.Context(), token, secondScope, "", service.FetchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := deliveredValues(second); got[scopeConfig] != scopeContent || len(got) != 1 {
			t.Errorf("delivered in the second organization = %v", got)
		}
		if n := queryInt(t, db, fmt.Sprintf("SELECT COUNT(*) FROM audit_tenant_events WHERE org_id = '%s' AND type = 'identity.delivery_fetched' AND actor_id = '%s'",
			scopeOrg, secondSA.Principal)); n != 1 {
			t.Errorf("second organization's trail has %d fetches by its own account, want 1", n)
		}
		// The account may not report here, so this is the uniform 404 of a caller
		// that did authenticate.
		if err := r.del.RefuseOversizeReport(t.Context(), token, secondScope); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("oversize report where the identity is bound = %v, want the uniform nonexistent answer", err)
		}
		// These records are not real, so the refusal is about them and no longer
		// about the caller.
		if _, err := r.del.ReconcileOfflineRecords(t.Context(), token, secondScope, offline); !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("offline records where the identity is bound = %v, want a refusal of the records", err)
		}
		// Inside a project where the identity is bound, a missing environment stays
		// the uniform 404 that withdraws delivered values.
		if outcome, err := operatorFetch(token, scopeEnv(scopeOrg, scopeProj, "env_0198f000-0000-7000-8000-0000000000ff")); outcome != opclient.OutcomeScrub {
			t.Errorf("missing environment in the bound project = %v, %v, want the authoritative refusal", outcome, err)
		}

		// Revoking one binding leaves the other alone, in both directions of trust:
		// the revoked project does not fall back to the live binding elsewhere.
		if err := r.ident.RevokeCredential(t.Context(), service.LocalPrincipal(scopeAdmin),
			scopeProject(scopeOrg, scopeProj), secondSA.ID, string(secondBinding.Credential.Id)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.del.Fetch(t.Context(), token, secondScope, "", service.FetchOptions{}); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Errorf("fetch after the project's own binding is revoked = %v, want the uniform refusal", err)
		}
		if _, err := r.del.Fetch(t.Context(), token, firstScope, "", service.FetchOptions{}); err != nil {
			t.Errorf("the first organization's fetch broke: %v", err)
		}

		// A project's own pins decide there, even where another project's match.
		other := oidctest.GitHubActionsShape("acme/service", 9999, 77, "refs/heads/main", "push")
		if status, _ := bind(other); status != http.StatusCreated {
			t.Fatalf("bind with other pins = %d, want 201", status)
		}
		if _, err := r.del.Fetch(t.Context(), token, secondScope, "", service.FetchOptions{}); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Errorf("token outside the project's pins = %v, want the uniform refusal", err)
		}

		// One project's network list decides only there. These direct calls carry no
		// address, so any list refuses them.
		if _, err := r.ident.SetAllowedNetworks(t.Context(), service.LocalPrincipal(identAdmin), prjScope(), firstSA.ID,
			[]string{"198.51.100.0/24"}, true); err != nil {
			t.Fatal(err)
		}
		otherToken, err := r.idp.MintShape(other, hikyoAudience, r.clk.Now(), 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.del.Fetch(t.Context(), otherToken, secondScope, "", service.FetchOptions{}); err != nil {
			t.Errorf("the first project's list refused the second project's caller: %v", err)
		}
		if _, err := r.del.Fetch(t.Context(), token, secondScope, "", service.FetchOptions{}); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Errorf("token outside the project's pins = %v, want the uniform refusal", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM network_refusals"); n != 0 {
			t.Errorf("requests naming the second project left %d network refusals, want 0", n)
		}
		if _, err := r.del.Fetch(t.Context(), token, firstScope, "", service.FetchOptions{}); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Errorf("fetch outside the first project's list = %v, want the uniform refusal", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM network_refusals"); n != 1 {
			t.Errorf("the first project has %d network refusals, want 1", n)
		}
	})
}

// TestFederationBindingAcrossProjects: two projects of one organization are as
// separate as two organizations, and one project still holds one live binding
// for an identity.
func TestFederationBindingAcrossProjects(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newFedRig(t, db)
		shape := oidctest.GitHubActionsShape("acme/service", 4242, 77, "refs/heads/main", "push")
		r.configureIssuer(t, domain.IssuerGitHubActions, []string{shape.DefaultAudience})
		r.bindShape(t, "first-workload", shape, hikyoAudience)
		execRaw(t, db, fmt.Sprintf(
			`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_scope_sibling', '%s', 'manage-identities', '%s', '%s', NULL, %s)`,
			identAdmin, orgA, prjA2, ts))
		admin, sibling := service.LocalPrincipal(identAdmin), scopeProject(orgA, prjA2)
		token, err := r.idp.MintShape(shape, hikyoAudience, r.clk.Now(), 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		fetch := func() error {
			_, err := r.del.Fetch(t.Context(), token, scopeEnv(orgA, prjA2, "env_missing"), "", service.FetchOptions{})
			return err
		}
		if err := fetch(); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("fetch in a sibling project without a binding = %v, want the uniform refusal", err)
		}
		request := service.BindingRequest{
			Issuer: r.idp.Issuer(), Subject: shape.Subject, Audience: hikyoAudience, RequiredClaims: pinsOf(t, shape),
		}
		for i, name := range []string{"sibling-workload", "sibling-duplicate"} {
			sa, err := r.ident.CreateServiceAccount(t.Context(), admin, sibling, name, domain.ClassWorkload)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.fed.CreateBinding(t.Context(), admin, sibling, sa.ID, request); (i == 0 && err != nil) || (i == 1 && !errors.Is(err, domain.ErrConflict)) {
				t.Fatalf("binding %d in the sibling project = %v, want one acceptance and one conflict", i+1, err)
			}
		}
		if err := fetch(); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("fetch in the bound sibling project = %v, want its own account to be asked", err)
		}
	})
}

// TestFederationExpiredBindingKeepsPair: the live-row index tests revocation, not
// expiry, so an expired binding holds its pair until someone revokes it, but only
// in its own project.
func TestFederationExpiredBindingKeepsPair(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newFedRig(t, db)
		seedSecondOrg(t, db)
		shape := oidctest.GitHubActionsShape("acme/service", 4242, 77, "refs/heads/main", "push")
		r.configureIssuer(t, domain.IssuerGitHubActions, []string{shape.DefaultAudience})
		admin := service.LocalPrincipal(identAdmin)
		firstSA, err := r.ident.CreateServiceAccount(t.Context(), admin, prjScope(), "first-workload", domain.ClassWorkload)
		if err != nil {
			t.Fatal(err)
		}
		request := service.BindingRequest{
			Issuer: r.idp.Issuer(), Subject: shape.Subject, Audience: hikyoAudience,
			RequiredClaims: pinsOf(t, shape), Lifetime: time.Hour,
		}
		first, err := r.fed.CreateBinding(t.Context(), admin, prjScope(), firstSA.ID, request)
		if err != nil {
			t.Fatal(err)
		}
		secondSA := secondOrgAccount(t, r)
		r.clk.advance(2 * time.Hour)
		if !first.ExpiresAt.Before(r.clk.Now()) {
			t.Fatalf("binding expires at %v, want before %v", first.ExpiresAt, r.clk.Now())
		}
		if _, err := r.fed.CreateBinding(t.Context(), service.LocalPrincipal(scopeAdmin),
			scopeProject(scopeOrg, scopeProj), secondSA.ID, request); err != nil {
			t.Fatalf("bind in another project = %v, want acceptance", err)
		}
		if _, err := r.fed.CreateBinding(t.Context(), admin, prjScope(), firstSA.ID, request); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("bind again in the project of the expired binding = %v, want a conflict", err)
		}
		if err := r.ident.RevokeCredential(t.Context(), admin, prjScope(), firstSA.ID, first.CredentialID); err != nil {
			t.Fatal(err)
		}
		if _, err := r.fed.CreateBinding(t.Context(), admin, prjScope(), firstSA.ID, request); err != nil {
			t.Fatalf("bind after the expired binding is revoked = %v, want acceptance", err)
		}
	})
}

// TestFederatedCallerNeedsTheBindingsScope: only the full org and project of a
// binding resolve it, whatever the claim check answers.
func TestFederatedCallerNeedsTheBindingsScope(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newFedRig(t, db)
		seedSecondOrg(t, db)
		shape := oidctest.GitHubActionsShape("acme/service", 4242, 77, "refs/heads/main", "push")
		issuer := r.configureIssuer(t, domain.IssuerGitHubActions, []string{shape.DefaultAudience})
		r.bindShape(t, "first-workload", shape, hikyoAudience)
		accept := func(authz.FederationIssuer, authz.Binding) error { return nil }
		for _, tc := range []struct {
			name  string
			scope domain.Scope
			want  error
		}{
			{"its own project", prjScope(), nil},
			{"no scope", domain.Scope{}, domain.ErrUnauthenticated},
			{"no project", domain.Scope{Org: orgA}, domain.ErrUnauthenticated},
			{"no org", domain.Scope{Project: prjA1}, domain.ErrUnauthenticated},
			{"a project of another org", domain.Scope{Org: orgA, Project: scopeProj}, domain.ErrUnauthenticated},
			{"its project under another org", domain.Scope{Org: scopeOrg, Project: prjA1}, domain.ErrUnauthenticated},
		} {
			err := tx.Read(t.Context(), db, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
				_, err := az.AuthenticateFederated(ctx, tc.scope, issuer.ID, shape.Subject, accept, r.clk.Now())
				return err
			})
			if !errors.Is(err, tc.want) {
				t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
			}
		}
	})
}
