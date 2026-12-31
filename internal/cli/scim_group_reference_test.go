package cli

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/api/apigen"
)

func TestSCIMGroupByExternalID(t *testing.T) {
	one, two := "idp-1", "idp-2"
	groups := []apigen.ScimDirectoryGroup{
		{Id: "scg_a", ExternalId: &one},
		{Id: "scg_b", ExternalId: &two},
		{Id: "scg_c", ExternalId: &two},
		{Id: "scg_d"},
	}
	if got, err := scimGroupByExternalID(groups, one); err != nil || got != "scg_a" {
		t.Fatalf("one match = %q, %v", got, err)
	}
	for _, id := range []string{two, "idp-3"} {
		if got, err := scimGroupByExternalID(groups, id); err == nil {
			t.Fatalf("%s resolved to %q, want a refusal", id, got)
		}
	}
}
