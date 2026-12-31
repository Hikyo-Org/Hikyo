package isolation

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/mcpserver"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

const mcpCanaryPlaintext = "CANARY-PLAINTEXT-9Z-do-not-disclose"

func setupMCPHandler(t *testing.T, sealer mcpserver.CursorSealer, services mcpserver.ProductionServices) http.Handler {
	t.Helper()
	registry := mcpserver.NewRegistry()
	if err := mcpserver.RegisterProductionTools(registry, services); err != nil {
		t.Fatalf("register tools: %v", err)
	}
	handler, err := mcpserver.New(mcpserver.Options{
		Registry:       registry,
		ExternalOrigin: "https://hikyo.example.com",
		Version:        "mcp-e2e",
		CursorSealer:   sealer,
	})
	if err != nil {
		t.Fatalf("new mcp handler: %v", err)
	}
	return handler
}

// mcpCall drives one tools/call over the stateless JSON transport.
func mcpCall(t *testing.T, handler http.Handler, token, tool, arguments string) *httptest.ResponseRecorder {
	t.Helper()
	return mcpRequest(t, handler, token, "tools/call", tool, arguments, mcpserver.ProtocolVersion)
}

func mcpRequest(t *testing.T, handler http.Handler, token, method, tool, arguments, version string) *httptest.ResponseRecorder {
	t.Helper()
	return mcpRequestWithContext(t, context.Background(), handler, token, method, tool, arguments, version)
}

// mcpRequestWithContext is mcpRequest under a caller-owned request context, so
// a test can cancel a tools/call in flight.
func mcpRequestWithContext(t *testing.T, ctx context.Context, handler http.Handler, token, method, tool, arguments, version string) *httptest.ResponseRecorder {
	t.Helper()
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"` + mcpserver.ProtocolVersion + `","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"e2e","version":"1"}}`
	if version != mcpserver.ProtocolVersion {
		meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"` + version + `","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"e2e","version":"1"}}`
	}
	params := meta
	if method == "tools/call" {
		params = `"name":"` + tool + `","arguments":` + arguments + `,` + meta
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":{` + params + `}}`
	req := httptest.NewRequest(http.MethodPost, "https://hikyo.example.com"+mcpserver.Path, bytes.NewReader([]byte(body))).WithContext(ctx)
	req.Host = "hikyo.example.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", version)
	req.Header.Set("Mcp-Method", method)
	if method == "tools/call" {
		req.Header.Set("Mcp-Name", tool)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertMCPNoCanary(t *testing.T, surface string, body []byte) {
	t.Helper()
	if bytes.Contains(body, []byte(mcpCanaryPlaintext)) {
		t.Fatalf("secret canary leaked through %s: %q", surface, body)
	}
}

type mcpOperationalHealth struct{}

func (mcpOperationalHealth) OperationalHealth(context.Context) (service.PruneHealth, error) {
	return service.PruneHealth{}, nil
}

func mustCreateKey(t *testing.T, keys *service.Keys, scope domain.Scope, name string, classification schema.Classification) {
	t.Helper()
	spec := service.KeySpec{
		Name: name, Classification: string(classification),
		Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}},
		Presence:    schema.DefaultPresenceRules(),
	}
	if _, err := keys.Create(t.Context(), service.LocalPrincipal(custodian), scope, spec, nil); err != nil {
		t.Fatalf("create key %s: %v", name, err)
	}
}

type machineCredential struct {
	Principal    domain.PrincipalID
	AccountID    string
	CredentialID string
	token        string
}

// mintWorkload creates a workload service account and mints one credential for
// it. custodian is granted machine-identity administration so it can act.
func mintWorkload(t *testing.T, db *store.DB, auth *service.Auth, scope domain.Scope, name string) machineCredential {
	t.Helper()
	identities := &service.Identities{DB: db, Auth: auth}
	sa, err := identities.CreateServiceAccount(t.Context(), service.LocalPrincipal(custodian), scope, name, domain.ClassWorkload)
	if err != nil {
		t.Fatalf("create service account %s: %v", name, err)
	}
	minted, err := identities.MintCredential(t.Context(), service.LocalPrincipal(custodian), scope, sa.ID, service.MintRequest{})
	if err != nil {
		t.Fatalf("mint credential %s: %v", name, err)
	}
	return machineCredential{
		Principal: sa.Principal, AccountID: sa.ID,
		CredentialID: minted.Credential.ID, token: minted.Value,
	}
}

// Project-level MCP listing requires automation. Workload grants remain
// environment-scoped; raw SQL must not invent a wider workload permission.
func mintMCPAutomation(t *testing.T, db *store.DB, auth *service.Auth, scope domain.Scope, name string, read bool) machineCredential {
	t.Helper()
	identities := &service.Identities{DB: db, Auth: auth}
	sa, err := identities.CreateServiceAccount(t.Context(), service.LocalPrincipal(custodian), scope, name, domain.ClassAutomation)
	if err != nil {
		t.Fatal(err)
	}
	if read {
		grants := &service.Grants{DB: db, Auth: auth}
		if _, err := grants.Create(t.Context(), service.LocalPrincipal(domain.PrincipalID("usr_orgadmin")), service.GrantSpec{
			Target: sa.Principal, Capability: domain.CapRead, Scope: scope,
		}); err != nil {
			t.Fatal(err)
		}
	}
	minted, err := identities.MintCredential(t.Context(), service.LocalPrincipal(custodian), scope, sa.ID, service.MintRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return machineCredential{Principal: sa.Principal, AccountID: sa.ID, CredentialID: minted.Credential.ID, token: minted.Value}
}

// mintExpiredMCPAutomation mints a granted automation credential whose finite
// lifetime already elapsed: the identities clock is moved into the past, so
// the row is ordinary and live-shaped except for its expiry.
func mintExpiredMCPAutomation(t *testing.T, db *store.DB, auth *service.Auth, scope domain.Scope, name string) machineCredential {
	t.Helper()
	identities := &service.Identities{DB: db, Auth: auth, Now: func() time.Time { return time.Now().UTC().Add(-2 * time.Hour) }}
	sa, err := identities.CreateServiceAccount(t.Context(), service.LocalPrincipal(custodian), scope, name, domain.ClassAutomation)
	if err != nil {
		t.Fatal(err)
	}
	grants := &service.Grants{DB: db, Auth: auth}
	if _, err := grants.Create(t.Context(), service.LocalPrincipal(domain.PrincipalID("usr_orgadmin")), service.GrantSpec{
		Target: sa.Principal, Capability: domain.CapRead, Scope: scope,
	}); err != nil {
		t.Fatal(err)
	}
	minted, err := identities.MintCredential(t.Context(), service.LocalPrincipal(custodian), scope, sa.ID, service.MintRequest{Lifetime: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return machineCredential{Principal: sa.Principal, AccountID: sa.ID, CredentialID: minted.Credential.ID, token: minted.Value}
}

func extractNextCursor(t *testing.T, body []byte) string {
	t.Helper()
	var response struct {
		Result struct {
			StructuredContent struct {
				NextCursor string `json:"next_cursor"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode tool response: %v: %s", err, body)
	}
	return response.Result.StructuredContent.NextCursor
}

func TestMCPToolsEndToEndCanaryAndDenial(t *testing.T) {
	for _, codex := range []bool{false, true} {
		name := "modern"
		if codex {
			name = "codex"
		}
		t.Run(name, func(t *testing.T) { runTestMCPToolsEndToEndCanaryAndDenial(t, codex) })
	}
}

func runTestMCPToolsEndToEndCanaryAndDenial(t *testing.T, codex bool) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		kr := probeKeyring(t, db)
		auth := authService(t, db)
		keys := &service.Keys{DB: db, Keyring: kr}
		values := &service.Values{DB: db, Keyring: kr, Auth: auth}
		revisions := &service.Revisions{DB: db, Keyring: kr, Auth: auth}
		environments := &service.Environments{DB: db, Keyring: kr}

		projectScope := scopeProject(orgA, prjA1)
		envScope := scopeEnv(orgA, prjA1, envA1)

		// custodian gains machine-identity administration so it can mint the
		// service accounts the MCP transport authenticates.
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES (`+
			`'g_cu_mid', 'usr_custodian', 'manage-identities', 'org_a', NULL, NULL, `+ts+`)`)

		// Seed a secret canary and a config value, then publish both.
		mustCreateKey(t, keys, projectScope, "CANARY_SECRET", schema.Secret)
		mustCreateKey(t, keys, projectScope, "PUBLIC_CFG", schema.Config)
		secretStaged, err := values.Set(ctx, service.LocalPrincipal(custodian), envScope, "CANARY_SECRET", mcpCanaryPlaintext, nil)
		if err != nil {
			t.Fatalf("stage secret: %v", err)
		}
		cfgStaged, err := values.Set(ctx, service.LocalPrincipal(custodian), envScope, "PUBLIC_CFG", "public-config-value", nil)
		if err != nil {
			t.Fatalf("stage config: %v", err)
		}
		if _, err := revisions.PublishPlanned(ctx, service.LocalPrincipal(custodian), envScope,
			service.PublishRequest{VersionIDs: []string{secretStaged.VersionID, cfgStaged.VersionID}}); err != nil {
			t.Fatalf("publish: %v", err)
		}

		// Both identities use a supported project-scoped class. Only one
		// receives read, through the same grant writer operators use.
		granted := mintMCPAutomation(t, db, auth, projectScope, "mcp-granted", true)
		ungranted := mintMCPAutomation(t, db, auth, projectScope, "mcp-ungranted", false)
		workload := mintWorkload(t, db, auth, projectScope, "mcp-workload")
		if _, err := (&service.Grants{DB: db, Auth: auth}).Create(ctx,
			service.LocalPrincipal(domain.PrincipalID("usr_orgadmin")),
			service.GrantSpec{Target: workload.Principal, Capability: domain.CapRead, Scope: projectScope}); !errors.Is(err, service.ErrMachineScope) {
			t.Fatal("workload unexpectedly accepted project-level MCP listing authority")
		}

		sealer, err := kr.MCPCursorSealer()
		if err != nil {
			t.Fatal(err)
		}
		services := mcpserver.ProductionServices{
			Admission:   &service.MCPAdmission{DB: db},
			Definitions: keys, Environments: environments, Configuration: values,
			Pending: revisions, Revisions: revisions,
		}
		mcpHandler := mcpProfile(setupMCPHandler(t, sealer, services), codex)
		var logs bytes.Buffer
		metrics := server.NewMetrics(nil)
		handler := server.NewPublic(&server.API{
			Metrics: metrics,
			Log:     slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		}, nil, server.PublicOptions{ExternalOrigin: "https://hikyo.example.com", MCP: mcpHandler})

		// Static discovery/catalog, input schemas, and protocol errors are part of
		// the model-context boundary too. The schemas expose ids, page_size, and
		// cursor only; no value, reveal, secret, or token argument exists.
		catalog := mcpRequest(t, handler, "", "tools/list", "", "", mcpserver.ProtocolVersion)
		assertMCPNoCanary(t, "static tool catalog", catalog.Body.Bytes())
		var catalogBody struct {
			Result struct {
				Tools []struct {
					InputSchema struct {
						Properties map[string]jsontext.Value `json:"properties"`
					} `json:"inputSchema"`
				} `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(catalog.Body.Bytes(), &catalogBody); err != nil {
			t.Fatalf("decode catalog: %v", err)
		}
		for _, tool := range catalogBody.Result.Tools {
			for _, forbidden := range []string{"value", "reveal", "secret", "token"} {
				if _, present := tool.InputSchema.Properties[forbidden]; present {
					t.Fatalf("static tool catalog exposes forbidden argument %q", forbidden)
				}
			}
		}
		protocolError := mcpRequest(t, handler, "", "tools/list", "", "", "2025-03-26")
		assertMCPNoCanary(t, "protocol error", protocolError.Body.Bytes())

		// Inspect discloses the config plaintext but never the secret plaintext.
		inspect := mcpCall(t, handler, granted.token, mcpserver.ToolInspectConfiguration,
			`{"org_id":"org_a","project_id":"prj_a1","environment_id":"env_a1","page_size":100}`)
		if inspect.Code != http.StatusOK {
			t.Fatalf("inspect = %d %q", inspect.Code, inspect.Body.String())
		}
		inspectBody := inspect.Body.String()
		assertMCPNoCanary(t, "inspect", inspect.Body.Bytes())
		if !strings.Contains(inspectBody, "public-config-value") {
			t.Fatalf("config plaintext missing from inspect: %q", inspectBody)
		}

		// Every other authorized tool is canary-free too.
		for _, tc := range []struct{ tool, args string }{
			{mcpserver.ToolListDefinitions, `{"org_id":"org_a","project_id":"prj_a1","page_size":100}`},
			{mcpserver.ToolListEnvironments, `{"org_id":"org_a","project_id":"prj_a1","page_size":100}`},
			{mcpserver.ToolListPendingChanges, `{"org_id":"org_a","project_id":"prj_a1","environment_id":"env_a1","page_size":100}`},
			{mcpserver.ToolListRevisions, `{"org_id":"org_a","project_id":"prj_a1","environment_id":"env_a1","page_size":100}`},
		} {
			rec := mcpCall(t, handler, granted.token, tc.tool, tc.args)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s = %d %q", tc.tool, rec.Code, rec.Body.String())
			}
			assertMCPNoCanary(t, tc.tool, rec.Body.Bytes())
		}

		// mcp.read (#1825): each of the five successful calls leaves exactly one
		// row with its tool and key count, and no value.
		for tool, keys := range map[string]int{
			mcpserver.ToolInspectConfiguration: 3, mcpserver.ToolListDefinitions: 3,
			mcpserver.ToolListEnvironments: 0, mcpserver.ToolListPendingChanges: 0, mcpserver.ToolListRevisions: 2,
		} {
			var row struct {
				Tool     string `json:"tool"`
				KeyCount int    `json:"key_count"`
			}
			payload := queryStrings(t, db, `SELECT CAST(payload AS TEXT) FROM audit_tenant_events WHERE type = 'mcp.read' AND origin = 'mcp' AND actor_id = '`+string(granted.Principal)+`' AND CAST(payload AS TEXT) LIKE '%`+tool+`%'`)
			if err := json.Unmarshal([]byte(payload), &row); err != nil || row.Tool != tool || row.KeyCount != keys {
				t.Fatalf("mcp.read for %s = %q (%v), want key_count %d", tool, payload, err, keys)
			}
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'mcp.read' AND CAST(payload AS TEXT) LIKE '%public-config-value%'`); n != 0 {
			t.Fatal("mcp.read carries a value")
		}

		// Read on one environment reaches the two project metadata tools through
		// navigation, so their audit rows are written for that caller too.
		narrow := mintMCPAutomation(t, db, auth, projectScope, "mcp-narrow", false)
		if _, err := (&service.Grants{DB: db, Auth: auth}).Create(ctx, service.LocalPrincipal(domain.PrincipalID("usr_orgadmin")),
			service.GrantSpec{Target: narrow.Principal, Capability: domain.CapRead, Scope: envScope}); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{mcpserver.ToolListDefinitions, mcpserver.ToolListEnvironments} {
			rec := mcpCall(t, handler, narrow.token, tool, `{"org_id":"org_a","project_id":"prj_a1","page_size":100}`)
			if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"isError":true`) {
				t.Fatalf("%s for an environment-only reader = %d %q", tool, rec.Code, rec.Body.String())
			}
			if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'mcp.read' AND actor_id = '`+string(narrow.Principal)+`' AND CAST(payload AS TEXT) LIKE '%`+tool+`%'`); n != 1 {
				t.Fatalf("%s for an environment-only reader left %d mcp.read rows", tool, n)
			}
		}

		// An ungranted service account is refused with the one safe error, which
		// discloses no tenant fact and no canary.
		denied := mcpCall(t, handler, ungranted.token, mcpserver.ToolInspectConfiguration,
			`{"org_id":"org_a","project_id":"prj_a1","environment_id":"env_a1"}`)
		if denied.Code != http.StatusOK {
			t.Fatalf("denied inspect http = %d %q", denied.Code, denied.Body.String())
		}
		deniedBody := denied.Body.String()
		if !strings.Contains(deniedBody, mcpserver.SafeOperationError) {
			t.Fatalf("denial not the safe error: %q", deniedBody)
		}
		if strings.Contains(deniedBody, mcpCanaryPlaintext) || strings.Contains(deniedBody, "public-config-value") {
			t.Fatalf("denial disclosed a tenant fact: %q", deniedBody)
		}

		// Audit parity (acceptance criterion 3): a capability denial through MCP
		// emits the existing grant.denied event, now carrying origin=mcp and the
		// refused principal, exactly as a REST read denial would.
		deniedEvents := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'grant.denied' AND origin = 'mcp' AND actor_id = '`+string(ungranted.Principal)+`'`)
		if deniedEvents == 0 {
			t.Fatal("MCP capability denial emitted no grant.denied event with origin=mcp")
		}
		if claims := queryInt(t, db, `SELECT COUNT(*) FROM mcp_rate_buckets WHERE principal_id = '`+string(ungranted.Principal)+`'`); claims != 0 {
			t.Fatalf("unauthorized principal consumed %d MCP rate buckets, want 0", claims)
		}

		// A valid bearer of a disallowed class (a human CLI session) is refused as
		// an artifact-class refusal with origin=mcp, not a capability denial.
		human := bootstrapAdmin(t, db, adminOpts{
			username: "mcp-human", displayName: "MCP Human",
			password: "an ordinary human session passphrase", auth: auth, login: true,
		})
		beforeRefused := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = 'auth.artifact_class_refused' AND origin = 'mcp'`)
		humanCall := mcpCall(t, handler, human.token, mcpserver.ToolInspectConfiguration,
			`{"org_id":"org_a","project_id":"prj_a1","environment_id":"env_a1"}`)
		if !strings.Contains(humanCall.Body.String(), mcpserver.SafeOperationError) {
			t.Fatalf("human-session call not the safe error: %q", humanCall.Body.String())
		}
		afterRefused := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = 'auth.artifact_class_refused' AND origin = 'mcp'`)
		if afterRefused != beforeRefused+1 {
			t.Fatalf("artifact-class refusal events = %d, want %d", afterRefused, beforeRefused+1)
		}

		// An invalid bearer is the silent, non-enumerating authentication failure:
		// the REST disposition (uniform HTTP 401, no detail) and no audit row of
		// any kind. It is byte-identical to a missing bearer.
		expiredCredential := mintExpiredMCPAutomation(t, db, auth, domain.Scope{Org: "org_a", Project: "prj_a1"}, "mcp-expired")
		beforeInvalid := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events`) + queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events`)
		invalid := mcpCall(t, handler, "not-a-real-token", mcpserver.ToolInspectConfiguration,
			`{"org_id":"org_a","project_id":"prj_a1","environment_id":"env_a1"}`)
		missing := mcpCall(t, handler, "", mcpserver.ToolInspectConfiguration,
			`{"org_id":"org_a","project_id":"prj_a1","environment_id":"env_a1"}`)
		expired := mcpCall(t, handler, expiredCredential.token, mcpserver.ToolInspectConfiguration,
			`{"org_id":"org_a","project_id":"prj_a1","environment_id":"env_a1"}`)
		if invalid.Code != http.StatusUnauthorized || invalid.Header().Get("WWW-Authenticate") != "Bearer" ||
			invalid.Body.String() != "Unauthorized\n" {
			t.Fatalf("invalid bearer = %d %q: want the uniform 401", invalid.Code, invalid.Body.String())
		}
		for name, rec := range map[string]*httptest.ResponseRecorder{"missing": missing, "expired": expired} {
			if rec.Code != invalid.Code || rec.Body.String() != invalid.Body.String() ||
				rec.Header().Get("WWW-Authenticate") != invalid.Header().Get("WWW-Authenticate") {
				t.Fatalf("%s bearer = %d %q, invalid bearer = %d %q: want identical uniform 401",
					name, rec.Code, rec.Body.String(), invalid.Code, invalid.Body.String())
			}
		}
		afterInvalid := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events`) + queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events`)
		if afterInvalid != beforeInvalid {
			t.Fatalf("invalid, missing, and expired bearers wrote %d audit rows, want 0", afterInvalid-beforeInvalid)
		}
		for _, table := range []string{"audit_tenant_events", "audit_instance_events"} {
			if leaked := queryInt(t, db, `SELECT COUNT(*) FROM `+table+` WHERE CAST(payload AS TEXT) LIKE '%`+mcpCanaryPlaintext+`%'`); leaked != 0 {
				t.Fatalf("secret canary leaked into %s: %d rows", table, leaked)
			}
		}
		assertMCPNoCanary(t, "debug logs", logs.Bytes())
		metricsRec := httptest.NewRecorder()
		metricsRequest := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/metrics", nil)
		metricsRequest.RemoteAddr = "127.0.0.1:1234"
		server.NewOperational(nil, mcpOperationalHealth{}, metrics).ServeHTTP(metricsRec, metricsRequest)
		assertMCPNoCanary(t, "metrics", metricsRec.Body.Bytes())

		// Alternating replicas: boot a distinct keyring, auth/admission services,
		// domain services, registry, and handler from the shared datastore and root
		// authority. A cursor minted by replica one must work on replica two.
		replicaKeyring := reloadProbeKeyring(t, db)
		replicaAuth := authServiceForKeyring(t, db, replicaKeyring)
		replicaServices := mcpserver.ProductionServices{
			Admission:     &service.MCPAdmission{DB: db},
			Definitions:   &service.Keys{DB: db, Keyring: replicaKeyring},
			Environments:  &service.Environments{DB: db, Keyring: replicaKeyring},
			Configuration: &service.Values{DB: db, Keyring: replicaKeyring, Auth: replicaAuth},
			Pending:       &service.Revisions{DB: db, Keyring: replicaKeyring, Auth: replicaAuth},
			Revisions:     &service.Revisions{DB: db, Keyring: replicaKeyring, Auth: replicaAuth},
		}
		replicaSealer, err := replicaKeyring.MCPCursorSealer()
		if err != nil {
			t.Fatal(err)
		}
		otherTransport := mcpProfile(setupMCPHandler(t, replicaSealer, replicaServices), codex)
		refusalSignals := service.NewRefusalSignals(db)
		other := server.NewPublic(&server.API{Refusals: refusalSignals}, nil, server.PublicOptions{MCP: otherTransport})
		first := mcpCall(t, handler, granted.token, mcpserver.ToolListDefinitions,
			`{"org_id":"org_a","project_id":"prj_a1","page_size":1}`)
		cursor := extractNextCursor(t, first.Body.Bytes())
		if cursor == "" {
			t.Fatal("expected a continuation cursor for a one-item page")
		}
		second := mcpCall(t, other, granted.token, mcpserver.ToolListDefinitions,
			fmt.Sprintf(`{"org_id":"org_a","project_id":"prj_a1","page_size":1,"cursor":%q}`, cursor))
		if second.Code != http.StatusOK || strings.Contains(second.Body.String(), mcpserver.SafeOperationError) ||
			strings.Contains(second.Body.String(), mcpserver.ErrInvalidCursor.Error()) {
			t.Fatalf("alternating-replica continuation = %d %q", second.Code, second.Body.String())
		}
		if inflight := queryInt(t, db, `SELECT COUNT(*) FROM mcp_inflight`); inflight != 0 {
			t.Fatalf("completed MCP calls left %d shared concurrency claims", inflight)
		}

		// Keep the credential live while changing only its grant. Both
		// independently wired replicas must use the committed authority.
		grants := &service.Grants{DB: db, Auth: auth}
		grantActor := service.LocalPrincipal(domain.PrincipalID("usr_orgadmin"))
		grantSpec := service.GrantSpec{Target: granted.Principal, Capability: domain.CapRead, Scope: projectScope}
		if err := grants.Revoke(ctx, grantActor, grantSpec); err != nil {
			t.Fatal(err)
		}
		for _, replica := range []http.Handler{handler, other} {
			denied := mcpCall(t, replica, granted.token, mcpserver.ToolListDefinitions, `{"org_id":"org_a","project_id":"prj_a1"}`)
			if denied.Code != http.StatusOK || !strings.Contains(denied.Body.String(), mcpserver.SafeOperationError) {
				t.Fatal("replica accepted a credential whose project read grant was removed")
			}
		}
		if _, err := grants.Create(ctx, grantActor, grantSpec); err != nil {
			t.Fatal(err)
		}
		for _, replica := range []http.Handler{handler, other} {
			restored := mcpCall(t, replica, granted.token, mcpserver.ToolListDefinitions, `{"org_id":"org_a","project_id":"prj_a1"}`)
			var response struct {
				Error  jsontext.Value `json:"error"`
				Result struct {
					IsError           bool `json:"isError"`
					StructuredContent struct {
						Definitions []struct {
							Name string `json:"name"`
						} `json:"definitions"`
					} `json:"structuredContent"`
				} `json:"result"`
			}
			decodeErr := json.Unmarshal(restored.Body.Bytes(), &response)
			found := false
			for _, definition := range response.Result.StructuredContent.Definitions {
				found = found || definition.Name == "PUBLIC_CFG"
			}
			if restored.Code != http.StatusOK || decodeErr != nil || len(response.Error) != 0 || response.Result.IsError || !found {
				t.Fatal("replica refused the same credential after its supported grant was restored")
			}
		}

		// Revocation is uncached. The credential that just succeeded through both
		// replicas is denied on the very next request, with the exact same public
		// result as a token that never existed.
		if refusalSignals.RefusalHealth().PendingSince != 0 {
			expireRefusalWindow(t, db)
			sealRefusals(t, db, refusalSignals)
		}
		identities := &service.Identities{DB: db, Auth: auth}
		if err := identities.RevokeCredential(ctx, service.LocalPrincipal(custodian), projectScope,
			granted.AccountID, granted.CredentialID); err != nil {
			t.Fatalf("revoke MCP credential: %v", err)
		}
		revoked := confirmedRefusal(t, db, refusalSignals, func() *httptest.ResponseRecorder {
			return mcpCall(t, other, granted.token, mcpserver.ToolListDefinitions, `{"org_id":"org_a","project_id":"prj_a1"}`)
		})
		invalidAfterRevoke := mcpCall(t, other, "not-a-real-token", mcpserver.ToolListDefinitions,
			`{"org_id":"org_a","project_id":"prj_a1"}`)
		if revoked.Code != http.StatusUnauthorized || revoked.Code != invalidAfterRevoke.Code ||
			revoked.Body.String() != invalidAfterRevoke.Body.String() ||
			revoked.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("revoked result differs from invalid-token result: revoked=%d %q invalid=%d %q",
				revoked.Code, revoked.Body.String(), invalidAfterRevoke.Code, invalidAfterRevoke.Body.String())
		}
		expireRefusalWindow(t, db)
		sealRefusals(t, db, refusalSignals)
		assertRetainedRefusalRequest(t, db, revoked.Header().Get(server.RefusalRequestIDHeader), "192.0.2.1")
	})
}
