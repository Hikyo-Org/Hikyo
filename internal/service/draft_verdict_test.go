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
