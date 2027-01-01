package isolation

import (
	"errors"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A publish veto names the environment for somebody who may see it (#1827).
func TestPublishVetoNamesTheEnvironment(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedRulesFixture(t, db)
		execRaw(t, db, `INSERT INTO keys (id, org_id, project_id, name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, created_at)
			VALUES ('key_veto', 'org_a', 'prj_a1', 'MUST_SET', '', 'config', '', FALSE, '', '{"rule":{"type":"string"}}', 'all', 'none', `+ts+`)`)
		actor := service.LocalPrincipal(custodian)
		scope := scopeEnv(orgA, prjA1, envA1)
		draft, err := f.values.Set(t.Context(), actor, scope, "STRIPE_KEY", "sk_test_veto", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = revisionSvc(t, db).PublishPlanned(t.Context(), actor, scope, service.PublishRequest{VersionIDs: []string{draft.VersionID}})
		name := queryString(t, db, `SELECT name FROM environments WHERE id = 'env_a1'`)
		if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "environment "+name+" and resolves to absent: publish is vetoed") {
			t.Fatalf("publish = %v", err)
		}
		// Publish authority alone does not list environments: the id stays.
		grantOrgCap(t, db, "g_veto_publish", frank, domain.CapPublish)
		grantOrgCap(t, db, "g_veto_edit", frank, domain.CapEdit)
		own, err := f.values.Set(t.Context(), service.LocalPrincipal(frank), scope, "STRIPE_KEY", "sk_test_veto_frank", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = revisionSvc(t, db).PublishPlanned(t.Context(), service.LocalPrincipal(frank), scope, service.PublishRequest{VersionIDs: []string{own.VersionID}})
		if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "environment env_a1 and resolves") {
			t.Fatalf("publish without see = %v", err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'grant.denied' AND actor_id = '`+string(frank)+`'`); n != 0 {
			t.Fatalf("asking for the name recorded %d denials", n)
		}
	})
}
