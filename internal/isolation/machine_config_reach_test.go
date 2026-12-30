package isolation

import (
	"errors"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Newly reachable config values pass the machine widening gate (#1630): the
// caller's own `read`, a reauthentication, and an audit of what became
// readable, for a grant, a rule and an environment rename.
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
		if _, err := grantSvcWithAuth(db).Create(ctx, blind, read); !errors.Is(err, service.ErrDisclosureAuthority) || !strings.Contains(err.Error(), "read over") {
			t.Fatalf("grant by a caller without read = %v, want the read disclosure refusal", err)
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

		// Renaming an environment into the rule's name gives the machine its
		// config values: refused without a window, then accepted with one.
		for _, c := range []string{"definitions-edit", "read", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ren_"+c+"', 'usr_idrev', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
		}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		confirm := []domain.PrincipalID{sa.Principal}
		if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(identRevatr), envScope(envA1), "staging", nil, confirm); !errors.Is(err, service.ErrReauthRequired) {
			t.Fatalf("rename giving a machine read, without a window = %v, want ErrReauthRequired", err)
		}
		if reachesEnv(t, db, sa.Principal, envScope(envA1)) {
			t.Fatal("a refused rename widened the machine")
		}
		if _, err := envs.RenameConfirming(ctx, service.Bearer(sessionWithWindows(t, db, identRevatr, envA1)), envScope(envA1), "staging", nil, confirm); err != nil {
			t.Fatalf("rename under a window: %v", err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'identity.grant_widened' AND object_id = '`+string(sa.Principal)+
			`' AND CAST(payload AS TEXT) LIKE '%newly_reachable_config%env_a1%'`); n != 1 {
			t.Fatalf("identity.grant_widened naming the newly readable environment = %d, want 1", n)
		}
	})
}
