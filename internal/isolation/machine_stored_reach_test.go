package isolation

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/app"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/oidctest"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/keyring"
)

// A restored service account keeps its grants, and they work again once it is
// reconciled. So a mint before that asks for the same disclosure authority as one
// after it.
func TestRestoredMachineMintAsksForStoredReachSQLite(t *testing.T) {
	c := newCustody(t)
	runRestoredMachineMint(t, sqliteTarget(t, t.TempDir(), c.recipient(t)), c)
}

func TestRestoredMachineMintAsksForStoredReachPostgres(t *testing.T) {
	t.Parallel()
	c := newCustody(t)
	runRestoredMachineMint(t, postgresTarget(t, t.TempDir(), c.recipient(t)), c)
}

func runRestoredMachineMint(t *testing.T, target drillTarget, c custody) {
	db, planted := buildInstance(t, target, c)
	ctx := t.Context()
	account := queryStrings(t, db, "SELECT id FROM service_accounts WHERE name = 'drill-workload'")
	principal := domain.PrincipalID(queryStrings(t, db, "SELECT principal_id FROM service_accounts WHERE name = 'drill-workload'"))
	seedMachineReveal(t, db, "g_restored_read", principal, domain.CapRead, envA1)
	seedMachineReveal(t, db, "g_restored_reveal", principal, domain.CapReveal, envA1)
	// identAdmin manages identities and holds no reveal.
	if _, err := identitySvc(db).MintCredential(ctx, service.LocalPrincipal(identAdmin), prjScope(), account, service.MintRequest{}); !errors.Is(err, service.ErrDisclosureAuthority) {
		t.Fatalf("mint before the backup = %v, want ErrDisclosureAuthority", err)
	}

	archive := exportArchive(t, target)
	target.destroy(t)
	if err := app.RunRestore(ctx, target.cfg, drillLogger(), []string{"run", "--from", archive, "--identity-file", c.identityFile()}, io.Discard, nil, nil); err != nil {
		t.Fatalf("restore: %v", err)
	}
	reconcile := func(p domain.PrincipalID) {
		t.Helper()
		if err := app.RunRestore(ctx, target.cfg, drillLogger(), []string{"reconcile", "--principal", string(p)}, io.Discard, nil, nil); err != nil {
			t.Fatalf("reconcile %s: %v", p, err)
		}
	}
	recoverRestoredTarget(t, target, c)
	reconcile(identAdmin)
	restored := target.open(t)
	if _, err := identitySvc(restored).MintCredential(ctx, service.LocalPrincipal(identAdmin), prjScope(), account, service.MintRequest{}); !errors.Is(err, service.ErrDisclosureAuthority) {
		t.Fatalf("mint for a restored account that is not reconciled = %v, want ErrDisclosureAuthority", err)
	}

	// A caller with reveal may mint. The credential reads nothing until the account
	// is reconciled: request authorization still holds the restored grants back.
	reconcile(identRevatr)
	minted, err := identitySvc(restored).MintCredential(ctx, service.Bearer(sessionWithWindows(t, restored, identRevatr, envA1)), prjScope(), account, service.MintRequest{})
	if err != nil {
		t.Fatalf("mint by a caller with reveal: %v", err)
	}
	kr, err := crypto.LoadKeyring(ctx, &keyring.Store{DB: restored}, c.rootKey(t))
	if err != nil {
		t.Fatal(err)
	}
	fetch := func() (service.FetchResult, error) {
		return (&service.Delivery{DB: restored, Keyring: kr}).Fetch(ctx, minted.Value, envScope(envA1), "", service.FetchOptions{})
	}
	if _, err := fetch(); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("fetch before the account is reconciled = %v, want ErrNotFound", err)
	}
	reconcile(principal)
	out, err := fetch()
	if err != nil {
		t.Fatalf("fetch after the account is reconciled: %v", err)
	}
	for _, key := range out.Keys {
		if key.Name == "DRILL_PLANTED_SECRET" && key.Value != nil && *key.Value == planted.secretValue {
			return
		}
	}
	t.Fatal("the reconciled account did not get its secret")
}

// A gate that asks what a change lets a machine reach counts its stored grants and
// rules: an account that is not reconciled after a restore gets the same refusal as
// any other. Rule replacement and the other environment changes share these gates.
func TestMachineGatesCountStoredReach(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		rig := newFedRig(t, db)
		rig.configureIssuer(t, domain.IssuerGitHubActions, []string{"https://github.com/acme"})
		ctx := t.Context()
		admin := service.LocalPrincipal(identAdmin) // manages members and identities, no reveal
		for _, c := range []string{"definitions-edit", "publish", "edit"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_reach_"+c+"', 'usr_ident', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
		}
		shape := oidctest.GitHubActionsShape("acme/service", 4242, 77, "refs/heads/main", "push")
		rules := &service.Rules{DB: db, Auth: authWithWindow(db)}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		readOn := func(p domain.PrincipalID, where domain.Where) service.RuleSpec {
			where.Projects, where.EnvMode, where.KeyMode = []domain.ProjectID{prjA1}, domain.AxisOnly, domain.AxisAll
			return service.RuleSpec{Target: p, Capability: domain.CapRead, Org: orgA, Where: where}
		}
		for _, test := range []struct {
			name    string
			stored  []domain.Capability
			prepare func(service.ServiceAccountView) error
			attempt func(service.ServiceAccountView) error
		}{
			{name: "mint", stored: []domain.Capability{domain.CapRead, domain.CapReveal}, attempt: func(sa service.ServiceAccountView) error {
				_, err := identitySvc(db).MintCredential(ctx, admin, prjScope(), sa.ID, service.MintRequest{})
				return err
			}},
			{name: "federation binding", stored: []domain.Capability{domain.CapRead, domain.CapReveal}, attempt: func(sa service.ServiceAccountView) error {
				_, err := rig.fed.CreateBinding(ctx, admin, prjScope(), sa.ID, service.BindingRequest{Issuer: rig.idp.Issuer(), Subject: shape.Subject, Audience: "hikyo-reach", RequiredClaims: pinsOf(t, shape)})
				return err
			}},
			{name: "allowed networks", stored: []domain.Capability{domain.CapRead, domain.CapReveal}, prepare: func(sa service.ServiceAccountView) error {
				return setNetworks(t, identitySvc(db), admin, sa.ID, true, "10.0.0.0/8")
			}, attempt: func(sa service.ServiceAccountView) error {
				return setNetworks(t, identitySvc(db), admin, sa.ID, true, "0.0.0.0/0")
			}},
			{name: "grant", stored: []domain.Capability{domain.CapReveal}, attempt: func(sa service.ServiceAccountView) error {
				_, err := grantSvcWithAuth(db).Create(ctx, admin, service.GrantSpec{Target: sa.Principal, Capability: domain.CapRead, Scope: envScope(envA1)})
				return err
			}},
			{name: "rule", stored: []domain.Capability{domain.CapReveal}, attempt: func(sa service.ServiceAccountView) error {
				_, err := rules.Create(ctx, admin, readOn(sa.Principal, domain.Where{Envs: map[domain.ProjectID][]domain.EnvID{prjA1: {envA1}}}))
				return err
			}},
			{name: "environment rename", stored: []domain.Capability{domain.CapReveal}, prepare: func(sa service.ServiceAccountView) error {
				_, err := rules.Create(ctx, admin, readOn(sa.Principal, domain.Where{EnvNames: []string{"reach-" + sa.Name}}))
				return err
			}, attempt: func(sa service.ServiceAccountView) error {
				_, err := envs.RenameConfirming(ctx, admin, envScope(envA1), "reach-"+sa.Name, nil, []domain.PrincipalID{sa.Principal})
				return err
			}},
		} {
			for _, reconciled := range []bool{true, false} {
				name := strings.ReplaceAll(test.name, " ", "-") + map[bool]string{true: "-reconciled", false: "-restored"}[reconciled]
				sa, err := identitySvc(db).CreateServiceAccount(ctx, admin, prjScope(), name, domain.ClassAutomation)
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range test.stored {
					seedMachineReveal(t, db, "g_"+name+"_"+string(c), sa.Principal, c, envA1)
				}
				if test.prepare != nil {
					if err := test.prepare(sa); err != nil {
						t.Fatalf("%s: prepare: %v", name, err)
					}
				}
				if !reconciled {
					execRaw(t, db, "UPDATE principals SET reconciled_epoch = reconciled_epoch - 1 WHERE id = '"+string(sa.Principal)+"'")
				}
				if err := test.attempt(sa); !errors.Is(err, service.ErrDisclosureAuthority) || !strings.Contains(err.Error(), "reveal over") {
					t.Errorf("%s = %v, want the reveal refusal", name, err)
				}
			}
		}
	})
}

// Config values need only `read`, so a caller without it may not hand them to a
// machine either. The gate counts stored access for them as for secrets: what an
// account that is not reconciled gets back later is asked for when it is given,
// and not a second time. An open incident holds the same changes.
func TestMachineGatesCountStoredConfigReach(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		ctx := t.Context()
		admin := service.LocalPrincipal(identAdmin)
		// Manages members, machines and environments, and reads nothing.
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('usr_blind', 'human', "+ts+")")
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_blind_mm', 'usr_blind', 'manage-members', 'org_a', "+ts+")")
		for _, c := range []string{"manage-identities", "definitions-edit"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, created_at) VALUES ('g_blind_"+c+"', 'usr_blind', '"+c+"', 'org_a', 'prj_a1', "+ts+")")
		}
		seedOrigins(t, db)
		blind := service.LocalPrincipal("usr_blind")
		rules := &service.Rules{DB: db, Auth: authWithWindow(db)}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		readOn := func(p domain.PrincipalID, where domain.Where) service.RuleSpec {
			where.Projects, where.EnvMode, where.KeyMode = []domain.ProjectID{prjA1}, domain.AxisOnly, domain.AxisAll
			return service.RuleSpec{Target: p, Capability: domain.CapRead, Org: orgA, Where: where}
		}
		onA1 := domain.Where{Envs: map[domain.ProjectID][]domain.EnvID{prjA1: {envA1}}}
		grant := func(sa service.ServiceAccountView) error {
			_, err := grantSvcWithAuth(db).Create(ctx, blind, service.GrantSpec{Target: sa.Principal, Capability: domain.CapRead, Scope: envScope(envA1)})
			return err
		}
		rule := func(sa service.ServiceAccountView) error {
			_, err := rules.Create(ctx, blind, readOn(sa.Principal, onA1))
			return err
		}
		named := func(sa service.ServiceAccountView) error {
			_, err := rules.Create(ctx, admin, readOn(sa.Principal, domain.Where{EnvNames: []string{"reach-" + sa.Name}}))
			return err
		}
		rename := func(sa service.ServiceAccountView) error {
			_, err := envs.RenameConfirming(ctx, blind, envScope(envA1), "reach-"+sa.Name, nil, []domain.PrincipalID{sa.Principal})
			return err
		}
		for _, test := range []struct {
			name    string
			stored  bool // the account already holds read there, as a grant
			prepare func(service.ServiceAccountView) error
			attempt func(service.ServiceAccountView) error
		}{
			{name: "grant", attempt: grant},
			{name: "rule", attempt: rule},
			{name: "rename", prepare: named, attempt: rename},
			{name: "rule-over-stored-read", stored: true, attempt: rule},
			{name: "rename-over-stored-read", stored: true, prepare: named, attempt: rename},
		} {
			for _, reconciled := range []bool{true, false} {
				name := test.name + map[bool]string{true: "-reconciled", false: "-restored"}[reconciled]
				sa, err := identitySvc(db).CreateServiceAccount(ctx, admin, prjScope(), name, domain.ClassAutomation)
				if err != nil {
					t.Fatal(err)
				}
				if test.stored {
					execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_"+name+"', '"+string(sa.Principal)+"', 'read', 'org_a', 'prj_a1', 'env_a1', "+ts+")")
					seedOrigins(t, db)
				}
				if test.prepare != nil {
					if err := test.prepare(sa); err != nil {
						t.Fatalf("%s: prepare: %v", name, err)
					}
				}
				if !reconciled {
					execRaw(t, db, "UPDATE principals SET reconciled_epoch = reconciled_epoch - 1 WHERE id = '"+string(sa.Principal)+"'")
				}
				openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
				if err := test.attempt(sa); !errors.Is(err, service.ErrIncidentHold) {
					t.Errorf("%s under an open incident = %v, want ErrIncidentHold", name, err)
				}
				closeIncidentRows(t, db)
				err = test.attempt(sa)
				if test.stored && err != nil {
					t.Errorf("%s = %v, want it accepted: it gives the machine nothing new", name, err)
				}
				if !test.stored && (!errors.Is(err, service.ErrDisclosureAuthority) || !strings.Contains(err.Error(), "read over")) {
					t.Errorf("%s = %v, want the read refusal", name, err)
				}
			}
		}
	})
}
