package isolation

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/scanning"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A copy writes each destination in its own transaction, so a large copy never
// holds the single SQLite writer for the whole batch. A write fault injected
// into the second destination must therefore leave the first one committed.
func TestCopyCommitsEachDestinationSeparately(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": "postgres://copy-source"})
		actor := service.LocalPrincipal(identAdmin)
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		first, err := envs.CreateConfirming(t.Context(), actor, projectScope, "copy-first", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		second, err := envs.CreateConfirming(t.Context(), actor, projectScope, "copy-second", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if db.Engine() == store.EngineSQLite {
			execRaw(t, db, fmt.Sprintf(`CREATE TRIGGER copy_fault BEFORE INSERT ON value_entries WHEN NEW.environment_id='%s'
				BEGIN SELECT RAISE(ABORT, 'injected write fault'); END`, second.ID))
		} else {
			execRaw(t, db, `CREATE FUNCTION copy_fault() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN RAISE EXCEPTION 'injected write fault'; END $$`)
			execRaw(t, db, fmt.Sprintf(`CREATE TRIGGER copy_fault BEFORE INSERT ON value_entries FOR EACH ROW
				WHEN (NEW.environment_id = '%s') EXECUTE FUNCTION copy_fault()`, second.ID))
		}

		_, err = valueSvc(t, db).Copy(t.Context(), actor, projectScope, service.CopyRequest{
			SourceEnvironmentID: string(envA1), KeyNames: []string{"DATABASE_URL"},
			DestinationEnvironmentIDs: []string{first.ID, second.ID},
		})
		if err == nil || !strings.Contains(err.Error(), "injected write fault") {
			t.Fatalf("copy = %v, want the injected fault", err)
		}
		if got := queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM value_entries WHERE environment_id='%s'`, first.ID)); got != 1 {
			t.Fatalf("first destination holds %d values, want 1 committed before the second failed", got)
		}
		if got := queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM value_entries WHERE environment_id='%s'`, second.ID)); got != 0 {
			t.Fatalf("second destination holds %d values, want 0", got)
		}
	})
}

// Splitting the writes must not split the refusals: a value one destination
// cannot accept refuses the whole copy before any destination is written.
func TestCopyRefusesForEveryDestinationBeforeWriting(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": "https://host/${NUMBER}"})
		actor := service.LocalPrincipal(identAdmin)
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		if err := envs.SetParameter(t.Context(), actor, scopeEnv(orgA, prjA1, envA1), "NUMBER", "[0-9]+", false); err != nil {
			t.Fatal(err)
		}
		accepts, err := envs.CreateConfirming(t.Context(), actor, projectScope, "copy-accepts", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		refuses, err := envs.CreateConfirming(t.Context(), actor, projectScope, "copy-refuses", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := envs.SetParameter(t.Context(), actor, scopeEnv(orgA, prjA1, domain.EnvID(accepts.ID)), "NUMBER", "[0-9]+", false); err != nil {
			t.Fatal(err)
		}
		if err := envs.SetParameter(t.Context(), actor, scopeEnv(orgA, prjA1, domain.EnvID(refuses.ID)), "OTHER", "[0-9]+", false); err != nil {
			t.Fatal(err)
		}

		_, err = valueSvc(t, db).Copy(t.Context(), actor, projectScope, service.CopyRequest{
			SourceEnvironmentID: string(envA1), KeyNames: []string{"DATABASE_URL"},
			DestinationEnvironmentIDs: []string{accepts.ID, refuses.ID},
		})
		if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "undeclared parameter NUMBER") {
			t.Fatalf("copy = %v, want the second destination's parameter refusal", err)
		}
		if got := queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM value_entries WHERE environment_id='%s'`, accepts.ID)); got != 0 {
			t.Fatalf("refused copy wrote %d values into the first destination", got)
		}
	})
}

// Import and copy charge the default rate one unit per started 1,000 written
// cells, so a large batch cannot ride on a single charge. With one unit left, a
// 1,001-cell batch is refused before any work while a one-cell batch is not.
func TestBulkWritesChargeTheDefaultBudgetBySize(t *testing.T) {
	names := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("UNKNOWN_%04d", i)
		}
		return out
	}
	entries := func(n int) []service.ImportEntry {
		out := make([]service.ImportEntry, n)
		for i, name := range names(n) {
			out[i] = service.ImportEntry{Key: name, Value: "x"}
		}
		return out
	}
	forEngines(t, func(t *testing.T, db *store.DB) {
		actor := service.LocalPrincipal(alice) // read, edit and publish in org A
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		bulk := map[string]func(*service.Values, int) error{
			"copy": func(svc *service.Values, cells int) error {
				_, err := svc.Copy(t.Context(), actor, projectScope, service.CopyRequest{
					SourceEnvironmentID: string(envA1), KeyNames: names(cells),
					DestinationEnvironmentIDs: []string{"env_unused"},
				})
				return err
			},
			"import": func(svc *service.Values, cells int) error {
				_, err := svc.Import(t.Context(), actor, scopeEnv(orgA, prjA1, envA1), service.ImportRequest{Entries: entries(cells)})
				return err
			},
		}
		for name, run := range bulk {
			t.Run(name, func(t *testing.T) {
				svc := valueSvc(t, db)
				// A frozen clock keeps every charge inside the one-minute window.
				now := time.Now()
				svc.Budget = service.NewBudgetWithClock(func() time.Time { return now })
				// Unknown keys refuse inside the transaction, after the charge.
				for i := range service.BudgetDefaultRatePerMin - 1 {
					if err := run(svc, 1); err == nil || errors.Is(err, admission.ErrOverloaded) {
						t.Fatalf("one-cell %s %d = %v, want a refusal after the charge", name, i+1, err)
					}
				}
				if err := run(svc, service.BudgetBulkWriteCellsPerCharge+1); !errors.Is(err, admission.ErrOverloaded) {
					t.Fatalf("%d-cell %s with one unit left = %v, want ErrOverloaded", service.BudgetBulkWriteCellsPerCharge+1, name, err)
				}
				if err := run(svc, 1); err == nil || errors.Is(err, admission.ErrOverloaded) {
					t.Fatalf("one-cell %s after the refused batch = %v, want the last unit still free", name, err)
				}
			})
		}
	})
}

// The per-request findings cap is a request refusal: a copy whose findings
// across all destinations exceed it refuses before any destination is written.
func TestCopyFindingCapRefusesBeforeWriting(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		// Several flagged config keys, so the cap is reachable within the
		// project's environment limit.
		names := []string{"DATABASE_URL"}
		values := map[string]string{"DATABASE_URL": "AKIAIOSFODNN7EXAMPLE"}
		for i := range 5 {
			name := fmt.Sprintf("CAP_KEY_%d", i)
			execRaw(t, db, fmt.Sprintf(`INSERT INTO keys (id, org_id, project_id, name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, group_id, created_at)
				VALUES ('key_cap_%d', 'org_a', 'prj_a1', '%s', '', 'config', '', FALSE, '', '{"rule":{"type":"string"}}', 'none', 'none', NULL, %s)`, i, name, ts))
			names = append(names, name)
			values[name] = "AKIAIOSFODNN7EXAMPLE"
		}
		publishDeliveryValues(t, db, envA1, values)
		rs, err := scanning.Load()
		if err != nil {
			t.Fatal(err)
		}
		actor := service.LocalPrincipal(identAdmin)
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		svc := valueSvc(t, db)
		svc.Scan = rs
		copyTo := func(ids ...string) (service.CopyResult, error) {
			return svc.Copy(t.Context(), actor, projectScope, service.CopyRequest{
				SourceEnvironmentID: string(envA1), KeyNames: names, DestinationEnvironmentIDs: ids,
			})
		}
		probe, err := envs.CreateConfirming(t.Context(), actor, projectScope, "copy-cap-probe", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := copyTo(probe.ID)
		if err != nil || len(res.Findings) == 0 {
			t.Fatalf("probe copy = %d findings, %v; want findings and no error", len(res.Findings), err)
		}
		var ids []string
		for i := range service.MaxRequestFindings/len(res.Findings) + 1 {
			env, err := envs.CreateConfirming(t.Context(), actor, projectScope, fmt.Sprintf("copy-cap-%02d", i), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, env.ID)
		}
		if _, err := copyTo(ids...); !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "findings") {
			t.Fatalf("copy over the findings cap = %v, want the cap refusal", err)
		}
		for _, id := range ids {
			if got := queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM value_entries WHERE environment_id='%s'`, id)); got != 0 {
				t.Fatalf("refused copy wrote %d values into %s", got, id)
			}
		}
	})
}

// A refusal that depends on a destination's whole state refuses before any
// destination is written too: copying one member of a key group into a
// destination that holds neither leaves that group partly set there.
func TestCopyRefusesAPartialKeyGroupBeforeWriting(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		actor := service.LocalPrincipal(identAdmin)
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		group, err := (&service.KeyGroups{DB: db}).Create(t.Context(), actor, projectScope, "copy-pair", nil)
		if err != nil {
			t.Fatal(err)
		}
		for i, name := range []string{"PAIR_X", "PAIR_Y"} {
			execRaw(t, db, fmt.Sprintf(`INSERT INTO keys (id, org_id, project_id, name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, group_id, created_at)
				VALUES ('key_pair_%d', 'org_a', 'prj_a1', '%s', '', 'config', '', FALSE, '', '{"rule":{"type":"string"}}', 'none', 'none', '%s', %s)`, i, name, group.ID, ts))
		}
		publishDeliveryValues(t, db, envA1, map[string]string{"PAIR_X": "x-source", "PAIR_Y": "y-source"})
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		both, err := envs.CreateConfirming(t.Context(), actor, projectScope, "copy-pair-both", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		publishDeliveryValues(t, db, domain.EnvID(both.ID), map[string]string{"PAIR_X": "x-old", "PAIR_Y": "y-old"})
		neither, err := envs.CreateConfirming(t.Context(), actor, projectScope, "copy-pair-neither", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		revisions := fmt.Sprintf(`SELECT COUNT(*) FROM snapshots WHERE environment_id='%s'`, both.ID)
		before := queryInt(t, db, revisions)

		_, err = valueSvc(t, db).Copy(t.Context(), actor, projectScope, service.CopyRequest{
			SourceEnvironmentID: string(envA1), KeyNames: []string{"PAIR_X"},
			DestinationEnvironmentIDs: []string{both.ID, neither.ID},
		})
		if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "all-or-none") {
			t.Fatalf("copy = %v, want the key group refusal", err)
		}
		if got := queryInt(t, db, revisions); got != before {
			t.Fatalf("refused copy published %d new revisions in the first destination", got-before)
		}
		if got := queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM value_entries WHERE environment_id='%s'`, neither.ID)); got != 0 {
			t.Fatalf("refused copy wrote %d values into the second destination", got)
		}
	})
}

// A machine's protected-destination confirmation covers only destinations
// already protected when the copy checked them. A trigger protects the second
// destination in the first destination's write transaction, so it becomes
// protected exactly between the two phases and the copy must refuse it.
func TestCopyRefusesADestinationProtectedAfterItWasChecked(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": "postgres://copy-source"})
		actor := service.LocalPrincipal(identAdmin) // no session: the machine path
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		create := func(name string) string {
			env, err := envs.CreateConfirming(t.Context(), actor, projectScope, name, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			return env.ID
		}
		copyTo := func(ids ...string) error {
			_, err := valueSvc(t, db).Copy(t.Context(), actor, projectScope, service.CopyRequest{
				SourceEnvironmentID: string(envA1), KeyNames: []string{"DATABASE_URL"},
				DestinationEnvironmentIDs: ids, ConfirmProtected: true,
			})
			return err
		}
		count := func(id string) int64 {
			return queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM value_entries WHERE environment_id='%s'`, id))
		}

		// Control: a destination protected before the copy, and confirmed, is written.
		already := create("copy-already-protected")
		execRaw(t, db, fmt.Sprintf(`UPDATE environments SET protected = %s WHERE id = '%s'`, sqlTrue(db), already))
		if err := copyTo(already); err != nil {
			t.Fatalf("confirmed copy into an already protected destination = %v", err)
		}

		first, second := create("copy-first-written"), create("copy-protected-meanwhile")
		if db.Engine() == store.EngineSQLite {
			execRaw(t, db, fmt.Sprintf(`CREATE TRIGGER protect_second AFTER INSERT ON value_entries WHEN NEW.environment_id='%s'
				BEGIN UPDATE environments SET protected = 1 WHERE id = '%s'; END`, first, second))
		} else {
			execRaw(t, db, fmt.Sprintf(`CREATE FUNCTION protect_second() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN UPDATE environments SET protected = TRUE WHERE id = '%s'; RETURN NEW; END $$`, second))
			execRaw(t, db, fmt.Sprintf(`CREATE TRIGGER protect_second AFTER INSERT ON value_entries FOR EACH ROW
				WHEN (NEW.environment_id = '%s') EXECUTE FUNCTION protect_second()`, first))
		}
		if err := copyTo(first, second); !errors.Is(err, service.ErrProtectedDestination) {
			t.Fatalf("copy into a destination protected after its check = %v, want ErrProtectedDestination", err)
		}
		if got := count(first); got != 1 {
			t.Fatalf("first destination holds %d values, want 1 committed before the refusal", got)
		}
		if got := count(second); got != 0 {
			t.Fatalf("second destination holds %d values, want 0", got)
		}
	})
}

func sqlTrue(db *store.DB) string {
	if db.Engine() == store.EngineSQLite {
		return "1"
	}
	return "TRUE"
}
