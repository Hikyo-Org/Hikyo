package server

import "testing"

func TestSCIMUserKeepsDisplayName(t *testing.T) {
	user, err := scimDesiredUser(map[string]any{
		"schemas":  []any{"urn:ietf:params:scim:schemas:core:2.0:User"},
		"userName": "a@example.test", "displayName": "A Person",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := user.Attributes["displayName"]; got != "A Person" {
		t.Fatalf("displayName = %v", got)
	}
}
