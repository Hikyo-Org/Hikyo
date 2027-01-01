package service

import (
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

func TestDraftVerdictNamesTheRuleAndNeverTheValue(t *testing.T) {
	key := store.CatalogueKey{ID: "key_a", Name: "PORT", Classification: string(schema.Config), Declaration: `{"rule":{"type":"integer"}}`}
	rules := schema.DefaultPresenceRules()
	declarations := map[string]string{"HOST": ""}
	for _, tc := range []struct {
		value string
		valid bool
	}{{"8080", true}, {"banana-canary", false}, {"${BANANA_CANARY}", false}} {
		got, err := draftVerdict(key, rules, "env_a", store.PendingSet, tc.value, declarations)
		if err != nil {
			t.Fatal(err)
		}
		if got.Valid != tc.valid || tc.valid != (got.Problem == "") {
			t.Errorf("%q: verdict = %+v, want valid=%v with a problem only when invalid", tc.value, got, tc.valid)
		}
		if strings.Contains(strings.ToLower(got.Problem), "canary") {
			t.Errorf("%q: problem quotes the value: %s", tc.value, got.Problem)
		}
	}
}

func TestDraftVerdictQuotesNothingFromAConfigJSONDocument(t *testing.T) {
	key := store.CatalogueKey{ID: "key_b", Name: "LIMITS", Classification: string(schema.Config),
		Declaration: `{"rule":{"type":"json","json_schema":{"type":"object","additionalProperties":false,"properties":{"mode":{"type":"string","pattern":"^on$"}}}}}`}
	for _, value := range []string{`{"canary-property":1}`, `{"mode":"canary-value"}`} {
		got, err := draftVerdict(key, schema.DefaultPresenceRules(), "env_a", store.PendingSet, value, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got.Valid || !strings.Contains(got.Problem, "json_schema") || strings.Contains(got.Problem, "canary") {
			t.Errorf("%s: verdict = %+v", value, got)
		}
	}
}

func TestDraftVerdictKeepsSafeSecretLocationsAndTheSizeRefusal(t *testing.T) {
	secret := store.CatalogueKey{ID: "key_c", Name: "CREDS", Classification: string(schema.Secret),
		Declaration: `{"rule":{"type":"json","json_schema":{"type":"object","properties":{"user":{"type":"string"}}}}}`}
	got, err := draftVerdict(secret, schema.DefaultPresenceRules(), "env_a", store.PendingSet, `{"user":1}`, nil)
	if err != nil || !strings.Contains(got.Problem, "#/properties/user") {
		t.Errorf("secret verdict = %+v, %v; want the schema location", got, err)
	}
	config := store.CatalogueKey{ID: "key_d", Name: "URL", Classification: string(schema.Config), Declaration: `{"rule":{"type":"string"}}`}
	got, err = draftVerdict(config, schema.DefaultPresenceRules(), "env_a", store.PendingSet,
		"${P}"+strings.Repeat("a", schema.MaxValueBytes), map[string]string{"P": ""})
	if err != nil || !strings.Contains(got.Problem, "byte limit") {
		t.Errorf("oversized template verdict = %+v, %v; want the size refusal", got, err)
	}
}

// Without the environment's parameters a template is not judged, whatever names
// it references; a forbidden environment is still refused.
func TestDraftVerdictLeavesTemplatesUnjudgedWithoutParameters(t *testing.T) {
	key := store.CatalogueKey{ID: "key_e", Name: "PORT", Classification: string(schema.Config), Declaration: `{"rule":{"type":"integer"}}`}
	for _, value := range []string{"${DECLARED}", "${NOT_DECLARED}", "${"} {
		got, err := draftVerdict(key, schema.DefaultPresenceRules(), "env_a", store.PendingSet, value, nil)
		if err != nil || got != (DraftVerdict{Valid: true, ValidationDeferred: true}) {
			t.Errorf("%q: verdict = %+v, %v", value, got, err)
		}
	}
}
