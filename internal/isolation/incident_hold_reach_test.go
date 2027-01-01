package isolation

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// The incident hold (#1835) on settings that decide what existing access reaches.

// heldChange is one change that gives somebody access.
type heldChange struct {
	name string
	do   func() error
}

// wantHeld checks that each change is refused for p and works once p is a responder.
// state is what a refused change must leave alone.
func wantHeld(t *testing.T, db *store.DB, p domain.PrincipalID, state func() string, changes []heldChange) {
	t.Helper()
	for _, c := range changes {
		before := state()
		if err := c.do(); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("%s = %v, want ErrIncidentHold", c.name, err)
			continue
		}
		if after := state(); after != before {
			t.Errorf("%s was refused and changed something:\n%s\n%s", c.name, before, after)
		}
		makeResponder(t, db, p)
		if err := c.do(); err != nil {
			t.Errorf("%s by a responder: %v", c.name, err)
		}
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id = 'g_resp_`+string(p)+`'`)
		execRaw(t, db, `DELETE FROM grants WHERE id = 'g_resp_`+string(p)+`'`)
	}
}

// wantFree checks changes that give nobody access.
func wantFree(t *testing.T, changes []heldChange) {
	t.Helper()
	for _, c := range changes {
		if err := c.do(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestIncidentHoldsTransitKeyUse(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		svc, _ := transitEnv(t, db, "_hold")
		ctx, me := tctx(t), service.LocalPrincipal(alice)
		// Two people who may use keys, one who may not, and only one of them listed.
		for _, id := range []string{"usr_019b0000-0000-7000-8000-000000000001", "usr_019b0000-0000-7000-8000-000000000002", "usr_019b0000-0000-7000-8000-000000000003"} {
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+id+`', 'human', `+ts+`)`)
		}
		const listed, user, other = "usr_019b0000-0000-7000-8000-000000000001", "usr_019b0000-0000-7000-8000-000000000002", "usr_019b0000-0000-7000-8000-000000000003"
		for id, p := range map[string]string{"g_tr_listed": listed, "g_tr_user": user} {
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('`+id+`', '`+p+`', 'crypto-use', 'org_a', 'prj_a1', 'env_a1', `+ts+`)`)
		}
		both := []string{"encrypt", "decrypt"}
		callers := func(name string, entries ...service.TransitCallerEntry) error {
			_, err := svc.ConfigureKey(ctx, me, transitScope, name, service.ConfigureTransitKeyRequest{Callers: &entries})
			return err
		}
		version := func(name string, encrypt, decrypt uint32) error {
			_, err := svc.ConfigureKey(ctx, me, transitScope, name, service.ConfigureTransitKeyRequest{MinEncryptVersion: &encrypt, MinDecryptVersion: &decrypt})
			return err
		}
		change := func(name, action string) error {
			_, err := svc.ChangeKeyState(ctx, me, transitScope, name, action, 0)
			return err
		}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		create := func(name string, state string) {
			t.Helper()
			mustTransitKey(t, svc, service.CreateTransitKeyRequest{Name: name, Algorithm: "xchacha20-poly1305"})
			must(callers(name, service.TransitCallerEntry{PrincipalID: listed, Operations: both}))
			if state != "" {
				must(change(name, state))
			}
		}
		create("held", "")
		create("old", "")
		_, err := svc.RotateKey(ctx, me, transitScope, "old")
		must(err)
		must(version("old", 2, 2))
		create("off", "disable")
		create("off-too", "disable")
		create("ended", "retire")
		create("spare", "disable")
		create("low", "")
		_, err = svc.RotateKey(ctx, me, transitScope, "low")
		must(err)
		create("newer", "")
		_, err = svc.RotateKey(ctx, me, transitScope, "newer")
		must(err)
		must(version("newer", 2, 1))
		// Retired, so its caller only reads.
		create("reader", "")
		_, err = svc.RotateKey(ctx, me, transitScope, "reader")
		must(err)
		must(version("reader", 2, 1))
		must(callers("reader", service.TransitCallerEntry{PrincipalID: listed, Operations: []string{"decrypt"}}))
		must(change("reader", "retire"))
		// Callers of one operation each, at the newest version only.
		one := func(name, algorithm, op string) {
			t.Helper()
			mustTransitKey(t, svc, service.CreateTransitKeyRequest{Name: name, Algorithm: algorithm})
			must(callers(name, service.TransitCallerEntry{PrincipalID: listed, Operations: []string{op}}))
			_, err := svc.RotateKey(ctx, me, transitScope, name)
			must(err)
			must(version(name, 2, 2))
		}
		one("rewraps", "xchacha20-poly1305", "rewrap")
		one("datakeys", "xchacha20-poly1305", "datakey")
		one("signs", "ed25519", "sign")
		one("macs", "hmac-sha256", "hmac")
		// Reading older versions is no news for a signing key, so only writing changes.
		must(version("signs", 2, 1))
		must(version("macs", 2, 1))
		must(version("datakeys", 2, 1))
		// Versions 1 and 2 are compromised, so a lower bound gives no older version to write with.
		one("leaked", "ed25519", "sign")
		must(change("leaked", "compromise"))
		_, err = svc.RotateKey(ctx, me, transitScope, "leaked")
		must(err)
		must(version("leaked", 3, 1))
		for _, name := range []string{"open", "unlisted"} {
			mustTransitKey(t, svc, service.CreateTransitKeyRequest{Name: name, Algorithm: "xchacha20-poly1305"})
		}
		// May use keys, but in another environment only.
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_tr_other', '`+other+`', 'crypto-use', 'org_a', 'prj_a1', 'env_prod', `+ts+`), ('g_tr_other_read', '`+other+`', 'read', 'org_a', 'prj_a1', 'env_a1', `+ts+`)`)
		state := func() string {
			t.Helper()
			return queryStrings(t, db, `SELECT name || state || min_encrypt_version || min_decrypt_version || ' ' FROM transit_keys ORDER BY name`) +
				queryStrings(t, db, `SELECT key_id || principal_id || operations || ' ' FROM transit_key_callers ORDER BY key_id, principal_id`)
		}

		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		wantFree(t, []heldChange{
			{"signing with a compromised version", func() error { return version("leaked", 2, 1) }},
			{"narrowing what a caller may do", func() error {
				return callers("held", service.TransitCallerEntry{PrincipalID: listed, Operations: []string{"decrypt"}})
			}},
			{"listing somebody who may not use keys here", func() error {
				return callers("held", service.TransitCallerEntry{PrincipalID: listed, Operations: []string{"decrypt"}}, service.TransitCallerEntry{PrincipalID: other, Operations: both})
			}},
			{"listing the first caller of an open key", func() error {
				return callers("open", service.TransitCallerEntry{PrincipalID: listed, Operations: both})
			}},
			{"raising the oldest version to read with", func() error { return version("newer", 2, 2) }},
			{"raising the oldest version to write with", func() error { return version("low", 2, 1) }},
			{"another rotation period on a key without callers", func() error {
				period := int64(30 * 24 * 3600)
				_, err := svc.ConfigureKey(ctx, me, transitScope, "unlisted", service.ConfigureTransitKeyRequest{RotationPeriodSeconds: &period})
				return err
			}},
			{"retiring an active key", func() error { return change("unlisted", "retire") }},
			{"letting a caller write with a retired key", func() error {
				return callers("reader", service.TransitCallerEntry{PrincipalID: listed, Operations: both})
			}},
			{"writing with an older version on a retired key", func() error { return version("reader", 1, 1) }},
			{"an older version for a caller who only makes data keys", func() error { return version("datakeys", 1, 1) }},
			{"disabling a key", func() error { return change("held", "disable") }},
			{"widening the callers of a disabled key", func() error { return callers("spare", service.TransitCallerEntry{PrincipalID: user, Operations: both}) }},
		})
		execRaw(t, db, `UPDATE transit_keys SET state = 'active' WHERE name = 'held'`)
		wantHeld(t, db, alice, state, []heldChange{
			{"giving a listed caller an operation", func() error {
				return callers("held", service.TransitCallerEntry{PrincipalID: listed, Operations: both})
			}},
			{"listing another caller", func() error {
				return callers("held", service.TransitCallerEntry{PrincipalID: listed, Operations: both}, service.TransitCallerEntry{PrincipalID: user, Operations: both})
			}},
			{"clearing the list of callers", func() error { return callers("held") }},
			{"reading with an older version", func() error { return version("old", 2, 1) }},
			{"rewrapping from an older version", func() error { return version("rewraps", 2, 1) }},
			{"signing with an older version", func() error { return version("signs", 1, 1) }},
			{"a MAC with an older version", func() error { return version("macs", 1, 1) }},
			{"enabling a retired key whose caller may write", func() error { return change("reader", "enable") }},
			{"writing with an older version", func() error { return version("old", 1, 1) }},
			{"enabling a disabled key", func() error { return change("off", "enable") }},
			{"retiring a disabled key", func() error { return change("off-too", "retire") }},
			{"enabling a retired key", func() error { return change("ended", "enable") }},
		})

		wantFree(t, []heldChange{{"an older version to write with for a caller who only rewraps", func() error { return version("rewraps", 1, 1) }}})

		// An account incident covers what that person receives.
		closeIncidentRows(t, db)
		openIncidentRow(t, db, domain.IncidentScopeAccount, user, "org_a")
		must(callers("ended", service.TransitCallerEntry{PrincipalID: listed, Operations: []string{"decrypt"}}))
		wantFree(t, []heldChange{{"giving somebody else an operation", func() error {
			return callers("ended", service.TransitCallerEntry{PrincipalID: listed, Operations: both})
		}}})
		wantHeld(t, db, alice, state, []heldChange{
			{"listing the person", func() error {
				return callers("ended", service.TransitCallerEntry{PrincipalID: listed, Operations: both}, service.TransitCallerEntry{PrincipalID: user, Operations: both})
			}},
		})
		must(callers("ended", service.TransitCallerEntry{PrincipalID: listed, Operations: both}))
		wantHeld(t, db, alice, state, []heldChange{{"opening the key to everybody", func() error { return callers("ended") }}})
		// Somebody who may use keys on the whole instance is in nobody's org.
		closeIncidentRows(t, db)
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_tr_instance', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, created_at) VALUES ('g_tr_instance', 'usr_tr_instance', 'crypto-use', `+ts+`)`)
		openIncidentRow(t, db, domain.IncidentScopeAccount, "usr_tr_instance", "")
		must(change("ended", "disable"))
		for _, state := range []string{"none", "contained"} { // released, the subject may use it again
			execRaw(t, db, `UPDATE principals SET containment_state = '`+state+`' WHERE id = 'usr_tr_instance'`)
			if err := change("ended", "enable"); !errors.Is(err, service.ErrIncidentHold) {
				t.Errorf("enabling a key the subject may use, containment %s = %v, want ErrIncidentHold", state, err)
			}
		}
		closeIncidentRows(t, db)
		openIncidentRow(t, db, domain.IncidentScopeAccount, other, "org_a")
		wantFree(t, []heldChange{{"enabling a key the subject may not use", func() error { return change("ended", "enable") }}})
	})
}

// A secret made config is readable for everybody with read.
func TestIncidentHoldsMakingASecretReadable(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		setup := func() (definitionsFixture, func(string) error, func() string) {
			t.Helper()
			// The reveal gate counts attempts for each key in the whole process.
			label := "heldclass" + strconv.FormatInt(incidentRows.Add(1), 10)
			f := seedDefinitionsProject(t, db, label, true)
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, created_at) VALUES ('g_`+label+`', 'usr_alice', 'reveal', 'org_a', '`+string(f.project)+`', `+ts+`)`)
			classify := func(classification string) error {
				_, _, err := keySvc(t, db).Reclassify(t.Context(), service.LocalPrincipal(alice), f.scope(), f.key, classification)
				return err
			}
			return f, classify, func() string {
				t.Helper()
				return queryString(t, db, `SELECT classification FROM keys WHERE id = '`+f.key+`'`)
			}
		}
		f, classify, state := setup()
		openIncidentRow(t, db, domain.IncidentScopeProject, string(f.project), string(orgA))
		wantFree(t, []heldChange{{"making a value secret", func() error { return classify("secret") }}})
		wantHeld(t, db, alice, state, []heldChange{{"making a secret readable", func() error { return classify("config") }}})

		// An account incident covers it when the subject reads something in the project.
		for i, c := range []struct {
			name, grant string // capability, org, project and environment
			rule        domain.Capability
			contained   bool
			held        bool
		}{
			{"reads one environment", `'read', 'org_a', 'PROJECT', 'ENV'`, "", false, true},
			{"reads the project, contained now", `'read', 'org_a', 'PROJECT', NULL`, "", true, true},
			{"reads the org", `'read', 'org_a', NULL, NULL`, "", false, true},
			{"reads by a rule", "", domain.CapRead, false, true},
			{"reads by temporary access", `'read', 'org_a', 'PROJECT', 'ENV'`, "", false, true},
			{"reads by temporary access, contained now", `'read', 'org_a', 'PROJECT', 'ENV'`, "", true, true},
			{"reads another project", `'read', 'org_a', 'prj_a1', NULL`, "", false, false},
			{"reads by a rule for an environment that does not exist yet", "", domain.CapRead, false, false},
			{"reads by a rule on all environments but those of now", "", domain.CapRead, false, true},
			{"pins only", `'pin', 'org_a', 'PROJECT', NULL`, "", false, false},
			{"edits by a rule only", "", domain.CapEdit, false, false},
		} {
			closeIncidentRows(t, db)
			f, classify, state := setup()
			id := "usr_class_" + strconv.Itoa(i)
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+id+`', 'human', `+ts+`)`)
			if c.grant != "" {
				at := strings.NewReplacer("PROJECT", string(f.project), "ENV", f.env).Replace(c.grant)
				if strings.Contains(c.name, "temporary") {
					execRaw(t, db, `INSERT INTO access_requests (id, org_id, project_id, environment_id, policy_id, policy_version, requester_principal_id, capabilities, duration_seconds, reason, state, created_at, review_expires_at) VALUES ('ar_`+id+`', 'org_a', '`+string(f.project)+`', '`+f.env+`', 'pol_a', 1, '`+id+`', '["read"]', 3600, 'org a', 'granted', `+ts+`, `+ts+`)`)
					execRaw(t, db, `INSERT INTO access_grants (id, principal_id, request_id, created_at, expires_at, capability, org_id, project_id, env_id) VALUES ('g_`+id+`', '`+id+`', 'ar_`+id+`', `+ts+`, '2099-01-01T00:00:00.000000Z', `+at+`)`)
				} else {
					execRaw(t, db, `INSERT INTO grants (id, principal_id, created_at, capability, org_id, project_id, env_id) VALUES ('g_`+id+`', '`+id+`', `+ts+`, `+at+`)`)
				}
			}
			if c.rule != "" {
				where := domain.Where{Projects: []domain.ProjectID{f.project}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll}
				if strings.Contains(c.name, "does not exist yet") {
					where.EnvMode, where.EnvNames = domain.AxisOnly, []string{"future"}
				}
				if strings.Contains(c.name, "but those of now") {
					where.EnvNames = strings.Fields(queryStrings(t, db, `SELECT name || ' ' FROM environments WHERE project_id = '`+string(f.project)+`'`))
				}
				if _, err := (&service.Rules{DB: db}).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: domain.PrincipalID(id), Capability: c.rule, Org: orgA,
					Where: where}); err != nil {
					t.Fatal(err)
				}
			}
			if err := classify("secret"); err != nil {
				t.Fatal(err)
			}
			if c.contained {
				execRaw(t, db, `UPDATE principals SET containment_state = 'contained' WHERE id = '`+id+`'`)
			}
			openIncidentRow(t, db, domain.IncidentScopeAccount, id, "org_a")
			err := classify("config")
			if held := errors.Is(err, service.ErrIncidentHold); held != c.held || !held && err != nil {
				t.Errorf("%s: making a secret readable = %v, want held %v", c.name, err, c.held)
			}
			if got := state(); (got == "config") == c.held {
				t.Errorf("%s: the key is %s, held %v", c.name, got, c.held)
			}
		}

		// The subject's incident may be on a later page of open ones.
		closeIncidentRows(t, db)
		f, classify, _ = setup()
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_class_last', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, created_at, capability, org_id, project_id) VALUES ('g_usr_class_last', 'usr_class_last', `+ts+`, 'read', 'org_a', '`+string(f.project)+`')`)
		if err := classify("secret"); err != nil {
			t.Fatal(err)
		}
		rows := make([]string, 0, domain.MaxIncidentPage+1)
		for i := range domain.MaxIncidentPage {
			rows = append(rows, `('inc_page_`+strconv.Itoa(10000+i)+`', 'account', 'usr_absent_`+strconv.Itoa(i)+`', 'org_a', 'usr_x', `+ts+`)`)
		}
		rows = append(rows, `('inc_page_z', 'account', 'usr_class_last', 'org_a', 'usr_x', `+ts+`)`)
		execRaw(t, db, `INSERT INTO incidents (id, scope_kind, scope_id, org_id, opened_by, opened_at) VALUES `+strings.Join(rows, ", "))
		if err := classify("config"); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("the subject of the last of many incidents = %v, want ErrIncidentHold", err)
		}
	})
}

// A clone gives access to whoever reaches the new environment and not its source with
// the same capability.
func TestIncidentHoldsClonesForWhoeverGains(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedDefinitionsProject(t, db, "heldclone", true)
		source := queryString(t, db, `SELECT name FROM environments WHERE id = '`+f.env+`'`)
		envs := cloneSvc(t, db)
		other, err := envs.CreateConfirming(t.Context(), service.LocalPrincipal(alice), f.scope(), "other", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Everywhere but in the source, and only there. A machine's rule names its
		// environments, so a machine gains by a name and never by a clone alone.
		elsewhere := domain.Where{EnvMode: domain.AxisAll, EnvNames: []string{source}, KeyMode: domain.AxisAll}
		there := domain.Where{EnvMode: domain.AxisOnly, EnvNames: []string{source}, KeyMode: domain.AxisAll}
		inFolder := func(where domain.Where, folder string) domain.Where {
			where.KeyMode, where.Keys = domain.AxisOnly, map[domain.ProjectID][]domain.RuleKeyItem{f.project: {folderItem(folder)}}
			return where
		}
		type rule struct {
			capability domain.Capability
			where      domain.Where
		}
		for i, c := range []struct {
			name  string
			rules []rule
			grant string // capability, project and environment of one grant
			held  bool
		}{
			{"reads elsewhere", []rule{{domain.CapRead, elsewhere}}, "", true},
			{"reads elsewhere, holds another capability there", []rule{{domain.CapRead, elsewhere}}, `'pin', '` + string(f.project) + `', '` + f.env + `'`, true},
			{"reads elsewhere, also by a grant", []rule{{domain.CapRead, elsewhere}}, `'read', '` + string(f.project) + `', '` + other.ID + `'`, true},
			{"edits elsewhere, reads there", []rule{{domain.CapEdit, elsewhere}, {domain.CapRead, there}}, "", true},
			{"edits other keys there", []rule{{domain.CapEdit, inFolder(elsewhere, "one")}, {domain.CapEdit, inFolder(there, "two")}, {domain.CapRead, there}}, "", true},
			{"edits all keys there", []rule{{domain.CapEdit, inFolder(elsewhere, "one")}, {domain.CapEdit, there}, {domain.CapRead, there}}, "", false},
			{"reads the project by a grant", []rule{{domain.CapRead, elsewhere}}, `'read', '` + string(f.project) + `', NULL`, false},
		} {
			n := strconv.Itoa(i)
			id := "usr_clone_" + n
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+id+`', 'human', `+ts+`)`)
			if c.grant != "" {
				execRaw(t, db, `INSERT INTO grants (id, principal_id, org_id, created_at, capability, project_id, env_id) VALUES ('g_clone_`+n+`', '`+id+`', 'org_a', `+ts+`, `+c.grant+`)`)
			}
			for _, r := range c.rules {
				r.where.Projects = []domain.ProjectID{f.project}
				if _, err := (&service.Rules{DB: db}).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: domain.PrincipalID(id), Capability: r.capability, Org: orgA, Where: r.where}); err != nil {
					t.Fatalf("%s: rule: %v", c.name, err)
				}
			}
			for _, incident := range []struct {
				kind       domain.IncidentScopeKind
				scope, org string
			}{{domain.IncidentScopeProject, string(f.project), "org_a"}, {domain.IncidentScopeAccount, id, "org_a"}, {domain.IncidentScopeAccount, id, ""}, {domain.IncidentScopeAccount, id, "org_gone"}} {
				row := openIncidentRow(t, db, incident.kind, incident.scope, incident.org)
				made, _, err := envs.CloneConfirming(t.Context(), service.LocalPrincipal(alice), f.scope(), "copy", f.env, nil, nil)
				if held := errors.Is(err, service.ErrIncidentHold); held != c.held || !held && err != nil {
					t.Errorf("%s, %s incident of %q: cloning = %v, want held %v", c.name, incident.kind, incident.org, err, c.held)
				}
				execRaw(t, db, `UPDATE incidents SET status = 'closed', closed_by = 'usr_x', closed_at = `+ts+` WHERE id = '`+row+`'`)
				if err == nil {
					if err := envs.DeleteConfirming(t.Context(), service.LocalPrincipal(alice), scopeEnv(orgA, f.project, domain.EnvID(made.ID)), nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			execRaw(t, db, `DELETE FROM rule_items WHERE rule_id IN (SELECT id FROM rules WHERE principal_id = '`+id+`')`)
			execRaw(t, db, `DELETE FROM rules WHERE principal_id = '`+id+`'`)
		}

		// Each of several people who gain is asked for.
		elsewhere.Projects = []domain.ProjectID{f.project}
		var gaining []string
		for i := range 4 {
			id := "usr_clones_" + strconv.Itoa(i)
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+id+`', 'human', `+ts+`)`)
			if _, err := (&service.Rules{DB: db}).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: domain.PrincipalID(id), Capability: domain.CapRead, Org: orgA, Where: elsewhere}); err != nil {
				t.Fatal(err)
			}
			gaining = append(gaining, id)
		}
		// An incident without an org is about its own subject only.
		uninvolved := openIncidentRow(t, db, domain.IncidentScopeAccount, "usr_absent", "org_gone")
		if _, _, err := envs.CloneConfirming(t.Context(), service.LocalPrincipal(alice), f.scope(), "uninvolved", f.env, nil, nil); err != nil {
			t.Errorf("a clone during the incident of somebody uninvolved: %v", err)
		}
		execRaw(t, db, `UPDATE incidents SET status = 'closed', closed_by = 'usr_x', closed_at = `+ts+` WHERE id = '`+uninvolved+`'`)
		for _, id := range gaining {
			closeIncidentRows(t, db)
			openIncidentRow(t, db, domain.IncidentScopeAccount, id, "org_a")
			if _, _, err := envs.CloneConfirming(t.Context(), service.LocalPrincipal(alice), f.scope(), "copy", f.env, nil, nil); !errors.Is(err, service.ErrIncidentHold) {
				t.Errorf("a clone that gives %s and others access = %v, want ErrIncidentHold", id, err)
			}
		}
	})
}

func TestIncidentHoldsFileTargetKeys(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		admin, svc := fileTargetAdmin(t, db), fileTargetSvc(db)
		sa, _ := reportingWorkload(t, db, "held-sync", envScope(envA1))
		target, err := svc.Create(t.Context(), admin, prjScope(), service.FileTargetInput{
			EnvironmentID: string(envA1), Name: "held-host", ServiceAccountID: sa.ID,
			KeySelection: service.AdapterKeySelection{Names: []string{"DATABASE_PASSWORD", "DATABASE_URL"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		selectKeys := func(names ...string) error {
			current, err := svc.Get(t.Context(), admin, prjScope(), target.ID)
			if err != nil {
				return err
			}
			_, err = svc.UpdateKeys(t.Context(), admin, prjScope(), target.ID, current.Generation, nil, service.AdapterKeySelection{Names: names})
			return err
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		wantFree(t, []heldChange{
			{"selecting the same keys", func() error { return selectKeys("DATABASE_PASSWORD", "DATABASE_URL") }},
			{"selecting fewer keys", func() error { return selectKeys("DATABASE_URL") }},
		})
		wantHeld(t, db, identAdmin, func() string {
			t.Helper()
			return queryStrings(t, db, `SELECT key_id || ' ' FROM file_target_keys ORDER BY key_id`)
		}, []heldChange{
			{"swapping one key for another", func() error { return selectKeys("DATABASE_PASSWORD") }},
			{"selecting one key more", func() error { return selectKeys("DATABASE_PASSWORD", "DATABASE_URL") }},
		})
	})
}

func TestIncidentHoldsPinsToEarlierSecrets(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db) // revision 1
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": "postgres://dev-v2"})
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": "postgres://dev-v3"})
		for _, c := range []string{"pin", "reveal-history"} {
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_hold_`+c+`', '`+string(identAdmin)+`', '`+c+`', 'org_a', 'prj_a1', 'env_a1', `+ts+`)`)
		}
		seedOrigins(t, db)
		pins := &service.Pins{DB: db, Keyring: probeKeyring(t, db)}
		historian, _ := reportingWorkload(t, db, "historian", envScope(envA1))
		plain, _ := reportingWorkload(t, db, "plain", envScope(envA1))
		// May reveal the current secrets too, so the current revision is nothing new.
		revealer, _ := reportingWorkload(t, db, "revealer", envScope(envA1))
		for _, c := range []string{"reveal", "reveal-history"} {
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_hold_both_`+c+`', '`+string(revealer.Principal)+`', '`+c+`', 'org_a', 'prj_a1', 'env_a1', `+ts+`)`)
		}
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_hold_history_prod', '`+string(plain.Principal)+`', 'reveal-history', 'org_a', 'prj_a1', 'env_prod', `+ts+`)`)
		// Somebody else who may pin, and may lose that.
		const author = domain.PrincipalID("usr_held_author")
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_held_author', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) SELECT 'g_author_' || id, 'usr_held_author', capability, org_id, project_id, env_id, created_at FROM grants WHERE principal_id = '`+string(identAdmin)+`'`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_hold_history', '`+string(historian.Principal)+`', 'reveal-history', 'org_a', 'prj_a1', 'env_a1', `+ts+`)`)
		pin := func(workload domain.PrincipalID, revision int64) error {
			_, err := pins.Set(t.Context(), service.LocalPrincipal(identAdmin), envScope(envA1), service.SetPinRequest{WorkloadPrincipalID: workload, Revision: revision})
			return err
		}
		if err := pin(historian.Principal, 2); err != nil {
			t.Fatal(err)
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		wantFree(t, []heldChange{
			{"renewing a pin", func() error { return pin(historian.Principal, 2) }},
			{"pinning a workload that may not reveal history here", func() error { return pin(plain.Principal, 1) }},
			{"pinning the current revision for a workload that may reveal it", func() error { return pin(revealer.Principal, 3) }},
		})
		wantHeld(t, db, identAdmin, func() string {
			t.Helper()
			return queryStrings(t, db, `SELECT workload_principal_id || revision || ' ' FROM revision_pins ORDER BY workload_principal_id`)
		}, []heldChange{
			{"pinning an earlier revision", func() error { return pin(historian.Principal, 1) }},
			{"pinning a revision whose secrets show once it is no longer current", func() error { return pin(historian.Principal, 3) }},
		})

		// Nobody reauthenticates for a held pin.
		pins.Auth = authWithWindow(db)
		person := service.Bearer(mintStrongSession(t, db, identAdmin))
		setAsPerson := func(workload domain.PrincipalID) error {
			_, err := pins.Set(t.Context(), person, envScope(envA1), service.SetPinRequest{WorkloadPrincipalID: workload, Revision: 1})
			return err
		}
		if err := setAsPerson(historian.Principal); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("a held pin without reauthentication = %v, want ErrIncidentHold", err)
		}
		if err := setAsPerson(plain.Principal); !errors.Is(err, service.ErrNoReauthWindow) {
			t.Errorf("a pin that is not held, without reauthentication = %v, want ErrNoReauthWindow", err)
		}
		pins.Auth = nil
		execRaw(t, db, `UPDATE grants SET env_id = 'env_prod' WHERE principal_id = 'usr_held_author' AND capability = 'reveal-history'`)
		if _, err := pins.Set(t.Context(), service.LocalPrincipal(author), envScope(envA1), service.SetPinRequest{WorkloadPrincipalID: historian.Principal, Revision: 1}); !errors.Is(err, domain.ErrUnauthorized) && !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("an earlier revision pinned without reveal-history = %v, want the refusal of the authority", err)
		}
		execRaw(t, db, `UPDATE grants SET env_id = 'env_a1' WHERE principal_id = 'usr_held_author' AND capability = 'reveal-history'`)

		// Somebody without reveal-history pins the current revision: delivery stops showing its
		// secrets once it is no longer current, until somebody who has it sets the pin again.
		if _, err := pins.Release(t.Context(), service.LocalPrincipal(identAdmin), envScope(envA1), historian.Principal); err != nil {
			t.Fatal(err)
		}
		execRaw(t, db, `UPDATE grants SET env_id = 'env_prod' WHERE principal_id = 'usr_held_author' AND capability = 'reveal-history'`)
		wantFree(t, []heldChange{{"pinning the current revision without reveal-history", func() error {
			_, err := pins.Set(t.Context(), service.LocalPrincipal(author), envScope(envA1), service.SetPinRequest{WorkloadPrincipalID: historian.Principal, Revision: 3})
			return err
		}}})
		if err := pin(historian.Principal, 3); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("setting that pin again with reveal-history = %v, want ErrIncidentHold", err)
		}
		// Delivery asks for the person's grants and not for their session.
		weak := service.Bearer(seedSessionFactors(t, db, identAdmin, `["password"]`))
		if _, err := pins.Set(t.Context(), weak, envScope(envA1), service.SetPinRequest{WorkloadPrincipalID: historian.Principal, Revision: 3}); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("setting it again in a session without a second factor = %v, want ErrIncidentHold", err)
		}
		execRaw(t, db, `UPDATE grants SET env_id = 'env_a1' WHERE principal_id = 'usr_held_author' AND capability = 'reveal-history'`)

		// A value that was config then and is secret now.
		if _, err := pins.Release(t.Context(), service.LocalPrincipal(identAdmin), envScope(envA1), plain.Principal); err != nil {
			t.Fatal(err)
		}
		execRaw(t, db, `UPDATE keys SET classification = 'secret' WHERE name = 'DATABASE_URL' AND project_id = 'prj_a1'`)
		if err := pin(plain.Principal, 2); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("pinning a revision in which a secret was config = %v, want ErrIncidentHold", err)
		}
		execRaw(t, db, `UPDATE keys SET classification = 'config' WHERE name = 'DATABASE_URL' AND project_id = 'prj_a1'`)

		// An environment whose revisions hold no secret shows none, whoever reads its history.
		calm, err := cloneSvc(t, db).CreateConfirming(t.Context(), service.LocalPrincipal(custodian), prjScope(), "calm", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []domain.PrincipalID{identAdmin, historian.Principal} {
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) SELECT 'g_calm_' || id, principal_id, capability, org_id, project_id, '`+calm.ID+`', created_at FROM grants WHERE principal_id = '`+string(p)+`' AND env_id = 'env_a1'`)
		}
		for _, value := range []string{"postgres://calm-1", "postgres://calm-2"} {
			publishDeliveryValues(t, db, domain.EnvID(calm.ID), map[string]string{"DATABASE_URL": value})
		}
		for name, back := range map[string]int64{"an earlier": 1, "the current": 0} {
			revision := latestRevision(t, db, calm.ID) - back
			wantFree(t, []heldChange{{"pinning " + name + " revision without secrets", func() error {
				_, err := pins.Set(t.Context(), service.LocalPrincipal(identAdmin), envScope(domain.EnvID(calm.ID)), service.SetPinRequest{WorkloadPrincipalID: historian.Principal, Revision: revision})
				return err
			}}})
		}

		// Delivery refuses a pin whose author lost what setting it needs, so setting the same
		// one again starts it.
		for _, lost := range []string{"reveal-history", "pin"} {
			if _, err := pins.Release(t.Context(), service.LocalPrincipal(identAdmin), envScope(envA1), historian.Principal); err != nil {
				t.Fatal(err)
			}
			closeIncidentRows(t, db)
			if _, err := pins.Set(t.Context(), service.LocalPrincipal(author), envScope(envA1), service.SetPinRequest{WorkloadPrincipalID: historian.Principal, Revision: 1}); err != nil {
				t.Fatal(err)
			}
			openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
			execRaw(t, db, `UPDATE grants SET env_id = 'env_prod' WHERE principal_id = 'usr_held_author' AND capability = '`+lost+`'`)
			denied := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'grant.denied'`)
			if err := pin(historian.Principal, 1); !errors.Is(err, service.ErrIncidentHold) {
				t.Errorf("setting a pin again whose author lost %s = %v, want ErrIncidentHold", lost, err)
			}
			if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'grant.denied'`); n != denied {
				t.Errorf("asking whether the pin delivers recorded %d denials", n-denied)
			}
			execRaw(t, db, `UPDATE grants SET env_id = 'env_a1' WHERE principal_id = 'usr_held_author' AND capability = '`+lost+`'`)
		}
	})
}

// A mapping gives access like a grant, so it asks for the same session: a responder of
// the whole instance has stepped up in it.
func TestIncidentHoldsSCIMMappingsWithoutStepUp(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := localsocket.WithPublic(t.Context(), false)
		setInstanceStepUp(t, db, true)
		scim := scimSvc(db)
		binding, token := newSCIMBinding(t, db, "idp-held")
		wire := service.SCIMCredentialActor(token, binding)
		user, err := scim.CreateUser(ctx, wire, orgA, binding, service.DesiredUser{Active: true, UserName: "held@example.test", ExternalID: "held", SubjectRaw: "held"})
		if err != nil {
			t.Fatal(err)
		}
		groups := map[string]string{}
		for name, members := range map[string][]string{"Empty": nil, "Readers": {user.ID}} {
			group, err := scim.CreateGroup(ctx, wire, orgA, binding, service.DesiredGroup{DisplayName: name, Members: members})
			if err != nil {
				t.Fatal(err)
			}
			groups[name] = group.ID
		}
		const maker = domain.PrincipalID("usr_held_mapper")
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_held_mapper', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_held_mapper_mm', 'usr_held_mapper', 'manage-members', 'org_a', `+ts+`), ('g_held_mapper_cr', 'usr_held_mapper', 'credential-reset', NULL, `+ts+`)`)
		seedOrigins(t, db)
		const session = "ses_held_mapper"
		actor := service.Bearer(cliSessionFor(t, db, maker, session))
		mapping := func(group string, template domain.Template) error {
			_, err := scim.CreateMapping(ctx, actor, orgA, binding, service.SCIMMappingSpec{GroupID: group, Template: template, ProjectID: string(prjA1)})
			return err
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		if err := mapping(groups["Empty"], domain.TemplateViewer); err != nil {
			t.Errorf("mapping a group without members: %v", err)
		}
		if _, err := grantSvc(db).Create(ctx, actor, service.GrantSpec{Target: reader, Capability: domain.CapPin, Scope: prjScope()}); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a direct grant before the step-up = %v, want ErrIncidentHold", err)
		}
		if err := mapping(groups["Readers"], domain.TemplateViewer); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a mapping before the step-up = %v, want ErrIncidentHold", err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM grants WHERE org_id = 'org_a' AND principal_id = (SELECT principal_id FROM accounts WHERE id = '`+accountOf(t, db, user.ID)+`')`); n != 0 {
			t.Fatalf("the refused mapping gave %d grants", n)
		}
		stampStepUp(t, db, session)
		if err := mapping(groups["Readers"], domain.TemplateViewer); err != nil {
			t.Fatalf("a mapping after the step-up: %v", err)
		}
	})
}

// A rule on all environments also reaches one that is created later, and creating it asks
// nobody. So a move that the rule gains by is held although it shows nothing today.
func TestIncidentHoldsMovesThatShowLater(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx, actor := t.Context(), service.LocalPrincipal(alice)
		f := seedDefinitionsProject(t, db, "heldlater", true)
		project := domain.Scope{Org: orgA, Project: f.project}
		keys, svc := keySvc(t, db), definitionsService(t, db)
		key := queryString(t, db, `SELECT id FROM keys WHERE project_id = '`+string(f.project)+`' AND name = 'BASE_KEY'`)
		move := func(to string) error {
			_, err := keys.UpdateMetadata(ctx, actor, project, key, service.KeyMetadataUpdate{FolderPath: &to}, nil)
			return err
		}
		if err := move("kept"); err != nil {
			t.Fatal(err)
		}
		now := strings.Fields(queryStrings(t, db, `SELECT name || ' ' FROM environments WHERE project_id = '`+string(f.project)+`'`))
		for id, where := range map[string]domain.Where{
			"usr_later_all":  {EnvMode: domain.AxisAll, EnvNames: now, KeyMode: domain.AxisAll, Keys: map[domain.ProjectID][]domain.RuleKeyItem{f.project: {folderItem("kept")}}},
			"usr_later_only": {EnvMode: domain.AxisOnly, EnvNames: []string{"future"}, KeyMode: domain.AxisOnly, Keys: map[domain.ProjectID][]domain.RuleKeyItem{f.project: {folderItem("open"), folderItem("other")}}},
		} {
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+id+`', 'human', `+ts+`)`)
			where.Projects = []domain.ProjectID{f.project}
			if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: domain.PrincipalID(id), Capability: domain.CapEdit, Org: orgA, Where: where}); err != nil {
				t.Fatal(err)
			}
		}
		apply := func(to string) func() error {
			t.Helper()
			bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
			for i := range bundle.Keys {
				if bundle.Keys[i].Name == "BASE_KEY" {
					bundle.Keys[i].FolderPath = to
				}
			}
			plan := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
			return func() error {
				_, err := svc.Apply(ctx, actor, f.scope(), plan.ID, service.ApplyOptions{})
				return err
			}
		}
		state := func() string {
			t.Helper()
			return queryString(t, db, `SELECT folder_path FROM keys WHERE id = '`+key+`'`)
		}
		for _, incident := range []struct {
			kind  domain.IncidentScopeKind
			scope string
		}{{domain.IncidentScopeProject, string(f.project)}, {domain.IncidentScopeAccount, "usr_later_all"}} {
			closeIncidentRows(t, db)
			openIncidentRow(t, db, incident.kind, incident.scope, string(orgA))
			wantHeld(t, db, alice, state, []heldChange{{"moving the key out of the excepted folder", func() error { return move("open") }}})
			wantFree(t, []heldChange{
				{"moving it between folders that the rule covers", func() error { return move("other") }},
				{"moving it back into the excepted folder", func() error { return move("kept") }},
			})
			wantHeld(t, db, alice, state, []heldChange{{"an apply that moves it out", apply("open")}})
			wantFree(t, []heldChange{{"an apply that moves it back", apply("kept")}})
		}
		// Somebody whose rule lists names gains by a name, which is asked for then.
		closeIncidentRows(t, db)
		openIncidentRow(t, db, domain.IncidentScopeAccount, "usr_later_only", string(orgA))
		wantFree(t, []heldChange{{"a move for somebody who reaches no environment yet", func() error { return move("open") }}})
		// Confirming who gains takes a member manager.
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, created_at) VALUES ('g_later_mm', 'usr_alice', 'manage-members', 'org_a', '`+string(f.project)+`', `+ts+`)`)
		if _, err := cloneSvc(t, db).CreateConfirming(ctx, actor, project, "future", nil, []domain.PrincipalID{"usr_later_only"}); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("creating the environment that the rule names = %v, want ErrIncidentHold", err)
		}
	})
}
