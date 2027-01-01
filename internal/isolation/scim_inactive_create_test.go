package isolation

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/scimproto"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

var (
	scimTestID   = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	scimTestTime = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d[0-9.]*(Z|[+-]\d\d(:?\d\d)?)`)
	scimTestHash = regexp.MustCompile(`("subject_digest": ?")[^"]*`)
)

// scimComparable replaces what must differ between two creates: names, times,
// the keyed digest, and ids by the order in which they first appear.
func scimComparable(name, s string) string {
	s = strings.ReplaceAll(s, name, "NAME")
	s = scimTestHash.ReplaceAllString(scimTestTime.ReplaceAllString(s, "TIME"), "${1}DIGEST")
	seen := map[string]string{}
	return scimTestID.ReplaceAllStringFunc(s, func(id string) string {
		if seen[id] == "" {
			seen[id] = fmt.Sprintf("ID%d", len(seen)+1)
		}
		return seen[id]
	})
}

// A create answers and records the same for a new account and for one that
// belongs to another org only, and leaves that org's access alone.
func TestSCIMCreateRecordsTheSameForEveryAccount(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		_, _, call := scimWireServer(t, db, "same")
		type person struct {
			id    domain.PrincipalID
			token string
		}
		existing := func(name string, n int) person {
			p := person{id: domain.PrincipalID(fmt.Sprintf("prn_0198f000-0000-7000-8000-0000000001%02d", n))}
			account := fmt.Sprintf("acc_0198f000-0000-7000-8000-0000000002%02d", n)
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+string(p.id)+`', 'human', `+ts+`)`)
			execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, created_at) VALUES ('`+account+`', '`+string(p.id)+`', 'u_`+name+`', 'Shown', `+ts+`)`)
			execRaw(t, db, `INSERT INTO external_identities (id, account_id, kind, issuer, subject, provider_id, credential_epoch, created_at) `+
				`VALUES ('eid_`+name+`', '`+account+`', 'oidc', 'https://same.example.test', '`+name+`', 'idp_same', 0, `+ts+`)`)
			grantInOrgB(t, db, p.id)
			developerCredential(t, db, name, p.id, "org_b", "prj_b1", "env_b1")
			p.token = seedSessionFactors(t, db, p.id, `[]`)
			return p
		}
		// create returns the answer and the org's new audit rows, both comparable.
		create := func(name string, active bool) (answer, trail string) {
			before := queryInt(t, db, `SELECT COALESCE(MAX(seq), 0) FROM audit_tenant_events`)
			status, body := call(http.MethodPost, "/Users", map[string]any{
				"schemas": []string{scimproto.SchemaUser}, "userName": name + "@example.test",
				"externalId": name, "displayName": "Pushed", "active": active,
			})
			if status != http.StatusCreated {
				t.Fatalf("create %s = %d %v", name, status, body)
			}
			raw, err := json.Marshal(body, jsonwire.Stable)
			if err != nil {
				t.Fatal(err)
			}
			columns := []string{"type", "schema_version", "occurred_asserted", "actor_id", "actor_class", "actor_credential_id", "authority_id", "scope_class", "project_id", "env_id", "object_type", "object_id", "outcome", "source_ip", "user_agent", "origin", "payload"}
			for i, c := range columns {
				columns[i] = `'` + c + `=' || COALESCE(CAST(` + c + ` AS TEXT), '') || ' '`
			}
			rows := queryStrings(t, db, fmt.Sprintf(`SELECT %s || ';' FROM audit_tenant_events WHERE org_id = '%s' AND seq > %d ORDER BY seq`,
				strings.Join(columns, " || "), wireOrg, before))
			return scimComparable(name, string(raw)), scimComparable(name, rows)
		}
		for i, active := range []bool{false, true} {
			old, fresh := fmt.Sprintf("old%d", i), fmt.Sprintf("new%d", i)
			p := existing(old, i+1)
			oldAnswer, oldTrail := create(old, active)
			newAnswer, newTrail := create(fresh, active)
			if oldAnswer != newAnswer {
				t.Errorf("active=%t: answers differ\nexisting %s\nnew      %s", active, oldAnswer, newAnswer)
			}
			if oldTrail != newTrail {
				t.Errorf("active=%t: org trails differ\nexisting %s\nnew      %s", active, oldTrail, newTrail)
			}
			if got := strings.Count(newTrail, "type=scim.user_deprovisioned "); got != map[bool]int{false: 1, true: 0}[active] {
				t.Errorf("active=%t: %d deprovisioned events in\n%s", active, got, newTrail)
			}
			if !strings.Contains(newTrail, "type=scim.user_provisioned ") {
				t.Errorf("active=%t: no provisioned event in %q", active, newTrail)
			}
			if n := queryInt(t, db, `SELECT COUNT(*) FROM scim_attention WHERE org_id = '`+string(wireOrg)+`'`); n != 0 {
				t.Errorf("active=%t: %d attention rows, want 0", active, n)
			}
			if !sessionLives(t, db, p.token) {
				t.Errorf("active=%t: the other org's session ended", active)
			}
			if n := queryInt(t, db, `SELECT COUNT(*) FROM grants WHERE id = 'g_b_`+string(p.id)+`'`); n != 1 {
				t.Errorf("active=%t: the other org's grant is gone", active)
			}
			if n := queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id = 'devc_`+old+`' AND revoked_at IS NULL`); n != 1 {
				t.Errorf("active=%t: the other org's developer credential ended", active)
			}
		}
	})
}
