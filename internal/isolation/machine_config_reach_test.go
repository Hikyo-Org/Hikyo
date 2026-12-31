package isolation

import (
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// wideningPayloads reads what each audited widening of a machine made reachable,
// oldest first, as config, current and historical environments.
func wideningPayloads(t *testing.T, db *store.DB, p domain.PrincipalID) [][3][]string {
	t.Helper()
	var out [][3][]string
	for _, raw := range strings.Split(strings.TrimSuffix(queryStrings(t, db, `SELECT CAST(payload AS TEXT) || '|' FROM audit_tenant_events WHERE type = 'identity.grant_widened' ORDER BY id`), "|"), "|") {
		var payload struct {
			Target     domain.PrincipalID `json:"target_principal"`
			Config     []string           `json:"newly_reachable_config"`
			Current    []string           `json:"newly_reachable_current"`
			Historical []string           `json:"newly_reachable_historical"`
		}
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatalf("audit payload %q: %v", raw, err)
		}
		if payload.Target == p {
			out = append(out, [3][]string{payload.Config, payload.Current, payload.Historical})
		}
	}
	return out
}

// Newly reachable config values pass the machine widening gate (#1630). A grant
// and an environment rename are refused without the caller's own `read`, a grant
// also without `manage-identities`. A grant, a rule and a rename are refused
// without a reauthentication, leave nothing behind, and are audited once accepted.
func TestMachineConfigReachIsGated(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		ctx := t.Context()
		identities := identitySvc(db)
		sa, err := identities.CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), "config-reader", domain.ClassAutomation)
		if err != nil {
			t.Fatal(err)
		}
		read := service.GrantSpec{Target: sa.Principal, Capability: domain.CapRead, Scope: envScope(envA1)}

		// Manages members org-wide and this project's identities, but cannot
		// read: it may not hand a machine what it cannot see.
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_blind', 'human', `+ts+`)`)
		for _, c := range []struct{ id, capability, project string }{{"g_blind_mm", "manage-members", "NULL"}, {"g_blind_mi", "manage-identities", "'prj_a1'"}} {
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, created_at) VALUES ('`+c.id+`', 'usr_blind', '`+c.capability+`', 'org_a', `+c.project+`, `+ts+`)`)
		}
		blind := service.Bearer(sessionWithWindows(t, db, "usr_blind", envA1))
		var detail interface{ SafeDetail() string }
		if _, err := grantSvcWithAuth(db).Create(ctx, blind, read); !errors.Is(err, service.ErrDisclosureAuthority) || !strings.Contains(err.Error(), "read over") ||
			!errors.As(err, &detail) || !strings.Contains(detail.SafeDetail(), "your own read grant on each environment that this concerns") || strings.Contains(detail.SafeDetail(), string(envA1)) {
			t.Fatalf("grant by a caller without read = %v, want the read disclosure refusal, without the environment on the wire", err)
		}
		// The converse: reads and manages members, but not this project's identities.
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_member_reader', 'human', `+ts+`)`)
		for _, c := range []string{"manage-members", "read"} {
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, created_at) VALUES ('g_reader_`+c+`', 'usr_member_reader', '`+c+`', 'org_a', NULL, `+ts+`)`)
		}
		reader := service.Bearer(sessionWithWindows(t, db, "usr_member_reader", envA1))
		if _, err := grantSvcWithAuth(db).Create(ctx, reader, read); !errors.Is(err, service.ErrDisclosureAuthority) || !strings.Contains(err.Error(), "manage-identities over") ||
			!errors.As(err, &detail) || !strings.Contains(detail.SafeDetail(), "your own manage-identities grant on the project") {
			t.Fatalf("grant by a caller without manage-identities = %v, want that refusal, named on the wire", err)
		}
		if _, err := grantSvcWithAuth(db).Create(ctx, service.LocalPrincipal(identAdmin), read); !errors.Is(err, service.ErrReauthRequired) {
			t.Fatalf("grant without a reauthentication = %v, want ErrReauthRequired", err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM grants WHERE principal_id = '`+string(sa.Principal)+`'`); n != 0 {
			t.Fatalf("refused grants wrote %d rows", n)
		}

		rules := &service.Rules{DB: db, Auth: authWithWindow(db)}
		rule := service.RuleSpec{Target: sa.Principal, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"staging"}, KeyMode: domain.AxisAll}}
		if _, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), rule); err != nil {
			t.Fatalf("a rule naming no environment yet widens nothing: %v", err)
		}
		listed := rule
		listed.Where.EnvMode, listed.Where.EnvNames = domain.AxisOnly, nil
		listed.Where.Envs = map[domain.ProjectID][]domain.EnvID{prjA1: {envA1}}
		if _, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), listed); !errors.Is(err, service.ErrReauthRequired) {
			t.Fatalf("read-only rule without a reauthentication = %v, want ErrReauthRequired", err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM rules WHERE principal_id = '`+string(sa.Principal)+`'`); n != 1 {
			t.Fatalf("rules after a refused one = %d, want 1", n)
		}

		// Renaming an environment into the rule's name gives the machine its
		// config values: refused without a window, then accepted with one.
		for _, c := range []string{"definitions-edit", "read", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ren_"+c+"', 'usr_idrev', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
		}
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_blind_de', 'usr_blind', 'definitions-edit', 'org_a', 'prj_a1', NULL, "+ts+")")
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		confirm := []domain.PrincipalID{sa.Principal}
		windowed := service.Bearer(sessionWithWindows(t, db, identRevatr, envA1))
		if _, err := envs.RenameConfirming(ctx, blind, envScope(envA1), "staging", nil, confirm); !errors.Is(err, service.ErrDisclosureAuthority) || !strings.Contains(err.Error(), "read over") {
			t.Fatalf("rename by a caller without read = %v, want the read disclosure refusal", err)
		}
		if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(identRevatr), envScope(envA1), "staging", nil, confirm); !errors.Is(err, service.ErrReauthRequired) {
			t.Fatalf("rename giving a machine read, without a window = %v, want ErrReauthRequired", err)
		}
		if reachesEnv(t, db, sa.Principal, envScope(envA1)) {
			t.Fatal("a refused rename widened the machine")
		}
		if _, err := envs.RenameConfirming(ctx, windowed, envScope(envA1), "staging", nil, confirm); err != nil {
			t.Fatalf("rename under a window: %v", err)
		}
		if !reachesEnv(t, db, sa.Principal, envScope(envA1)) {
			t.Fatal("the accepted rename gave the machine nothing")
		}

		// A grant and a rule audit the same.
		if _, err := grantSvcWithAuth(db).Create(ctx, windowedActor(t, db), service.GrantSpec{Target: sa.Principal, Capability: domain.CapRead, Scope: envScope(envProd)}); err != nil {
			t.Fatalf("grant under a window: %v", err)
		}
		ruled, err := identities.CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), "rule-reader", domain.ClassAutomation)
		if err != nil {
			t.Fatal(err)
		}
		listed.Target = ruled.Principal
		if _, err := rules.Create(ctx, windowedActor(t, db), listed); err != nil {
			t.Fatalf("rule under a window: %v", err)
		}
		for p, want := range map[domain.PrincipalID][]string{sa.Principal: {string(envA1), string(envProd)}, ruled.Principal: {string(envA1)}} {
			got := wideningPayloads(t, db, p)
			if len(got) != len(want) {
				t.Fatalf("audited widenings of %s = %v, want one per environment in %v", p, got, want)
			}
			for i, env := range want {
				if !slices.Equal(got[i][0], []string{env}) || len(got[i][1]) != 0 || len(got[i][2]) != 0 {
					t.Fatalf("audited widening %d of %s = %v, want config values of %s alone", i, p, got[i], env)
				}
			}
		}
	})
}
