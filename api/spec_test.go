package api_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/getkin/kin-openapi/openapi3"
)

// The contract's own well-formedness. Cross-checks against the authorization
// and audit registries live in internal/isolation, which may import both
// sides; this package stays importable by anything.

func TestDocumentLoadsAndValidates(t *testing.T) {
	doc, err := api.Doc()
	if err != nil {
		t.Fatalf("contract does not load: %v", err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.1") {
		t.Fatalf("contract is %q, the bound profile is 3.1", doc.OpenAPI)
	}
}

func TestAdapterTargetUpdateDeclaresInPlaceAndMoveResponses(t *testing.T) {
	doc, err := api.Doc()
	if err != nil {
		t.Fatal(err)
	}
	operation := doc.Paths.Find("/api/v1/orgs/{org}/projects/{project}/adapter-targets/{target}").Patch
	if operation == nil || operation.Responses.Status(http.StatusOK) == nil || operation.Responses.Status(http.StatusAccepted) == nil {
		t.Fatalf("adapter target PATCH must expose 200 AdapterTarget and 202 AdapterMove")
	}
}

func TestAdapterTargetSchemaCarriesPendingConflictArtifacts(t *testing.T) {
	doc, err := api.Doc()
	if err != nil {
		t.Fatal(err)
	}
	schema := doc.Components.Schemas["AdapterTarget"].Value
	if schema == nil || schema.Properties["conflicts"] == nil || !slices.Contains(schema.Required, "conflicts") {
		t.Fatalf("AdapterTarget must require pending conflict artifacts")
	}
}

func TestWorkspaceHandoffTransactionBindsStepUpFieldsToPurpose(t *testing.T) {
	doc, err := api.Doc()
	if err != nil {
		t.Fatal(err)
	}
	transaction := doc.Components.Schemas["WorkspaceHandoffTransaction"].Value
	if transaction == nil || len(transaction.OneOf) != 2 {
		t.Fatalf("WorkspaceHandoffTransaction oneOf = %v, want establishment and step-up branches", transaction)
	}

	refs := make([]string, 0, len(transaction.OneOf))
	for _, branch := range transaction.OneOf {
		refs = append(refs, branch.Ref)
		if branch.Value == nil || !slices.Contains(branch.Value.Required, "requesting_origin") {
			t.Errorf("%s must require the stored requesting origin", branch.Ref)
		}
	}
	wantRefs := []string{
		"#/components/schemas/WorkspaceHandoffEstablishment",
		"#/components/schemas/WorkspaceHandoffStepUp",
	}
	if !slices.Equal(refs, wantRefs) {
		t.Fatalf("WorkspaceHandoffTransaction branches = %v, want %v", refs, wantRefs)
	}

	stepUp := doc.Components.Schemas["WorkspaceHandoffStepUp"].Value
	if stepUp == nil {
		t.Fatal("WorkspaceHandoffStepUp schema is missing")
	}
	for _, field := range []string{"operation", "environment"} {
		if !slices.Contains(stepUp.Required, field) {
			t.Errorf("WorkspaceHandoffStepUp required = %v, want %s", stepUp.Required, field)
		}
	}

	base := map[string]any{
		"state": "live-state", "key_ids": []any{}, "expires_at": "2026-08-23T12:00:00Z",
		"requesting_origin": "https://xn--bcher-kva.example:8443",
	}
	cases := map[string]struct {
		purpose     string
		operation   string
		environment string
		wantValid   bool
		omitOrigin  bool
		emptyOrigin bool
	}{
		"establishment":                {purpose: "establishment", wantValid: true},
		"establishment with operation": {purpose: "establishment", operation: "reveal"},
		"step-up":                      {purpose: "step-up", operation: "reveal", environment: "env_01900000-0000-7000-8000-000000000001", wantValid: true},
		"step-up without operation":    {purpose: "step-up", environment: "env_01900000-0000-7000-8000-000000000001"},
		"step-up without environment":  {purpose: "step-up", operation: "reveal"},
		"establishment without origin": {purpose: "establishment", omitOrigin: true},
		"establishment empty origin":   {purpose: "establishment", emptyOrigin: true},
		"step-up without origin":       {purpose: "step-up", operation: "reveal", environment: "env_01900000-0000-7000-8000-000000000001", omitOrigin: true},
		"step-up empty origin":         {purpose: "step-up", operation: "reveal", environment: "env_01900000-0000-7000-8000-000000000001", emptyOrigin: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			value := make(map[string]any, len(base)+3)
			for key, item := range base {
				value[key] = item
			}
			if tc.omitOrigin {
				delete(value, "requesting_origin")
			} else if tc.emptyOrigin {
				value["requesting_origin"] = ""
			}
			value["purpose"] = tc.purpose
			if tc.operation != "" {
				value["operation"] = tc.operation
			}
			if tc.environment != "" {
				value["environment"] = tc.environment
			}
			err := transaction.VisitJSON(value, openapi3.EnableJSONSchema2020())
			if (err == nil) != tc.wantValid {
				t.Fatalf("validation error = %v, want valid %t", err, tc.wantValid)
			}
		})
	}
}

func TestGrantResultUsesClosedOutcome(t *testing.T) {
	doc, err := api.Doc()
	if err != nil {
		t.Fatal(err)
	}
	schema := doc.Components.Schemas["GrantResult"].Value
	if schema == nil {
		t.Fatal("GrantResult schema is missing")
	}
	if !slices.Contains(schema.Required, "outcome") {
		t.Fatalf("GrantResult required fields = %v, want outcome", schema.Required)
	}
	for _, legacy := range []string{"created", "origin_added"} {
		if _, exists := schema.Properties[legacy]; exists {
			t.Errorf("GrantResult still exposes legacy boolean %q", legacy)
		}
	}
	outcome := schema.Properties["outcome"]
	if outcome == nil || outcome.Value == nil {
		t.Fatal("GrantResult outcome schema is missing")
	}
	got := make([]string, 0, len(outcome.Value.Enum))
	for _, value := range outcome.Value.Enum {
		text, ok := value.(string)
		if !ok {
			t.Fatalf("GrantResult outcome enum contains non-string %T", value)
		}
		got = append(got, text)
	}
	want := []string{"created", "origin_added", "unchanged"}
	if !slices.Equal(got, want) {
		t.Fatalf("GrantResult outcomes = %v, want %v", got, want)
	}
}

func TestCollectedRevisionOperationsDeclareConflict(t *testing.T) {
	doc, err := api.Doc()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/orgs/{org}/projects/{project}/environments/{environment}/delivery"},
		{http.MethodPost, "/api/v1/orgs/{org}/projects/{project}/environments/{environment}/revisions/{revision}/rollback"},
		{http.MethodPost, "/api/v1/orgs/{org}/projects/{project}/environments/{environment}/pins"},
		{http.MethodGet, "/api/v1/orgs/{org}/projects/{project}/environments/{environment}/revisions/{revision}"},
		{http.MethodPost, "/api/v1/orgs/{org}/projects/{project}/environments/{environment}/values/export"},
	}
	for _, tc := range tests {
		item := doc.Paths.Find(tc.path)
		if item == nil {
			t.Errorf("%s %s is missing", tc.method, tc.path)
			continue
		}
		op := item.Get
		if tc.method == http.MethodPost {
			op = item.Post
		}
		if op == nil || op.Responses.Value("409") == nil || op.Responses.Value("409").Ref != "#/components/responses/Conflict" {
			t.Errorf("%s %s does not declare the shared Conflict response", tc.method, tc.path)
		}
	}
}

func TestBoundProfile(t *testing.T) {
	if err := api.CheckProfile(api.SpecYAML); err != nil {
		t.Fatalf("contract violates the bound 3.1 profile:\n%v", err)
	}
}

// The profile check has to fail on each prohibited construct, or it is
// decoration. Every case is a minimal document that differs from a conforming
// one by exactly the prohibited thing.
func TestBoundProfileRefusals(t *testing.T) {
	const conforming = `
openapi: 3.1.0
jsonSchemaDialect: https://spec.openapis.org/oas/3.1/dialect/base
info: {title: t, version: "1"}
paths: {}
components:
  schemas:
    Ok: {type: string}
`
	if err := api.CheckProfile([]byte(conforming)); err != nil {
		t.Fatalf("control document rejected, so the refusals below prove nothing: %v", err)
	}

	cases := map[string]struct{ doc, want string }{
		"legacy nullable": {`
openapi: 3.1.0
jsonSchemaDialect: https://spec.openapis.org/oas/3.1/dialect/base
info: {title: t, version: "1"}
paths: {}
components:
  schemas:
    Bad: {type: string, nullable: true}
`, "nullable"},
		"alternate dialect": {`
openapi: 3.1.0
jsonSchemaDialect: https://json-schema.org/draft/2019-09/schema
info: {title: t, version: "1"}
paths: {}
`, "jsonSchemaDialect"},
		"absent dialect": {`
openapi: 3.1.0
info: {title: t, version: "1"}
paths: {}
`, "jsonSchemaDialect"},
		"top-level webhooks": {`
openapi: 3.1.0
jsonSchemaDialect: https://spec.openapis.org/oas/3.1/dialect/base
info: {title: t, version: "1"}
paths: {}
webhooks:
  onThing:
    post: {responses: {"200": {description: ok}}}
`, "webhooks"},
		"3.0 document": {`
openapi: 3.0.3
jsonSchemaDialect: https://spec.openapis.org/oas/3.1/dialect/base
info: {title: t, version: "1"}
paths: {}
`, "3.1"},
		"open enum that also closes itself": {`
openapi: 3.1.0
jsonSchemaDialect: https://spec.openapis.org/oas/3.1/dialect/base
info: {title: t, version: "1"}
paths: {}
components:
  schemas:
    Bad:
      type: string
      enum: [a, b]
      x-extensible-enum: [a, b]
`, "x-extensible-enum"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := api.CheckProfile([]byte(tc.doc))
			if err == nil {
				t.Fatal("prohibited construct accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal does not name %q: %v", tc.want, err)
			}
		})
	}
}

func TestEveryOperationCarriesItsContractExtensions(t *testing.T) {
	ops, err := api.Operations()
	if err != nil {
		t.Fatalf("contract registry: %v", err)
	}
	if len(ops) == 0 {
		t.Fatal("contract has no operations")
	}
	validClasses := map[string]bool{
		"tenant": true, "instance": true, "unauthenticated": true, "system": true,
		"dynamic": true,
	}
	validArtifacts := map[string]bool{
		"none": true, "human-session": true, "developer-credential": true,
		"machine-credential":  true,
		"instance-credential": true, "local": true,
		// `scim-credential` is the SCIM provisioning connection's own artifact
		// class (#73 §7): the machine-identities ADR's closed token-type list
		// gains `scim` by the scim-provisioning amendment, and this is that
		// type's eligibility name.
		//
		// It stays SEPARATE from `machine-credential` now that #61 has landed.
		// #61 serves the service-account taxonomy — `wl`/`au` values against
		// service-account rows, minted under the environment-keyed disclosure
		// and reauthentication conjuncts — and it declares that class on NO
		// route (isolation.TestContractSecuredOperationsTakeAnArtifact still
		// refuses it, and still passes). A provisioning connection is a
		// different principal class with a different formula, a different
		// lifetime story and a different mint ceremony; collapsing the two
		// eligibility names would say the SCIM wire accepts a service-account
		// token, which it does not.
		"scim-credential": true,
	}
	for id, op := range ops {
		artifacts := op.Artifacts()
		formula := op.Formula()
		if !validClasses[op.Class] {
			t.Errorf("%s: unknown probe class %q", id, op.Class)
		}
		if op.MinRevision < 1 || op.MinRevision > api.Revision {
			t.Errorf("%s: x-hikyo-min-revision %d is outside [1,%d] — an operation cannot require a revision this server does not serve",
				id, op.MinRevision, api.Revision)
		}
		// A dynamic route's authority is chosen from the target: only a human
		// session may reach it, and it names no single operation.
		if op.Class == "dynamic" && (!op.Secured || op.AuthzOp != "" || !slices.Equal(artifacts, []string{"human-session"})) {
			t.Errorf("%s: a dynamic operation is secured, human-session only and names no operation (secured=%v artifacts=%v op=%q)",
				id, op.Secured, artifacts, op.AuthzOp)
		}
		// The unauthenticated class has no foreign-tenant probe (#1863).
		if op.Class == "unauthenticated" && strings.Contains(op.Path, "{org}") {
			t.Errorf("%s: names an organisation in its path, so it is not unauthenticated class", id)
		}
		if len(artifacts) == 0 {
			t.Errorf("%s: empty artifact eligibility set", id)
		}
		for _, a := range artifacts {
			if !validArtifacts[a] {
				t.Errorf("%s: unknown artifact class %q", id, a)
			}
		}
		if !strings.HasPrefix(op.Path, api.PathPrefix+"/") {
			t.Errorf("%s: path %q is outside the version prefix", id, op.Path)
		}
		// An operation that names an authz operation must state its formula,
		// and one that names none must not: the pair is the behavioural half
		// of the freeze promise, recorded per operation.
		if (op.AuthzOp == "") != (len(formula) == 0) {
			t.Errorf("%s: x-hikyo-operation and x-hikyo-formula must be present together (op=%q formula=%v)",
				id, op.AuthzOp, formula)
		}
		// A pre-authentication path takes no artifact, and an artifact-taking
		// path must actually be secured — otherwise the matrix is decorative.
		if op.Secured && len(artifacts) == 1 && artifacts[0] == "none" {
			t.Errorf("%s: secured but declares artifact eligibility `none`", id)
		}
		if !op.Secured && op.AuthzOp != "" {
			t.Errorf("%s: reaches authz operation %q with the security requirement cleared", id, op.AuthzOp)
		}
	}
}

func TestBearerAdmittingOperationsDeclareArtifactRefusal(t *testing.T) {
	doc, err := api.Doc()
	if err != nil {
		t.Fatal(err)
	}
	ops, err := api.Operations()
	if err != nil {
		t.Fatal(err)
	}
	for path, item := range doc.Paths.Map() {
		for method, operation := range item.Operations() {
			row := ops[operation.OperationID]
			admitsBearer := false
			for _, artifact := range row.Artifacts() {
				if artifact != api.ArtifactNone {
					admitsBearer = true
					break
				}
			}
			if admitsBearer && operation.Responses.Status(http.StatusNotFound) == nil {
				t.Errorf("%s %s (%s) admits an authenticated artifact but does not declare the uniform 404 class-mismatch response",
					method, path, operation.OperationID)
			}
		}
	}
}

func TestRequestValidationRefusesUnknownMembers(t *testing.T) {
	// `additionalProperties: false` on every request body is the fail-fast
	// rule at the wire: an unknown member is a client that believes something
	// untrue about this server, and silently dropping it hides that.
	req := httptest.NewRequest(http.MethodPost, api.PathPrefix+"/orgs",
		bytes.NewReader([]byte(`{"name":"acme","typo":true}`)))
	req.Header.Set("Content-Type", "application/json")
	var verr *api.ValidationError
	_, err := validateRequest(req)
	if !errors.As(err, &verr) {
		t.Fatalf("unknown member accepted: %v", err)
	}
}

func TestRequestValidationAcceptsAbsentNullAndValue(t *testing.T) {
	// The 3.1 nullability round-trip the amendment banner demands: for a
	// `type: [object, "null"]` member, all three states are accepted and
	// distinguishable.
	for name, body := range map[string]string{
		"absent": `{"name":"acme"}`,
		"null":   `{"name":"acme","metadata":null}`,
		"value":  `{"name":"acme","metadata":{"team":"platform"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, api.PathPrefix+"/orgs",
				bytes.NewReader([]byte(body)))
			req.Header.Set("Content-Type", "application/json")
			if _, err := validateRequest(req); err != nil {
				t.Fatalf("rejected: %v", err)
			}
		})
	}
}

func TestTotpReauthRequestOnlyAcceptsCanonicalIntents(t *testing.T) {
	environment := "env_00000000-0000-0000-0000-000000000001"
	tests := []struct {
		name string
		body string
		want bool
	}{
		{name: "code alone", body: `{"code":"123456"}`},
		{name: "mixed variants", body: `{"code":"123456","environment_id":"` + environment + `","purpose":"adapter","operation":"adapter.sync","environment_ids":["` + environment + `"]}`},
		{name: "adapter without environments", body: `{"code":"123456","purpose":"adapter","operation":"adapter.sync"}`},
		{name: "non-adapter purpose", body: `{"code":"123456","purpose":"reveal","operation":"adapter.sync","environment_ids":["` + environment + `"]}`},
		{name: "environment", body: `{"code":"123456","environment_id":"` + environment + `"}`, want: true},
		{name: "adapter", body: `{"code":"123456","purpose":"adapter","operation":"adapter.sync","environment_ids":["` + environment + `"]}`, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, api.PathPrefix+"/auth/reauth/totp",
				bytes.NewReader([]byte(tc.body)))
			req.Header.Set("Content-Type", "application/json")
			_, err := validateRequest(req)
			if tc.want && err != nil {
				t.Fatalf("canonical intent rejected: %v", err)
			}
			if !tc.want && err == nil {
				t.Fatal("invalid intent accepted")
			}
		})
	}
}

func TestRequestValidationReportsTheOffendingMember(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, api.PathPrefix+"/auth/local/login",
		bytes.NewReader([]byte(`{"username":"","password":"x"}`)))
	req.Header.Set("Content-Type", "application/json")
	var verr *api.ValidationError
	if _, err := validateRequest(req); !errors.As(err, &verr) {
		t.Fatal("empty username accepted")
	}
	if verr.Member != "username" {
		t.Fatalf("member = %q, want username", verr.Member)
	}
}

func TestUnroutedRequestIsDistinguishableFromMalformed(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, api.PathPrefix+"/nothing-here", nil)
	if _, err := validateRequest(req); !errors.Is(err, api.ErrNoRoute) {
		t.Fatal("an undescribed path must be reported as unrouted, not as a bad body")
	}
}

func TestPKICreatesDeclareCreated(t *testing.T) {
	doc, err := api.Doc()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/instance/pki/issuers", "/api/v1/instance/pki/profiles"} {
		op := doc.Paths.Find(path).Post
		if op.Responses.Status(http.StatusCreated) == nil || op.Responses.Status(http.StatusOK) != nil {
			t.Fatalf("%s must declare201 without200", path)
		}
	}
}

func TestOAuth2RegistrationSchemaRefusesClaims(t *testing.T) {
	for _, tc := range []struct {
		body    string
		refused bool
	}{
		{`{"proof":"fixture","external":[{"provider":{"kind":"oauth2","slug":"github"},"claim":"company","values":["acme"]}],"landing":{"kind":"none"}}`, true},
		{`{"proof":"fixture","external":[{"provider":{"kind":"oauth2","slug":"github"}}],"landing":{"kind":"none"}}`, false},
		{`{"proof":"fixture","external":[{"provider":{"kind":"oidc","slug":"corp"},"claim":"hd","values":["acme"]}],"landing":{"kind":"none"}}`, false},
	} {
		req := httptest.NewRequest(http.MethodPut, api.PathPrefix+"/instance/registration-policy", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		_, err := validateRequest(req)
		if (err != nil) != tc.refused {
			t.Fatalf("schema refusal %v: %v body %s", tc.refused, err, tc.body)
		}
	}
}

func validateRequest(r *http.Request) (*api.ValidatedRequest, error) {
	match, err := api.MatchRequest(r)
	if err != nil {
		return nil, err
	}
	return match.Validate()
}

func TestEnumViolationReportsTheAllowedValues(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, api.PathPrefix+"/orgs/org_0198a0a0-0000-7000-8000-000000000001/projects/prj_0198a0a0-0000-7000-8000-000000000001/dynamic-providers",
		strings.NewReader(`{"kind":"mysql","origin":"h:1/d","grant_role":"r","credential":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	var verr *api.ValidationError
	if _, err := validateRequest(req); !errors.As(err, &verr) {
		t.Fatal("unknown provider kind accepted")
	}
	if verr.Member != "kind" || len(verr.Allowed) != 1 || verr.Allowed[0] != "postgres" {
		t.Fatalf("member %q allowed %v, want kind [postgres]", verr.Member, verr.Allowed)
	}
}

func TestEnumViolationInsideAllOfReportsTheAllowedValues(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, api.PathPrefix+"/instance/invitations",
		strings.NewReader(`{"username":"alice","template":"bogus"}`))
	req.Header.Set("Content-Type", "application/json")
	var verr *api.ValidationError
	if _, err := validateRequest(req); !errors.As(err, &verr) {
		t.Fatal("unknown role template accepted")
	}
	if verr.Member != "template" || !slices.Contains(verr.Allowed, "viewer") || !slices.Contains(verr.Allowed, "operator") {
		t.Fatalf("member %q allowed %v, want template with the RoleTemplate members", verr.Member, verr.Allowed)
	}
}
