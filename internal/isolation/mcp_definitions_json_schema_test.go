package isolation

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/mcpserver"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A json key's rule carries a JSON Schema document, which is an object or a
// boolean. hikyo_list_definitions must list such keys, through the real service.
func TestMCPDefinitionsListKeysWithJSONSchema(t *testing.T) {
	t.Parallel()
	for _, codex := range []bool{false, true} {
		name := "modern"
		if codex {
			name = "codex"
		}
		t.Run(name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) { runMCPDefinitionsJSONSchema(t, db, codex) })
		})
	}
}

func runMCPDefinitionsJSONSchema(t *testing.T, db *store.DB, codex bool) {
	kr := probeKeyring(t, db)
	auth := authService(t, db)
	keys := &service.Keys{DB: db, Keyring: kr}
	revisions := &service.Revisions{DB: db, Keyring: kr, Auth: auth}
	scope := scopeProject(orgA, prjA1)
	execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES (`+
		`'g_cu_mid', 'usr_custodian', 'manage-identities', 'org_a', NULL, NULL, `+ts+`)`)

	jsonRule := func(doc string) schema.Rule {
		return schema.Rule{Type: schema.TypeJSON, JSONSchema: jsontext.Value(doc)}
	}
	single := func(doc string) schema.Declaration {
		rule := jsonRule(doc)
		return schema.Declaration{Rule: &rule}
	}
	cases := []struct {
		name           string
		classification schema.Classification
		declaration    schema.Declaration
		want           []string
	}{
		{"JS_OBJECT", schema.Config, single(`{"type":"object","properties":{"port":{"type":"integer","maximum":65535}}}`), []string{`{"properties":{"port":{"maximum":65535,"type":"integer"}},"type":"object"}`}},
		{"JS_BOOLEAN", schema.Config, single(`true`), []string{`true`}},
		{"JS_EMPTY", schema.Config, single(`{}`), []string{`{}`}},
		{"JS_SECRET", schema.Secret, single(`{"type":"string","minLength":8}`), []string{`{"minLength":8,"type":"string"}`}},
		{"JS_ANY_OF", schema.Config, schema.Declaration{AnyOf: []schema.Rule{jsonRule(`{"type":"array"}`), jsonRule(`{"type":"object"}`)}}, []string{`{"type":"array"}`, `{"type":"object"}`}},
		{"JS_NONE", schema.Config, schema.Declaration{Rule: &schema.Rule{Type: schema.TypeJSON}}, []string{``}},
	}
	for _, tc := range cases {
		spec := service.KeySpec{Name: tc.name, Classification: string(tc.classification), Declaration: tc.declaration, Presence: schema.DefaultPresenceRules()}
		if _, err := keys.Create(t.Context(), service.LocalPrincipal(custodian), scope, spec, nil); err != nil {
			t.Fatalf("create %s: %v", tc.name, err)
		}
	}
	credential := mintMCPAutomation(t, db, auth, scope, "mcp-json-schema", true)
	sealer, err := kr.MCPCursorSealer()
	if err != nil {
		t.Fatal(err)
	}
	handler := mcpProfile(setupMCPHandler(t, sealer, mcpserver.ProductionServices{
		Admission:   &service.MCPAdmission{DB: db},
		Definitions: keys, Environments: &service.Environments{DB: db, Keyring: kr},
		Configuration: &service.Values{DB: db, Keyring: kr, Auth: auth},
		Pending:       revisions, Revisions: revisions,
	}), codex)

	rec := mcpCall(t, handler, credential.token, mcpserver.ToolListDefinitions, `{"org_id":"org_a","project_id":"prj_a1","page_size":100}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("list definitions = %d %s", rec.Code, rec.Body.String())
	}
	var response struct {
		Error  jsontext.Value `json:"error"`
		Result struct {
			IsError           bool `json:"isError"`
			StructuredContent struct {
				Definitions []struct {
					Name        string             `json:"name"`
					Declaration schema.Declaration `json:"declaration"`
				} `json:"definitions"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Error) != 0 || response.Result.IsError {
		t.Fatalf("list definitions failed: %s", rec.Body.String())
	}
	listed := map[string][]string{}
	for _, definition := range response.Result.StructuredContent.Definitions {
		rules := definition.Declaration.AnyOf
		if definition.Declaration.Rule != nil {
			rules = []schema.Rule{*definition.Declaration.Rule}
		}
		for _, rule := range rules {
			if len(rule.JSONSchema) > 0 {
				if err := rule.JSONSchema.Canonicalize(); err != nil {
					t.Fatal(err)
				}
			}
			listed[definition.Name] = append(listed[definition.Name], string(rule.JSONSchema))
		}
	}
	for _, tc := range cases {
		got := listed[tc.name]
		if len(got) != len(tc.want) {
			t.Errorf("%s json_schema = %q, want %q", tc.name, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s json_schema = %q, want %q", tc.name, got, tc.want)
			}
		}
	}
}
