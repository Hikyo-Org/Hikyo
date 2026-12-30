package isolation

import (
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// The generated query behind an org incident's rotation list, called directly (its
// reviewed pin names this test): one person is the authority of a rotation in both
// orgs, and each org returns only its own.
func TestRotationListByAuthorityStaysInItsOrg(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		seedRotation(t, db, "rot_auth_a", "org_a", "prj_a1", "env_a1", alice)
		seedRotation(t, db, "rot_auth_b", "org_b", "prj_b1", "env_b1", alice)
		for org, want := range map[string]string{"org_a": "rot_auth_a", "org_b": "rot_auth_b"} {
			var ids []string
			if db.Engine() == store.EngineSQLite {
				rows, err := sqlitegen.New(db.SQLiteWrite()).RotationListByAuthorityInOrg(t.Context(), sqlitegen.RotationListByAuthorityInOrgParams{ChainOrg: org, AuthorityPrincipalID: string(alice), RowLimit: 100})
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range rows {
					ids = append(ids, r.ID)
				}
			} else {
				rows, err := pggen.New(db.PG()).RotationListByAuthorityInOrg(t.Context(), pggen.RotationListByAuthorityInOrgParams{ChainOrg: org, AuthorityPrincipalID: string(alice), RowLimit: 100})
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range rows {
					ids = append(ids, r.ID)
				}
			}
			if !slices.Equal(ids, []string{want}) {
				t.Errorf("RotationListByAuthorityInOrg(%s) = %v, want only %s", org, ids, want)
			}
		}
	})
}
