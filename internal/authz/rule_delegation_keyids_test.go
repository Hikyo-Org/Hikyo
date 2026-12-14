package authz

import (
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// RulesManageable shares the held rules' key ids between targets, so merging
// one target's ids must not change what the next one reads.
func TestWithTargetKeyIDsLeavesTheSharedSetAlone(t *testing.T) {
	shared := append(make([]string, 0, 8), "key_b", "key_d")
	items := []domain.RuleKeyItem{{KeyID: "key_c"}, {KeyID: "key_a"}, {KeyID: "key_d"}, {KeyID: "fld", IsFolder: true}}
	if got := withTargetKeyIDs(shared, true, items); !slices.Equal(got, []string{"key_a", "key_b", "key_c", "key_d"}) {
		t.Fatalf("merged = %v", got)
	}
	if got := withTargetKeyIDs(shared, true, nil); !slices.Equal(got, []string{"key_b", "key_d"}) {
		t.Fatalf("shared set changed: %v", got)
	}
	if got := withTargetKeyIDs(shared, false, items); got != nil {
		t.Fatalf("no held rule reads %v, want nothing", got)
	}
}
