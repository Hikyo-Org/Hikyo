package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/dynamic"
	"github.com/Hikyo-Org/hikyo/internal/scanning"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/keyring"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

func forMeteredEngines(t *testing.T, run func(t *testing.T, f deliveryPollFixture, m *txMeter)) {
	t.Helper()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			f := newDeliveryPollFixture(t, meteredConfig(t, engine), 20, 1280)
			run(t, f, meterFor(t, f.svc.DB))
		})
	}
}

func execService(t testing.TB, db *store.DB, sqlite, postgres string, args ...any) {
	t.Helper()
	var err error
	if db.Engine() == store.EnginePostgres {
		_, err = db.PG().Exec(t.Context(), postgres, args...)
	} else {
		_, err = db.SQLiteWrite().ExecContext(t.Context(), sqlite, args...)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func projectKeyVersions(t testing.TB, db *store.DB, scope domain.Scope) []crypto.WrappedKey {
	t.Helper()
	rows, err := (&keyring.Store{DB: db}).Tier3Versions(t.Context(), crypto.PurposeProject, string(scope.Org), string(scope.Project))
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// forgetProjectKey returns a project to the state before its first use: no key
// row and nothing cached. Its environment must hold no ciphertext.
func forgetProjectKey(t testing.TB, f deliveryPollFixture, scope domain.Scope) {
	t.Helper()
	execService(t, f.svc.DB,
		`DELETE FROM tier3_keys WHERE purpose = 'project' AND org_id = ? AND project_id = ?`,
		`DELETE FROM tier3_keys WHERE purpose = 'project' AND org_id = $1 AND project_id = $2`, string(scope.Org), string(scope.Project))
	execService(t, f.svc.DB,
		`DELETE FROM key_generations WHERE scope = ?`, `DELETE FROM key_generations WHERE scope = $1`,
		"tier3:project:"+string(scope.Org)+":"+string(scope.Project))
	f.svc.Keyring.EvictProjectDEK(string(scope.Org), string(scope.Project))
}

// emptyProject creates a second project in the fixture's org with one empty,
// deliverable environment.
func emptyProject(t testing.TB, f deliveryPollFixture, name string) domain.Scope {
	t.Helper()
	project, err := (&Projects{DB: f.svc.DB}).Create(t.Context(), f.admin, f.scope.Org, name)
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.Scope{Org: f.scope.Org, Project: domain.ProjectID(project.ID)}
	env, err := (&Environments{DB: f.svc.DB, Keyring: f.svc.Keyring}).CreateConfirming(t.Context(), f.admin, scope, "development", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	scope.Env = domain.EnvID(env.ID)
	return scope
}

// An operation that opens or seals project ciphertext authorizes, resolves its
// sealer and does its work in ONE transaction. With HA freshness on it reads the
// key versions there too: one more statement, still one transaction.
func TestSealedOperationsUseOneTransaction(t *testing.T) {
	forMeteredEngines(t, func(t *testing.T, f deliveryPollFixture, m *txMeter) {
		ctx, db, kr := t.Context(), f.svc.DB, f.svc.Keyring
		cases := deliveryPollCases(t, f)
		deliveryPollCursors(t, f, cases) // leaves three revisions to compare
		c, project := cases[0], domain.Scope{Org: f.scope.Org, Project: f.scope.Project}
		staged := func(value string) string {
			change, err := f.values.Set(ctx, f.admin, f.scope, "SETTING_0001", value, nil)
			if err != nil {
				t.Fatal(err)
			}
			return change.VersionID
		}
		second, err := (&Environments{DB: db, Keyring: kr}).CreateConfirming(ctx, f.admin, project, "second", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		workload, err := (&Identities{DB: db, Auth: f.values.Auth}).CreateServiceAccount(ctx, f.admin, project, "pinned", domain.ClassWorkload)
		if err != nil {
			t.Fatal(err)
		}
		rules, err := scanning.Load()
		if err != nil {
			t.Fatal(err)
		}
		// Both creates run scanned, as on a booted server: the scan's verdict must
		// land before the write can mint a key, in a read transaction of its own.
		keys := &Keys{DB: db, Keyring: kr, Scan: rules}
		environments := &Environments{DB: db, Keyring: kr, Scan: rules}
		transactions := map[string]int{"key create": 2, "environment create": 2}
		type operation struct {
			name string
			// prepare runs unmeasured and returns the measured call.
			prepare func(round string) func() error
		}
		plain := func(run func() error) func(string) func() error {
			return func(string) func() error { return run }
		}
		operations := []operation{
			{"fetch unchanged", func(string) func() error {
				latest, err := f.svc.Fetch(ctx, c.bearer, f.scope, "", c.options)
				if err != nil {
					t.Fatal(err)
				}
				return func() error {
					out, err := f.svc.Fetch(ctx, c.bearer, f.scope, latest.Cursor, c.options)
					if err == nil && !out.Current {
						err = errors.New("the cursor is not current")
					}
					return err
				}
			}},
			{"fetch changed", plain(func() error { _, err := f.svc.Fetch(ctx, c.bearer, f.scope, "", c.options); return err })},
			{"list with a session", plain(func() error { _, err := f.values.List(ctx, f.mintActor, f.scope, false); return err })},
			{"get", plain(func() error { _, err := f.values.Get(ctx, f.admin, f.scope, "SETTING_0001", false); return err })},
			{"mcp page", plain(func() error { _, err := f.values.ListPage(ctx, f.admin, f.scope, "", 5); return err })},
			{"environment diff", plain(func() error {
				_, err := f.values.Diff(ctx, f.admin, project, string(f.scope.Env), second.ID, false)
				return err
			})},
			{"set", func(round string) func() error {
				return func() error {
					_, err := f.values.Set(ctx, f.admin, f.scope, "SETTING_0002", "set-"+round, nil)
					return err
				}
			}},
			{"pending drafts", plain(func() error { _, err := f.revisions.PendingDrafts(ctx, f.admin, f.scope); return err })},
			{"publish", func(round string) func() error {
				version := staged("publish-" + round)
				return func() error {
					_, err := f.revisions.PublishPlanned(ctx, f.admin, f.scope, PublishRequest{VersionIDs: []string{version}})
					return err
				}
			}},
			{"import", func(round string) func() error {
				return func() error {
					_, err := f.values.Import(ctx, f.admin, f.scope, ImportRequest{
						Entries: []ImportEntry{{Key: "SETTING_0003", Value: "import-" + round}}, Overwrite: []string{"SETTING_0003"}})
					return err
				}
			}},
			{"declare", func(round string) func() error {
				return func() error {
					_, _, err := f.values.Declare(ctx, f.admin, project, []string{string(f.scope.Env), second.ID}, "SETTING_0004", "declare-"+round)
					return err
				}
			}},
			{"export", plain(func() error {
				_, _, err := f.revisions.ExportWithParameters(ctx, f.admin, f.scope, 0, false, nil)
				return err
			})},
			{"revision show", plain(func() error { _, err := f.revisions.Show(ctx, f.admin, f.scope, 0); return err })},
			{"revision diff", plain(func() error { _, err := f.revisions.Diff(ctx, f.admin, f.scope, 2, 3, ""); return err })},
			{"restore", plain(func() error { _, err := f.revisions.Restore(ctx, f.admin, f.scope, 2, "SETTING_0001"); return err })},
			{"pin", func(string) func() error {
				latest, err := f.revisions.Show(ctx, f.admin, f.scope, 0)
				if err != nil {
					t.Fatal(err)
				}
				return func() error {
					_, err := (&Pins{DB: db, Keyring: kr, Auth: f.values.Auth}).Set(ctx, f.admin, f.scope,
						SetPinRequest{WorkloadPrincipalID: workload.Principal, Revision: latest.Revision})
					return err
				}
			}},
			{"key create", func(round string) func() error {
				return func() error {
					_, err := keys.Create(ctx, f.admin, project, KeySpec{Name: "CREATED_" + round, Classification: "config",
						Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}}, Presence: schema.DefaultPresenceRules()}, nil)
					return err
				}
			}},
			{"environment create", func(round string) func() error {
				return func() error {
					_, err := environments.CreateConfirming(ctx, f.admin, project, "env-"+strings.ToLower(round), nil, nil)
					return err
				}
			}},
		}
		for _, ha := range []bool{false, true} {
			kr.SetHAFreshness(ha)
			round, keyReads := "SINGLE", 0
			if ha {
				round, keyReads = "HA", 1
			}
			for _, op := range operations {
				run := op.prepare(round)
				var err error
				got := m.measure(func() { err = run() })
				reads := 0
				for _, name := range got.statements {
					if name == "GetTier3Versions" || name == "GetActiveTier3Key" {
						reads++
					}
				}
				want := max(1, transactions[op.name])
				if err != nil || got.txs != want || reads != keyReads {
					t.Errorf("%s (HA %v): %d transactions, %d project key reads, error %v; want %d and %d\n%s",
						op.name, ha, got.txs, reads, err, want, keyReads, strings.Join(got.statements, "\n"))
				}
			}
		}
		kr.SetHAFreshness(false)

		// The §179 entry charge is its own transaction, before the write
		// transaction exists: it takes a concurrency slot, so a flood of imports
		// is refused without queueing for SQLite's one writer.
		budgeted := *f.values
		budgeted.Budget = NewBudget()
		var importErr error
		got := m.measure(func() {
			_, importErr = budgeted.Import(ctx, f.admin, f.scope, ImportRequest{
				Entries: []ImportEntry{{Key: "SETTING_0003", Value: "budgeted"}}, Overwrite: []string{"SETTING_0003"}})
		})
		if importErr != nil || got.txs != 2 {
			t.Errorf("import with a budget: %d transactions, error %v; want the entry charge and the import", got.txs, importErr)
		}
	})
}

// denials returns every recorded grant.denied event, oldest first per trail.
func denials(t testing.TB, db *store.DB) []string {
	t.Helper()
	var out []string
	for _, table := range []string{"audit_tenant_events", "audit_instance_events"} {
		query := "SELECT outcome, payload FROM " + table + " WHERE type = 'grant.denied' ORDER BY recorded_at, id"
		var rows interface {
			Next() bool
			Scan(...any) error
			Err() error
		}
		if db.Engine() == store.EnginePostgres {
			r, err := db.PG().Query(t.Context(), query)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			rows = r
		} else {
			r, err := db.SQLiteRead().QueryContext(t.Context(), query)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = r.Close() }()
			rows = r
		}
		for rows.Next() {
			var outcome, payload string
			if err := rows.Scan(&outcome, &payload); err != nil {
				t.Fatal(err)
			}
			out = append(out, table+" "+outcome+" "+payload)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// recorded returns the events in after that are not in before.
func recorded(before, after []string) []string {
	for _, event := range before {
		if i := slices.Index(after, event); i >= 0 {
			after = slices.Delete(after, i, i+1)
		}
	}
	return after
}

// reachableProvider answers the connectivity probe and does nothing else.
type reachableProvider struct{ dynamic.Provider }

func (reachableProvider) RoleStatus(context.Context, string) (dynamic.RoleStatus, error) {
	return dynamic.RoleStatus{}, nil
}
func (reachableProvider) Close() {}

// A refused caller learns nothing from the work done: the same statements run
// whether the project's key is cached, only stored, never minted, or the project
// does not exist. Each refusal is recorded once, and none mints a key. The table
// holds every operation that takes a sealer, except SelfConfig.TestMail: its
// project is the server's own binding, which no caller chooses.
func TestRefusalWorkHidesTheProjectKey(t *testing.T) {
	forMeteredEngines(t, func(t *testing.T, f deliveryPollFixture, m *txMeter) {
		ctx, db, kr := t.Context(), f.svc.DB, f.svc.Keyring
		// The caller is a real workload whose grants are on another project.
		cases := deliveryPollCases(t, f)
		accounts, err := (&Identities{DB: db, Auth: f.values.Auth}).ListServiceAccounts(ctx, f.admin, domain.Scope{Org: f.scope.Org, Project: f.scope.Project})
		if err != nil || len(accounts) == 0 {
			t.Fatalf("service accounts: %d, %v", len(accounts), err)
		}
		caller := LocalPrincipal(accounts[0].Principal)
		warm, cold, unminted := emptyProject(t, f, "warm"), emptyProject(t, f, "cold"), emptyProject(t, f, "unminted")
		forgetProjectKey(t, f, unminted)
		scopes := []struct {
			name  string
			scope domain.Scope
		}{
			{"cached", warm}, {"stored", cold}, {"never minted", unminted},
			{"missing project", domain.Scope{Org: f.scope.Org, Project: "prj_missing", Env: "env_missing"}},
			{"missing org", domain.Scope{Org: "org_missing", Project: "prj_missing", Env: "env_missing"}},
		}
		project := func(s domain.Scope) domain.Scope { s.Env = ""; return s }
		pins := &Pins{DB: db, Keyring: kr, Auth: f.values.Auth}
		adapters := &Adapters{DB: db, Keyring: kr, Auth: f.values.Auth}
		environments := &Environments{DB: db, Keyring: kr}
		keys, groups := &Keys{DB: db, Keyring: kr}, &KeyGroups{DB: db, Keyring: kr}
		ssh := &SSH{DB: db, Keyring: kr, Auth: f.values.Auth}
		dynamics := &Dynamic{DB: db, Keyring: kr, Auth: f.values.Auth,
			ProviderFactory: func(dynamic.Kind, string, string, string) (dynamic.Provider, error) { return reachableProvider{}, nil }}
		declaration := schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}}
		targetInput := func(s domain.Scope) AdapterTargetInput {
			return AdapterTargetInput{EnvironmentID: string(s.Env), DestinationKind: "repository", DestinationOwner: "o", DestinationName: "r", KeyIDs: []string{"key_missing"}}
		}
		operations := map[string]func(domain.Scope) error{
			"fetch": func(s domain.Scope) error {
				_, err := f.svc.Fetch(ctx, cases[0].bearer, s, "", FetchOptions{})
				return err
			},
			"list":   func(s domain.Scope) error { _, err := f.values.List(ctx, caller, s, false); return err },
			"reveal": func(s domain.Scope) error { _, err := f.values.Get(ctx, caller, s, "SETTING_0001", true); return err },
			"set": func(s domain.Scope) error {
				_, err := f.values.Set(ctx, caller, s, "SETTING_0001", "x", nil)
				return err
			},
			"declare": func(s domain.Scope) error {
				_, _, err := f.values.Declare(ctx, caller, project(s), []string{string(s.Env)}, "SETTING_0001", "x")
				return err
			},
			"import": func(s domain.Scope) error {
				_, err := f.values.Import(ctx, caller, s, ImportRequest{Entries: []ImportEntry{{Key: "SETTING_0001", Value: "x"}}})
				return err
			},
			"publish": func(s domain.Scope) error {
				_, err := f.revisions.PublishPlanned(ctx, caller, s, PublishRequest{VersionIDs: []string{"pcv_missing"}})
				return err
			},
			"export": func(s domain.Scope) error {
				_, _, err := f.revisions.ExportWithParameters(ctx, caller, s, 0, false, nil)
				return err
			},
			"show":          func(s domain.Scope) error { _, err := f.revisions.Show(ctx, caller, s, 0); return err },
			"revision diff": func(s domain.Scope) error { _, err := f.revisions.Diff(ctx, caller, s, 1, 2, ""); return err },
			"restore":       func(s domain.Scope) error { _, err := f.revisions.Restore(ctx, caller, s, 1, ""); return err },
			"pin": func(s domain.Scope) error {
				_, err := pins.Set(ctx, caller, s, SetPinRequest{WorkloadPrincipalID: accounts[0].Principal, Revision: 1})
				return err
			},
			"copy": func(s domain.Scope) error {
				_, err := f.values.Copy(ctx, caller, project(s), CopyRequest{SourceEnvironmentID: string(s.Env),
					KeyNames: []string{"SETTING_0001"}, DestinationEnvironmentIDs: []string{"env_other"}})
				return err
			},
			"environment create": func(s domain.Scope) error {
				_, err := environments.CreateConfirming(ctx, caller, project(s), "refused", nil, nil)
				return err
			},
			"adapter credential": func(s domain.Scope) error {
				_, err := adapters.ReplaceCredential(ctx, caller, project(s), "adp_missing", []byte("x"))
				return err
			},
			"ssh CA": func(s domain.Scope) error {
				_, err := ssh.CreateCA(ctx, caller, s, CreateSSHCARequest{Name: "ca", Algorithm: "ed25519"})
				return err
			},
			"ssh CA rotate": func(s domain.Scope) error {
				_, err := ssh.RotateCA(ctx, caller, s, "sca_missing", RotateSSHCARequest{Algorithm: "ed25519"})
				return err
			},
			"ssh issue": func(s domain.Scope) error {
				_, err := ssh.Issue(ctx, caller, s, IssueSSHCertificateRequest{ProfileID: "scp_missing", Principals: []string{"root"}, KeyAlgorithm: "ed25519"})
				return err
			},
			"value page": func(s domain.Scope) error { _, err := f.values.ListPage(ctx, caller, s, "", 5); return err },
			"value diff": func(s domain.Scope) error {
				_, err := f.values.Diff(ctx, caller, project(s), string(s.Env), "env_other", false)
				return err
			},
			"value diff reveal": func(s domain.Scope) error {
				_, err := f.values.Diff(ctx, caller, project(s), string(s.Env), "env_other", true)
				return err
			},
			"drafts":     func(s domain.Scope) error { _, err := f.revisions.PendingDrafts(ctx, caller, s); return err },
			"draft page": func(s domain.Scope) error { _, err := f.revisions.PendingDraftsPage(ctx, caller, s, "", 5); return err },
			"key create": func(s domain.Scope) error {
				_, err := keys.Create(ctx, caller, project(s), KeySpec{Name: "REFUSED", Classification: "config", Declaration: declaration, Presence: schema.DefaultPresenceRules()}, nil)
				return err
			},
			"key rename": func(s domain.Scope) error {
				_, err := keys.Rename(ctx, caller, project(s), "key_missing", "REFUSED", nil)
				return err
			},
			"key declaration": func(s domain.Scope) error {
				_, err := keys.UpdateDeclaration(ctx, caller, project(s), "key_missing", KeyDeclarationUpdate{Declaration: declaration, Presence: schema.DefaultPresenceRules()}, nil)
				return err
			},
			"key reclassify": func(s domain.Scope) error {
				_, _, err := keys.Reclassify(ctx, caller, project(s), "key_missing", "config")
				return err
			},
			"key group": func(s domain.Scope) error {
				_, err := keys.SetGroup(ctx, caller, project(s), "key_missing", "grp_missing")
				return err
			},
			"key delete":   func(s domain.Scope) error { return keys.Delete(ctx, caller, project(s), "key_missing") },
			"group delete": func(s domain.Scope) error { return groups.Delete(ctx, caller, project(s), "grp_missing") },
			"definitions apply": func(s domain.Scope) error {
				_, err := (&Definitions{DB: db, Keyring: kr}).Apply(ctx, caller, project(s), "pln_missing", ApplyOptions{})
				return err
			},
			"dynamic configure": func(s domain.Scope) error {
				_, err := dynamics.Configure(ctx, caller, project(s), CreateDynamicProviderRequest{
					Kind: "postgres", Origin: "postgres://admin@db.example.test/app", GrantRole: "app", Credential: []byte("x")})
				return err
			},
			"dynamic credential": func(s domain.Scope) error {
				return dynamics.ReplaceCredential(ctx, caller, project(s), "dpv_missing", []byte("x"))
			},
			"adapter create": func(s domain.Scope) error {
				_, err := adapters.Create(ctx, caller, project(s), CreateAdapterRequest{
					Origin: "https://git.example.test", Credential: []byte("x"), Target: targetInput(s)})
				return err
			},
			"adapter target add": func(s domain.Scope) error {
				_, err := adapters.AddTarget(ctx, caller, project(s), "adp_missing", targetInput(s))
				return err
			},
			"adapter target preflight": func(s domain.Scope) error {
				var charged bool
				return adapters.preflightTargetRouting(ctx, caller, project(s), UpdateAdapterTargetRequest{TargetID: "tgt_missing", Target: targetInput(s)}, &charged)
			},
			"adapter test": func(s domain.Scope) error {
				_, err := adapters.TestTarget(ctx, caller, project(s), "tgt_missing")
				return err
			},
			"adapter plan": func(s domain.Scope) error {
				_, err := adapters.Plan(ctx, caller, project(s), "tgt_missing")
				return err
			},
			"adapter move": func(s domain.Scope) error {
				_, err := adapters.MoveOrigin(ctx, caller, project(s), "adp_missing", "https://git.example.test", []byte("x"), false)
				return err
			},
			"adapter move resume": func(s domain.Scope) error {
				_, err := adapters.ResumeOriginMove(ctx, caller, project(s), "mov_missing", "https://git.example.test", []byte("x"))
				return err
			},
		}
		for _, ha := range []bool{false, true} {
			kr.SetHAFreshness(ha)
			for name, run := range operations {
				var first meterReading
				var firstErr error
				var firstDenial string
				for i, target := range scopes {
					kr.EvictProjectDEK(string(cold.Org), string(cold.Project))
					if _, err := kr.ForProject(ctx, string(warm.Org), string(warm.Project)); err != nil {
						t.Fatal(err)
					}
					var err error
					before := denials(t, db)
					got := m.measure(func() { err = run(target.scope) })
					events := recorded(before, denials(t, db))
					if len(events) != 1 {
						t.Errorf("%s (HA %v), %s: %d denials recorded, want one; error %v\n%v", name, ha, target.name, len(events), err, events)
						continue
					}
					if i == 0 {
						first, firstErr, firstDenial = got, err, events[0]
						if err == nil {
							t.Fatalf("%s: the caller was not refused", name)
						}
						continue
					}
					if got.txs != first.txs || len(got.statements) != len(first.statements) || err == nil || err.Error() != firstErr.Error() {
						t.Errorf("%s (HA %v), %s: %d transactions, %d statements, error %v; the cached project cost %d and %d, error %v\n%v\n%v",
							name, ha, target.name, got.txs, len(got.statements), err, first.txs, len(first.statements), firstErr, got.statements, first.statements)
					}
					if (target.scope == cold || target.scope == unminted) && (!slices.Equal(got.statements, first.statements) || events[0] != firstDenial) {
						t.Errorf("%s (HA %v), %s: statements or audit record differ from the cached project's\n%v\n%v\n%s\n%s",
							name, ha, target.name, got.statements, first.statements, events[0], firstDenial)
					}
				}
				if rows := projectKeyVersions(t, db, unminted); len(rows) != 0 {
					t.Fatalf("%s: a refused caller minted a project key", name)
				}
			}
		}
		kr.SetHAFreshness(false)
	})
}

// The rerun after a first-use mint authorizes at its own time: a session that
// expires while the key is minted is refused, and only the key remains.
func TestRerunAfterMintSeesAnExpiredSession(t *testing.T) {
	forMeteredEngines(t, func(t *testing.T, f deliveryPollFixture, _ *txMeter) {
		ctx, db, kr := t.Context(), f.svc.DB, f.svc.Keyring
		scope := emptyProject(t, f, "expiring")
		project := domain.Scope{Org: scope.Org, Project: scope.Project}
		// The session's lifetime ends at the moment the key exists.
		clock := func() time.Time {
			if len(projectKeyVersions(t, db, scope)) > 0 {
				return time.Now().AddDate(10, 0, 0)
			}
			return time.Now()
		}
		ssh := &SSH{DB: db, Keyring: kr, Auth: f.values.Auth, Now: clock}
		dynamics := &Dynamic{DB: db, Keyring: kr, Auth: f.values.Auth,
			ProviderFactory: func(dynamic.Kind, string, string, string) (dynamic.Provider, error) { return reachableProvider{}, nil }}
		request := CreateDynamicProviderRequest{Kind: "postgres", Origin: "postgres://admin@db.example.test/app", GrantRole: "app", Credential: []byte("x")}
		provider, err := dynamics.Configure(ctx, f.admin, project, request)
		if err != nil {
			t.Fatal(err)
		}
		dynamics.Now = clock
		for name, run := range map[string]func() error{
			"ssh CA": func() error {
				_, err := ssh.CreateCA(ctx, f.mintActor, scope, CreateSSHCARequest{Name: "ca"})
				return err
			},
			"ssh CA rotate": func() error {
				_, err := ssh.RotateCA(ctx, f.mintActor, scope, "sca_missing", RotateSSHCARequest{})
				return err
			},
			"dynamic configure": func() error { _, err := dynamics.Configure(ctx, f.mintActor, project, request); return err },
			"dynamic credential": func() error {
				return dynamics.ReplaceCredential(ctx, f.mintActor, project, provider.ID, []byte("y"))
			},
		} {
			forgetProjectKey(t, f, scope)
			if err := run(); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Errorf("%s: error %v; want the expired session refused", name, err)
			}
			if rows := projectKeyVersions(t, db, scope); len(rows) != 1 {
				t.Errorf("%s: %d key versions; the first attempt should have led to a mint", name, len(rows))
			}
		}
	})
}

// attemptProbe counts delivery attempts and acts at the start of each.
type attemptProbe struct {
	attempts int
	onStart  func(attempt int)
}

func (p *attemptProbe) AfterAttemptReset(*FetchResult) error {
	p.attempts++
	p.onStart(p.attempts)
	return nil
}

// emptyProjectWorkload is a workload credential with read on scope.
func emptyProjectWorkload(t testing.TB, f deliveryPollFixture, scope domain.Scope) (string, domain.PrincipalID) {
	t.Helper()
	project := domain.Scope{Org: scope.Org, Project: scope.Project}
	identities := &Identities{DB: f.svc.DB, Auth: f.values.Auth}
	sa, err := identities.CreateServiceAccount(t.Context(), f.admin, project, "first-use", domain.ClassWorkload)
	if err != nil {
		t.Fatal(err)
	}
	target := f
	target.scope = scope
	openDeliveryPollMintWindow(t, target)
	if _, err := (&Grants{DB: f.svc.DB, Auth: f.values.Auth}).Create(t.Context(), f.mintActor, GrantSpec{Target: sa.Principal, Capability: domain.CapRead, Scope: scope}); err != nil {
		t.Fatal(err)
	}
	openDeliveryPollMintWindow(t, target)
	mint, err := identities.MintCredential(t.Context(), f.mintActor, project, sa.ID, MintRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return mint.Value, sa.Principal
}

// The first use of a project abandons one attempt, mints the key outside it and
// runs again. The fetch is charged once, and an eviction between the two
// attempts costs a key read, not another rerun.
func TestFirstUseMintsAndRunsAgainOnce(t *testing.T) {
	forMeteredEngines(t, func(t *testing.T, f deliveryPollFixture, m *txMeter) {
		scope := emptyProject(t, f, "first-use")
		bearer, principal := emptyProjectWorkload(t, f, scope)
		svc := *f.svc
		for name, evict := range map[string]bool{"mint": false, "evicted between the attempts": true} {
			t.Run(name, func(t *testing.T) {
				forgetProjectKey(t, f, scope)
				svc.Budget = NewBudget()
				probe := &attemptProbe{onStart: func(attempt int) {
					if evict && attempt == 2 {
						svc.Keyring.EvictProjectDEK(string(scope.Org), string(scope.Project))
					}
				}}
				svc.FetchProbe = probe
				var out FetchResult
				var err error
				got := m.measure(func() { out, err = svc.Fetch(t.Context(), bearer, scope, "", FetchOptions{}) })
				if err != nil || out.Cursor == "" {
					t.Fatalf("first fetch: cursor %q, error %v", out.Cursor, err)
				}
				if probe.attempts != 2 {
					t.Fatalf("%d attempts, want 2", probe.attempts)
				}
				// Two attempts, the keyring's read, its mint and its reload.
				if got.txs != 5 {
					t.Errorf("first use opened %d transactions, want 5\n%v", got.txs, got.statements)
				}
				if rows := projectKeyVersions(t, f.svc.DB, scope); len(rows) != 1 || rows[0].Version != 1 {
					t.Fatalf("first use left key versions %+v, want version 1", rows)
				}
				org := svc.Budget.rate[budgetMapKey(budgetMachineFetch.name, dimOrg, string(scope.Org))]
				if len(org.hits) != 1 {
					t.Errorf("the org aggregate was charged %d times, want once", len(org.hits))
				}
				bucket := svc.Budget.machineFetch[principal]
				if spent := float64(BudgetMachineFetchPrincipalBurst) - bucket.limiter.TokensAt(bucket.lastSeen); spent < 0.99 || spent > 1.01 {
					t.Errorf("the principal was charged %.2f tokens, want 1", spent)
				}
				// Warm again: one transaction.
				svc.FetchProbe = nil
				if got := m.measure(func() { _, err = svc.Fetch(t.Context(), bearer, scope, "", FetchOptions{}) }); err != nil || got.txs != 1 {
					t.Errorf("second fetch: %d transactions, error %v; want 1", got.txs, err)
				}
			})
		}
	})
}

// The rerun is bounded: a key that is missing again after it was minted is an
// error, not a loop.
func TestMintAndRerunIsBounded(t *testing.T) {
	f := newDeliveryPollFixture(t, meteredConfig(t, store.EngineSQLite), 20, 1280)
	attempts := 0
	err := mintAndRerun(t.Context(), f.svc.Keyring, f.scope, func(*crypto.ProjectLookup) error {
		attempts++
		return errNoProjectKey
	})
	if !errors.Is(err, errNoProjectKey) || attempts != 2 {
		t.Fatalf("%d attempts, error %v; want 2 and the missing key reported", attempts, err)
	}
}

// A sealer is handed out only against this transaction's proof for that very
// project, so no wiring mistake can mint or open another project's key.
func TestProjectSealerRequiresTheProjectsOwnProof(t *testing.T) {
	forMeteredEngines(t, func(t *testing.T, f deliveryPollFixture, _ *txMeter) {
		other := emptyProject(t, f, "other")
		forgetProjectKey(t, f, other)
		var stale authz.Proof
		if err := tx.Read(t.Context(), f.svc.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
			_, p, err := authorize(ctx, az, f.admin, authz.OpValueList, other, f.svc.now())
			stale = p
			return err
		}); err != nil {
			t.Fatal(err)
		}
		err := sealedRead(t.Context(), f.svc.DB, f.svc.Keyring, other, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer, projectSealer sealerFunc) error {
			_, foreign, err := authorize(ctx, az, f.admin, authz.OpValueList, f.scope, f.svc.now())
			if err != nil {
				return err
			}
			system, err := authz.SystemAuthority(authz.SiteBoot, az.Token())
			if err != nil {
				return err
			}
			for name, proof := range map[string]authz.Proof{"none": nil, "another project": foreign, "an ended transaction": stale, "a system site": system} {
				if sealer, err := projectSealer(proof); err == nil || sealer != nil || errors.Is(err, errNoProjectKey) {
					t.Errorf("proof of %s: sealer %v, error %v; want a refusal", name, sealer != nil, err)
				}
				if rows, err := keyring.ProjectVersionsIn(ctx, r.Keys(), az, proof, other.Org, other.Project); err == nil || rows != nil {
					t.Errorf("proof of %s: %d key versions, error %v; want a refusal", name, len(rows), err)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if rows := projectKeyVersions(t, f.svc.DB, other); len(rows) != 0 {
			t.Fatal("a refused proof minted a key")
		}
	})
}

// Two nodes share the datastore. After one rotates a project's key and writes
// under the new version, the other reads and writes it at once, in one
// transaction, and still does after the old version is retired.
func TestRotationOnAnotherNodeUnderHAFreshness(t *testing.T) {
	forMeteredEngines(t, func(t *testing.T, f deliveryPollFixture, m *txMeter) {
		ctx, db := t.Context(), f.svc.DB
		root := serviceFixtureRoot(t, db)
		remote, err := crypto.LoadKeyring(ctx, &keyring.Store{DB: db}, root)
		if err != nil {
			t.Fatal(err)
		}
		f.svc.Keyring.SetHAFreshness(true)
		remote.SetHAFreshness(true)
		cases := deliveryPollCases(t, f)
		other := &Values{DB: db, Keyring: remote, Auth: f.values.Auth}
		publish := func(kr *crypto.Keyring, value string) {
			t.Helper()
			change, err := (&Values{DB: db, Keyring: kr, Auth: f.values.Auth}).Set(ctx, f.admin, f.scope, "SETTING_0001", value, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := (&Revisions{DB: db, Keyring: kr, Auth: f.values.Auth}).PublishPlanned(ctx, f.admin, f.scope, PublishRequest{VersionIDs: []string{change.VersionID}}); err != nil {
				t.Fatal(err)
			}
		}
		check := func(stage, want string) {
			t.Helper()
			var cell ValueCell
			var out FetchResult
			var cellErr, fetchErr error
			got := m.measure(func() {
				cell, cellErr = other.Get(ctx, f.admin, f.scope, "SETTING_0001", false)
				out, fetchErr = (&Delivery{DB: db, Keyring: remote}).Fetch(ctx, cases[0].bearer, f.scope, "", cases[0].options)
			})
			if cellErr != nil || fetchErr != nil || got.txs != 2 || cell.Value != want {
				t.Fatalf("%s: read %q (%v), fetch %v, %d transactions; want %q and one transaction each", stage, cell.Value, cellErr, fetchErr, got.txs, want)
			}
			i := slices.IndexFunc(out.Keys, func(k DeliveredKey) bool { return k.Name == "SETTING_0001" })
			if i < 0 || out.Keys[i].Value == nil || *out.Keys[i].Value != want {
				t.Fatalf("%s: the other node delivered the wrong value", stage)
			}
		}
		publish(f.svc.Keyring, "first")
		check("before the rotation", "first")

		rotation := &Rotation{DB: db, Keyring: f.svc.Keyring}
		if _, err := rotation.RotateDEK(ctx, f.admin, DEKScope{OrgID: string(f.scope.Org), ProjectID: string(f.scope.Project)}); err != nil {
			t.Fatal(err)
		}
		publish(f.svc.Keyring, "under-two")
		check("after the rotation", "under-two")
		publish(remote, "written-remotely")
		check("after its own write", "written-remotely")

		if _, err := (&Reencrypt{DB: db, Keyring: f.svc.Keyring}).ReencryptProject(ctx, f.admin, string(f.scope.Org), string(f.scope.Project)); err != nil {
			t.Fatal(err)
		}
		if rows := projectKeyVersions(t, db, f.scope); len(rows) != 1 || rows[0].Version != 2 {
			t.Fatalf("openable versions after the re-encryption: %+v, want version 2 only", rows)
		}
		check("after the old version was retired", "written-remotely")
	})
}

// Concurrent first uses meet at the datastore, not at a process lock. Every one
// gets a sealer and each project gets exactly one key.
func TestConcurrentFirstUseMintsOneKeyPerProject(t *testing.T) {
	forMeteredEngines(t, func(t *testing.T, f deliveryPollFixture, _ *txMeter) {
		const projects, callers = 8, 3
		scope := func(i int) domain.Scope {
			return domain.Scope{Org: "org_first", Project: domain.ProjectID("prj_first_" + string(rune('a'+i)))}
		}
		start, results := make(chan struct{}), make(chan error, projects*callers)
		for i := range projects * callers {
			go func() {
				<-start
				_, err := f.svc.Keyring.ForProject(t.Context(), "org_first", string(scope(i%projects).Project))
				results <- err
			}()
		}
		close(start)
		for range projects * callers {
			if err := <-results; err != nil {
				t.Error(err)
			}
		}
		for i := range projects {
			if rows := projectKeyVersions(t, f.svc.DB, scope(i)); len(rows) != 1 {
				t.Errorf("project %d has %d keys, want one", i, len(rows))
			}
		}
	})
}
