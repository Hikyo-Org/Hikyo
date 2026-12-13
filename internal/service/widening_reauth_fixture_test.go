package service

import (
	"encoding/json/v2"
	"os"
	"testing"
)

// The web matches these refusal details (web/src/api/rules.ts reads the same
// fixture), so a wording change here must update the fixture and the web.
func TestWideningReauthDetailsMatchSharedFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/widening_reauth.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Widening       string `json:"widening"`
		NewEnvironment string `json:"new_environment"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse widening reauth fixture: %v", err)
	}
	if fixture.Widening != WideningReauthDetail || fixture.NewEnvironment != NewEnvironmentReauthDetail {
		t.Fatalf("widening reauth details drifted from testdata/widening_reauth.json; update it and the web matchers:\nwidening:        %q\nnew_environment: %q", WideningReauthDetail, NewEnvironmentReauthDetail)
	}
}
