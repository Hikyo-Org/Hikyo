package isolation

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Marking a key deprecated flags it in the delivery and changes nothing a
// consumer acts on (#1805): same cursor, change token and revisions, so a
// poller answers "current" and no workload restarts.
func TestDeprecationLeavesDeliveryIdentityUnchanged(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		fixture := ceremonyFixture(t, db, "delivery-deprecation")
		del := deliverySvc(t, db)
		actor := service.LocalPrincipal(fixture.admin.boot.PrincipalID)
		fetch := func(cursor string) service.FetchResult {
			result, err := del.FetchAs(t.Context(), actor, envScope(envA1), cursor, service.FetchOptions{})
			if err != nil {
				t.Fatal(err)
			}
			return result
		}
		before := fetch("")
		if len(before.Keys) == 0 || before.Keys[0].Deprecated {
			t.Fatalf("fixture delivery = %+v", before.Keys)
		}
		key := before.Keys[0]
		deprecated := true
		if _, err := keySvc(t, db).UpdateMetadata(t.Context(), service.LocalPrincipal(custodian),
			domain.Scope{Org: orgA, Project: prjA1}, key.KeyID, service.KeyMetadataUpdate{Deprecated: &deprecated}, nil); err != nil {
			t.Fatalf("deprecate: %v", err)
		}
		if polled := fetch(before.Cursor); !polled.Current {
			t.Error("a deprecation moved the conditional fetch")
		}
		after := fetch("")
		if after.Cursor != before.Cursor || after.ChangeToken != before.ChangeToken ||
			after.Revision != before.Revision || after.SchemaRevision != before.SchemaRevision {
			t.Errorf("delivery identity moved: before %+v after %+v", before, after)
		}
		if after.Keys[0].KeyID != key.KeyID || !after.Keys[0].Deprecated {
			t.Errorf("flag missing: %+v", after.Keys[0])
		}
		for _, other := range after.Keys[1:] {
			if other.Deprecated {
				t.Errorf("flag on a key that is not deprecated: %+v", other)
			}
		}
	})
}
