package isolation

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Member access rules for machine principals. A workload or automation rule
// is honoured at the chokepoint, holds to its class's allowlist and depth,
// and goes through the machine widening gate like a machine grant. The reach
// the widening and mint gates diff counts rule-held authority too.

func TestMachineAccessRules(t *testing.T) {
	forEngines(t, runMachineAccessRules)
}

func runMachineAccessRules(t *testing.T, db *store.DB) {
	identityFixtures(t, db)
	ctx := t.Context()
	identities := identitySvc(db)
	grants := grantSvcWithAuth(db)
	rules := &service.Rules{DB: db, Auth: authWithWindow(db)}
	execRaw(t, db, `UPDATE projects SET machine_reveal = TRUE WHERE id = 'prj_a1'`)
	dev := scopeEnv(orgA, prjA1, envA1)

	newAccount := func(t *testing.T, name string, class domain.PrincipalClass) (principal domain.PrincipalID, saID, credential string) {
		t.Helper()
		sa, err := identities.CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), name, class)
		if err != nil {
			t.Fatal(err)
		}
		cred, err := identities.MintCredential(ctx, service.LocalPrincipal(identAdmin), prjScope(), sa.ID, service.MintRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return sa.Principal, sa.ID, cred.Value
	}
	readOn := func(p domain.PrincipalID, envMode domain.AxisMode, envs ...domain.EnvID) service.RuleSpec {
		w := domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: envMode, KeyMode: domain.AxisAll}
		if len(envs) > 0 {
			w.Envs = map[domain.ProjectID][]domain.EnvID{prjA1: envs}
		}
		return service.RuleSpec{Target: p, Capability: domain.CapRead, Org: orgA, Where: w}
	}

	t.Run("the_chokepoint_honours_a_machine_rule", func(t *testing.T) {
		ci, _, credential := newAccount(t, "rule-reader", domain.ClassAutomation)
		machine := service.Bearer(credential)
		if _, err := valueSvc(t, db).Get(ctx, machine, dev, "SHARED_KEY", false); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("read before the rule = %v, want not found", err)
		}
		view, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), readOn(ci, domain.AxisAll))
		if err != nil {
			t.Fatalf("automation read rule: %v", err)
		}
		if _, err := valueSvc(t, db).Get(ctx, machine, dev, "SHARED_KEY", false); err != nil {
			t.Fatalf("read through the rule: %v", err)
		}
		if err := rules.Revoke(ctx, service.LocalPrincipal(identAdmin), orgA, view.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := valueSvc(t, db).Get(ctx, machine, dev, "SHARED_KEY", false); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("read after revoke = %v, want not found", err)
		}
	})

	t.Run("a_workload_rule_lists_its_environments", func(t *testing.T) {
		wl, _, _ := newAccount(t, "listed-reader", domain.ClassWorkload)
		if _, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), readOn(wl, domain.AxisAll)); !errors.Is(err, service.ErrMachineScope) {
			t.Fatalf("workload rule on every environment = %v, want ErrMachineScope", err)
		}
		if _, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), readOn(wl, domain.AxisAll, envProd)); !errors.Is(err, service.ErrMachineScope) {
			t.Fatalf("workload rule on every environment except one = %v, want ErrMachineScope", err)
		}
		if _, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), readOn(wl, domain.AxisOnly, envA1)); err != nil {
			t.Fatalf("workload rule on a listed environment: %v", err)
		}
	})

	t.Run("a_widening_rule_needs_disclosure_and_reauthentication", func(t *testing.T) {
		wl, saID, _ := newAccount(t, "rule-widened", domain.ClassWorkload)
		// reveal without read reaches no plaintext, so this grant widens nothing.
		if _, err := grants.Create(ctx, service.LocalPrincipal(identRevatr), service.GrantSpec{
			Target: wl, Capability: domain.CapReveal, Scope: envScope(envA1)}); err != nil {
			t.Fatalf("reveal grant without read: %v", err)
		}
		spec := readOn(wl, domain.AxisOnly, envA1)
		if _, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), spec); !errors.Is(err, service.ErrDisclosureAuthority) {
			t.Fatalf("widening rule without reveal = %v, want ErrDisclosureAuthority", err)
		}
		if _, err := rules.Create(ctx, service.LocalPrincipal(identRevatr), spec); !errors.Is(err, service.ErrReauthRequired) {
			t.Fatalf("widening rule without a window = %v, want ErrReauthRequired", err)
		}
		if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(identRevatr), spec); err == nil {
			t.Fatal("a widening rule passed with no reauthentication seam wired")
		}
		widenedBefore := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'identity.grant_widened'`)
		view, err := rules.Create(ctx, service.Bearer(sessionWithWindows(t, db, identRevatr, envA1)), spec)
		if err != nil {
			t.Fatalf("widening rule under a live window: %v", err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'identity.grant_widened' AND object_type = 'rule' AND object_id = '`+view.ID+`'`); n != 1 {
			t.Fatalf("identity.grant_widened rows for the rule = %d, want 1", n)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'identity.grant_widened'`); n != widenedBefore+1 {
			t.Fatalf("identity.grant_widened rows = %d, want %d", n, widenedBefore+1)
		}

		// A card edit that only replaces the rule widens nothing, so it needs
		// neither disclosure nor reauthentication.
		if _, err := rules.Replace(ctx, service.LocalPrincipal(identAdmin), service.ReplaceRulesSpec{
			Org: orgA, Target: wl, Revoke: []string{view.ID}, Create: []service.RuleSpec{spec}}); err != nil {
			t.Fatalf("replace that widens nothing: %v", err)
		}
		// The mint gate counts the rule-held read: minting for this account
		// now discloses env_a1's plaintext.
		if _, err := identities.MintCredential(ctx, service.LocalPrincipal(identAdmin), prjScope(), saID, service.MintRequest{}); !errors.Is(err, service.ErrDisclosureAuthority) {
			t.Fatalf("mint over rule-held reach without reveal = %v, want ErrDisclosureAuthority", err)
		}
	})

	t.Run("each_added_rule_names_only_its_own_environments", func(t *testing.T) {
		wl, _, _ := newAccount(t, "two-rules", domain.ClassWorkload)
		// The earlier subtest spent this principal's seeded session; reseed it.
		execRaw(t, db, `DELETE FROM reauth_windows WHERE session_id = 'ses_usr_idrev'`)
		execRaw(t, db, `DELETE FROM sessions WHERE id = 'ses_usr_idrev'`)
		// Reveal without read reaches nothing, so these grants widen nothing;
		// the rules then make each environment's plaintext reachable.
		for _, env := range []domain.EnvID{envA1, envProd} {
			if _, err := grants.Create(ctx, service.LocalPrincipal(identRevatr), service.GrantSpec{
				Target: wl, Capability: domain.CapReveal, Scope: envScope(env)}); err != nil {
				t.Fatalf("reveal grant over %s: %v", env, err)
			}
		}
		views, err := rules.Replace(ctx, service.Bearer(sessionWithWindows(t, db, identRevatr, envA1, envProd)), service.ReplaceRulesSpec{
			Org: orgA, Target: wl, Create: []service.RuleSpec{readOn(wl, domain.AxisOnly, envA1), readOn(wl, domain.AxisOnly, envProd)}})
		if err != nil {
			t.Fatalf("two widening rules in one change: %v", err)
		}
		if len(views) != 2 {
			t.Fatalf("created %d rules, want 2", len(views))
		}
		for i, env := range []domain.EnvID{envA1, envProd} {
			other := envProd
			if i == 1 {
				other = envA1
			}
			q := `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'identity.grant_widened' AND object_type = 'rule' AND object_id = '` + views[i].ID + `'`
			if n := queryInt(t, db, q); n != 1 {
				t.Fatalf("grant_widened rows for rule %d = %d, want 1", i, n)
			}
			if n := queryInt(t, db, q+` AND payload LIKE '%`+string(env)+`%'`); n != 1 {
				t.Fatalf("rule %d payload does not name %s", i, env)
			}
			if n := queryInt(t, db, q+` AND payload LIKE '%`+string(other)+`%'`); n != 0 {
				t.Fatalf("rule %d payload names %s, which it does not reach", i, other)
			}
		}
	})

	t.Run("a_partway_widening_refusal_keeps_the_windows_it_claimed", func(t *testing.T) {
		wl, _, _ := newAccount(t, "partway-refused", domain.ClassWorkload)
		execRaw(t, db, `DELETE FROM reauth_windows WHERE session_id = 'ses_usr_idrev'`)
		execRaw(t, db, `DELETE FROM sessions WHERE id = 'ses_usr_idrev'`)
		for _, env := range []domain.EnvID{envA1, envProd} {
			if _, err := grants.Create(ctx, service.LocalPrincipal(identRevatr), service.GrantSpec{
				Target: wl, Capability: domain.CapReveal, Scope: envScope(env)}); err != nil {
				t.Fatalf("reveal grant over %s: %v", env, err)
			}
		}
		session := service.Bearer(sessionWithWindows(t, db, identRevatr))
		// A single-decision window is spent by the gate's first claim, and the
		// gate checks environments in sorted order: envA1 before envProd.
		openSingle := func(env domain.EnvID) {
			t.Helper()
			id := "cer_single_" + string(env)
			now := time.Now().UTC()
			if err := tx.Write(ctx, db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
				epoch, err := az.CredentialEpoch(ctx)
				if err != nil {
					return err
				}
				if err := az.CreateWebAuthnCeremony(ctx, authz.NewWebAuthnCeremony{
					ID: id, SessionID: "ses_usr_idrev", EnvironmentID: string(env), Purpose: "reauth",
					ChallengeVerifier: []byte("verified-" + id), SessionData: []byte("{}"),
					OperationBinding: `{"operation":"mint","environment_id":"` + string(env) + `","key_ids":null}`,
					CredentialEpoch:  epoch, ExpiresAt: now.Add(time.Minute), CreatedAt: now,
				}); err != nil {
					return err
				}
				return az.OpenReauthWindow(ctx, authz.NewReauthWindow{
					ID: id, SessionID: "ses_usr_idrev", EnvironmentID: string(env), CeremonyID: id,
					FactorClass: "webauthn", SingleDecision: true, AuthenticatedAt: now,
					WindowExpiresAt: now.Add(5 * time.Minute), HardExpiresAt: now.Add(10 * time.Minute),
					CredentialEpoch: epoch, CreatedAt: now,
				})
			}); err != nil {
				t.Fatalf("open single-decision window over %s: %v", env, err)
			}
		}
		spent := func() int64 {
			t.Helper()
			return queryInt(t, db, `SELECT COUNT(*) FROM reauth_windows WHERE session_id = 'ses_usr_idrev' AND consumed_at IS NOT NULL`)
		}
		openSingle(envA1)
		change := service.ReplaceRulesSpec{Org: orgA, Target: wl,
			Create: []service.RuleSpec{readOn(wl, domain.AxisOnly, envA1), readOn(wl, domain.AxisOnly, envProd)}}
		_, err := rules.Replace(ctx, session, change)
		if !errors.Is(err, service.ErrReauthRequired) || !strings.Contains(err.Error(), string(envProd)) {
			t.Fatalf("replace without an envProd window = %v, want ErrReauthRequired naming %s", err, envProd)
		}
		if n := spent(); n != 0 {
			t.Fatalf("spent windows after the refusal = %d, want 0", n)
		}
		openSingle(envProd)
		views, err := rules.Replace(ctx, session, change)
		if err != nil {
			t.Fatalf("retry under both windows: %v", err)
		}
		if len(views) != 2 {
			t.Fatalf("created %d rules, want 2", len(views))
		}
		if n := spent(); n != 2 {
			t.Fatalf("spent windows after the retry = %d, want 2", n)
		}
	})

	t.Run("a_grant_widening_counts_rule_held_read", func(t *testing.T) {
		wl, _, _ := newAccount(t, "rule-then-grant", domain.ClassWorkload)
		if _, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), readOn(wl, domain.AxisOnly, envA1)); err != nil {
			t.Fatalf("read rule with no reveal held: %v", err)
		}
		// Over grants alone this reveal reaches nothing; with the rule it
		// reaches env_a1's plaintext and must pass the gate.
		if _, err := grants.Create(ctx, service.LocalPrincipal(identRevatr), service.GrantSpec{
			Target: wl, Capability: domain.CapReveal, Scope: envScope(envA1)}); !errors.Is(err, service.ErrReauthRequired) {
			t.Fatalf("reveal grant over a rule-held read = %v, want ErrReauthRequired", err)
		}
	})

	t.Run("an_all_except_rule_reaches_a_later_environment", func(t *testing.T) {
		ci, _, credential := newAccount(t, "all-except", domain.ClassAutomation)
		machine := service.Bearer(credential)
		if _, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), readOn(ci, domain.AxisAll, envProd)); err != nil {
			t.Fatalf("all-except rule: %v", err)
		}
		execRaw(t, db, `INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) `+
			`VALUES ('env_later', 'org_a', 'prj_a1', 'later', '', `+ts+`, 9)`)
		if _, err := valueSvc(t, db).Get(ctx, machine, scopeEnv(orgA, prjA1, "env_later"), "SHARED_KEY", false); err != nil {
			t.Fatalf("read in an environment created after the rule: %v", err)
		}
		if _, err := valueSvc(t, db).Get(ctx, machine, scopeEnv(orgA, prjA1, envProd), "SHARED_KEY", false); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("read in the excepted environment = %v, want not found", err)
		}
	})

	t.Run("deleting_a_service_account_removes_its_rules", func(t *testing.T) {
		ci, saID, _ := newAccount(t, "rule-deleted", domain.ClassAutomation)
		if _, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), readOn(ci, domain.AxisAll)); err != nil {
			t.Fatal(err)
		}
		count := `SELECT COUNT(*) FROM rules WHERE principal_id = '` + string(ci) + `'`
		if n := queryInt(t, db, count); n != 1 {
			t.Fatalf("rules before delete = %d, want 1", n)
		}
		if err := identities.DeleteServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), saID); err != nil {
			t.Fatalf("delete an account that holds a rule: %v", err)
		}
		if n := queryInt(t, db, count); n != 0 {
			t.Fatalf("rules after delete = %d, want 0", n)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM rule_items WHERE rule_id NOT IN (SELECT id FROM rules)`); n != 0 {
			t.Fatalf("orphan rule items = %d, want 0", n)
		}
	})

	t.Run("a_machine_without_a_service_account_row_holds_no_rule", func(t *testing.T) {
		execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_norow', 'machine', 'automation', `+ts+`)`)
		if _, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), readOn("mch_norow", domain.AxisAll)); !errors.Is(err, service.ErrMachineProject) {
			t.Fatalf("rule for a machine with no service-account row = %v, want ErrMachineProject", err)
		}
	})
}
