package isolation

import (
	"context"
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
// cells (copy: keys times destinations), so a large batch cannot ride on a
// single charge. With one unit left, a batch over 1,000 cells is refused before
// any work while a batch of at most 1,000 is not. Every case runs on a fresh
// budget, so one case's charge cannot decide the next.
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
	destinations := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("env_unused_%d", i)
		}
		return out
	}
	// keys and destinations of one batch; import has no destinations.
	type batch struct{ keys, destinations int }
	forEngines(t, func(t *testing.T, db *store.DB) {
		actor := service.LocalPrincipal(alice) // read, edit and publish in org A
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		bulk := map[string]struct {
			run   func(*service.Values, batch) error
			cases map[string]struct {
				batch   batch
				refused bool
			}
		}{
			"copy": {
				run: func(svc *service.Values, b batch) error {
					_, err := svc.Copy(t.Context(), actor, projectScope, service.CopyRequest{
						SourceEnvironmentID: string(envA1), KeyNames: names(b.keys),
						DestinationEnvironmentIDs: destinations(b.destinations),
					})
					return err
				},
				cases: map[string]struct {
					batch   batch
					refused bool
				}{
					"1001 keys to one destination":              {batch{service.BudgetBulkWriteCellsPerCharge + 1, 1}, true},
					"501 keys to two destinations (1002 cells)": {batch{service.BudgetBulkWriteCellsPerCharge/2 + 1, 2}, true},
					"501 keys to one destination (501 cells)":   {batch{service.BudgetBulkWriteCellsPerCharge/2 + 1, 1}, false},
					"500 keys to two destinations (1000 cells)": {batch{service.BudgetBulkWriteCellsPerCharge / 2, 2}, false},
				},
			},
			"import": {
				run: func(svc *service.Values, b batch) error {
					_, err := svc.Import(t.Context(), actor, scopeEnv(orgA, prjA1, envA1), service.ImportRequest{Entries: entries(b.keys)})
					return err
				},
				cases: map[string]struct {
					batch   batch
					refused bool
				}{
					"1001 entries": {batch{service.BudgetBulkWriteCellsPerCharge + 1, 0}, true},
					"1000 entries": {batch{service.BudgetBulkWriteCellsPerCharge, 0}, false},
				},
			},
		}
		for name, op := range bulk {
			for caseName, c := range op.cases {
				t.Run(name+"/"+caseName, func(t *testing.T) {
					svc := valueSvc(t, db)
					// A frozen clock keeps every charge inside the one-minute window.
					now := time.Now()
					svc.Budget = service.NewBudgetWithClock(func() time.Time { return now })
					// Unknown keys refuse inside the transaction, after the charge.
					for i := range service.BudgetDefaultRatePerMin - 1 {
						if err := op.run(svc, batch{1, 1}); err == nil || errors.Is(err, admission.ErrOverloaded) {
							t.Fatalf("one-cell %s %d = %v, want a refusal after the charge", name, i+1, err)
						}
					}
					err := op.run(svc, c.batch)
					if overloaded := errors.Is(err, admission.ErrOverloaded); overloaded != c.refused {
						t.Fatalf("%s %+v with one unit left = %v, want ErrOverloaded=%v", name, c.batch, err, c.refused)
					}
					// A refused batch must not have taken the last unit.
					if c.refused {
						if err := op.run(svc, batch{1, 1}); err == nil || errors.Is(err, admission.ErrOverloaded) {
							t.Fatalf("one-cell %s after the refused batch = %v, want the last unit still free", name, err)
						}
					}
				})
			}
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

// destinationState fingerprints what a copy could change in a destination: its
// live value entry ids (a rewrite mints a new id) and its snapshot count.
func destinationState(t *testing.T, db *store.DB, id string) string {
	t.Helper()
	return fmt.Sprintf("%s|%d",
		queryStrings(t, db, fmt.Sprintf(`SELECT id FROM value_entries WHERE environment_id='%s' ORDER BY id`, id)),
		queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM snapshots WHERE environment_id='%s'`, id)))
}

func sqlTrue(db *store.DB) string {
	if db.Engine() == store.EngineSQLite {
		return "1"
	}
	return "TRUE"
}

// One deadline spans the whole copy, so the sum of its destination writes is
// bounded while it holds its org admission slot. The preflight and every
// destination write must see the same deadline, set once before the preflight,
// and a deadline that has already passed must refuse the copy before any
// destination is written.
func TestCopyRunsUnderOneDeadline(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": "postgres://copy-source"})
		actor := service.LocalPrincipal(identAdmin)
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		dest, err := (&service.Environments{DB: db, Keyring: probeKeyring(t, db)}).CreateConfirming(t.Context(), actor, projectScope, "copy-deadline", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		second, err := (&service.Environments{DB: db, Keyring: probeKeyring(t, db)}).CreateConfirming(t.Context(), actor, projectScope, "copy-deadline-2", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Every transaction's context, in order: the preflight, then one per destination.
		var deadlines []time.Time
		probed := valueSvc(t, db)
		probed.CopyProbe = func(ctx context.Context) {
			at, ok := ctx.Deadline()
			if !ok {
				t.Error("a copy transaction ran without a deadline")
			}
			deadlines = append(deadlines, at)
		}
		if _, err := probed.Copy(t.Context(), actor, projectScope, service.CopyRequest{
			SourceEnvironmentID: string(envA1), KeyNames: []string{"DATABASE_URL"},
			DestinationEnvironmentIDs: []string{dest.ID, second.ID},
		}); err != nil {
			t.Fatal(err)
		}
		if len(deadlines) != 3 {
			t.Fatalf("saw %d transaction contexts, want the preflight and two destination writes", len(deadlines))
		}
		for i, at := range deadlines {
			if !at.Equal(deadlines[0]) {
				t.Fatalf("transaction %d has deadline %v, want the copy's single deadline %v", i, at, deadlines[0])
			}
		}
		if got := queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM value_entries WHERE environment_id IN ('%s','%s')`, dest.ID, second.ID)); got != 2 {
			t.Fatalf("copy wrote %d values, want 2", got)
		}

		expired, err := (&service.Environments{DB: db, Keyring: probeKeyring(t, db)}).CreateConfirming(t.Context(), actor, projectScope, "copy-deadline-expired", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		svc := valueSvc(t, db)
		svc.CopyDeadline = time.Nanosecond
		_, err = svc.Copy(t.Context(), actor, projectScope, service.CopyRequest{
			SourceEnvironmentID: string(envA1), KeyNames: []string{"DATABASE_URL"},
			DestinationEnvironmentIDs: []string{expired.ID},
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("copy past its deadline = %v, want context.DeadlineExceeded", err)
		}
		if got := queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM value_entries WHERE environment_id='%s'`, expired.ID)); got != 0 {
			t.Fatalf("expired copy wrote %d values", got)
		}
	})
}

// A destination that was protected when the copy cleared it, flipped
// unprotected and protected again before its write, is a different protection
// decision, so the earlier clearance does not cover it. The trigger stands in
// for those two flips, which advance the protection generation by two, in the
// first destination's write transaction.
func TestCopyRefusesADestinationWhoseProtectionFlippedAfterItWasChecked(t *testing.T) {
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
		first, second := create("copy-first-written"), create("copy-reprotected-meanwhile")
		execRaw(t, db, fmt.Sprintf(`UPDATE environments SET protected = %s WHERE id = '%s'`, sqlTrue(db), second))
		if db.Engine() == store.EngineSQLite {
			execRaw(t, db, fmt.Sprintf(`CREATE TRIGGER reprotect_second AFTER INSERT ON value_entries WHEN NEW.environment_id='%s'
				BEGIN UPDATE environments SET protection_generation = protection_generation + 2 WHERE id = '%s'; END`, first, second))
		} else {
			execRaw(t, db, fmt.Sprintf(`CREATE FUNCTION reprotect_second() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN UPDATE environments SET protection_generation = protection_generation + 2 WHERE id = '%s'; RETURN NEW; END $$`, second))
			execRaw(t, db, fmt.Sprintf(`CREATE TRIGGER reprotect_second AFTER INSERT ON value_entries FOR EACH ROW
				WHEN (NEW.environment_id = '%s') EXECUTE FUNCTION reprotect_second()`, first))
		}
		// The first destination is unprotected, so the confirmation covers only the second.
		_, err := valueSvc(t, db).Copy(t.Context(), actor, projectScope, service.CopyRequest{
			SourceEnvironmentID: string(envA1), KeyNames: []string{"DATABASE_URL"},
			DestinationEnvironmentIDs: []string{first, second}, ConfirmProtected: true,
		})
		if !errors.Is(err, service.ErrProtectedDestination) {
			t.Fatalf("copy into a destination re-protected after its check = %v, want ErrProtectedDestination", err)
		}
		count := func(id string) int64 {
			return queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM value_entries WHERE environment_id='%s'`, id))
		}
		if got := count(first); got != 1 {
			t.Fatalf("first destination holds %d values, want 1 committed before the refusal", got)
		}
		if got := count(second); got != 0 {
			t.Fatalf("second destination holds %d values, want 0", got)
		}
	})
}

// storageDelta is what writing the copied value into a destination adds to the
// project: the new live cell and the snapshot of the publication that follows,
// minus the live cell it replaces (zero for a new key). Sizes come from the
// stored ciphertext, so no overhead is assumed.
func storageDelta(t *testing.T, db *store.DB, copied int64, destination string) int64 {
	t.Helper()
	replaced := queryInt(t, db, fmt.Sprintf(`SELECT COALESCE(SUM(LENGTH(ciphertext)), 0) FROM value_entries WHERE environment_id='%s'`, destination))
	return 2*copied - replaced
}

func projectStored(t *testing.T, db *store.DB) int64 {
	t.Helper()
	return queryInt(t, db,
		"SELECT (SELECT COALESCE(SUM(LENGTH(ciphertext)), 0) FROM value_entries WHERE org_id = 'org_a' AND project_id = 'prj_a1')"+
			" + (SELECT COALESCE(SUM(LENGTH(ciphertext)), 0) FROM snapshot_entries WHERE org_id = 'org_a' AND project_id = 'prj_a1')"+
			" + (SELECT COALESCE(SUM(CASE WHEN parameter_contract = '{}' THEN 0 ELSE LENGTH(parameter_contract) END), 0) FROM snapshots WHERE org_id = 'org_a' AND project_id = 'prj_a1')")
}

// The preflight judges the storage high-water on the total the copy leaves
// behind: the copied ciphertext and the snapshot it publishes, minus the live
// ciphertext it replaces. A project at the water refuses a copy that grows it
// and admits one that frees more than it adds.
func TestCopyStoragePreflightJudgesTheNetChange(t *testing.T) {
	const (
		atWater = iota // the water is exactly what the project stores
		fits           // the water is one byte above what the copy leaves behind
		short          // the water is exactly what the copy leaves behind
	)
	cases := []struct {
		name           string
		existing, copy int // plaintext bytes; existing < 0 means the destination holds no value
		water          int
		refused        bool
	}{
		{"larger replacement at the water", 10, 4096, atWater, true},
		{"smaller replacement freeing more than its snapshot adds at the water", 4096, 10, atWater, false},
		{"smaller replacement whose snapshot outweighs what it frees at the water", 100, 90, atWater, true},
		{"equal size at the water", 100, 100, atWater, true},
		{"new key at the water", -1, 100, atWater, true},
		{"equal size that fits under the water", 100, 100, fits, false},
		{"equal size leaving the project exactly at the water", 100, 100, short, true},
	}
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		execRaw(t, db, `UPDATE keys SET classification='secret' WHERE name='DATABASE_URL'`) // secret copies need the custodian
		actor := service.LocalPrincipal(custodian)
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				dest, err := envs.CreateConfirming(t.Context(), actor, projectScope, strings.ReplaceAll(c.name, " ", "-"), nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": strings.Repeat("y", c.copy)})
				if c.existing >= 0 {
					publishDeliveryValues(t, db, domain.EnvID(dest.ID), map[string]string{"DATABASE_URL": strings.Repeat("x", c.existing)})
				}
				stored := projectStored(t, db)
				copied := queryInt(t, db, fmt.Sprintf(`SELECT LENGTH(ciphertext) FROM value_entries WHERE key_id=(SELECT id FROM keys WHERE name='DATABASE_URL' AND project_id='prj_a1') AND environment_id='%s'`, envA1))
				delta := storageDelta(t, db, copied, dest.ID)
				water := stored
				switch c.water {
				case fits:
					water = stored + delta + 1
				case short:
					water = stored + delta
				}
				before := destinationState(t, db, dest.ID)
				svc := valueSvc(t, db)
				svc.ProjectStorageHighWater = water
				_, err = svc.Copy(t.Context(), actor, projectScope, service.CopyRequest{
					SourceEnvironmentID: string(envA1), KeyNames: []string{"DATABASE_URL"},
					DestinationEnvironmentIDs: []string{dest.ID},
				})
				if c.refused != errors.Is(err, domain.ErrLimitExceeded) || (!c.refused && err != nil) {
					t.Fatalf("copy with the water at %d (stored %d, copy adds %d) = %v, want refused=%v", water, stored, delta, err, c.refused)
				}
				if c.refused {
					want := int64(0)
					if c.existing >= 0 {
						want = 1
					}
					if got := queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM value_entries WHERE environment_id='%s'`, dest.ID)); got != want {
						t.Fatalf("refused copy changed the destination: %d values, want %d", got, want)
					}
					if after := destinationState(t, db, dest.ID); after != before {
						t.Fatalf("refused copy changed the destination's entries or revisions: %q, was %q", after, before)
					}
				}
			})
		}
	})
}

// Destinations commit in request order, so the preflight judges the storage
// high-water on the running total, snapshots included: an earlier destination's
// shrink makes room for a later one's growth, and growth that crosses the water
// only once the destinations add up is refused before anything is written.
func TestCopyStoragePreflightRunsInCommitOrder(t *testing.T) {
	cases := []struct {
		name     string
		existing [2]int // plaintext bytes each destination holds before the copy
		copy     int
		slack    int64 // the water above what the whole copy leaves behind; <= 0 refuses
		refused  bool
	}{
		{"earlier shrink makes room for later growth", [2]int{4096, 10}, 100, 1, false},
		{"growth crosses the limit only at the second destination", [2]int{90, 90}, 100, 0, true},
		{"growth within the headroom across both destinations", [2]int{90, 90}, 100, 1, false},
	}
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		execRaw(t, db, `UPDATE keys SET classification='secret' WHERE name='DATABASE_URL'`) // secret copies need the custodian
		actor := service.LocalPrincipal(custodian)
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		for n, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				var dests []string
				for d, size := range c.existing {
					env, err := envs.CreateConfirming(t.Context(), actor, projectScope, fmt.Sprintf("order-%d-%d", n, d), nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					publishDeliveryValues(t, db, domain.EnvID(env.ID), map[string]string{"DATABASE_URL": strings.Repeat("x", size)})
					dests = append(dests, env.ID)
				}
				publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": strings.Repeat("y", c.copy)})
				stored := projectStored(t, db)
				copied := queryInt(t, db, fmt.Sprintf(`SELECT LENGTH(ciphertext) FROM value_entries WHERE key_id=(SELECT id FROM keys WHERE name='DATABASE_URL' AND project_id='prj_a1') AND environment_id='%s'`, envA1))
				var total int64
				before := make([]string, len(dests))
				for i, id := range dests {
					total += storageDelta(t, db, copied, id)
					before[i] = destinationState(t, db, id)
				}
				svc := valueSvc(t, db)
				svc.ProjectStorageHighWater = stored + total + c.slack
				_, err := svc.Copy(t.Context(), actor, projectScope, service.CopyRequest{
					SourceEnvironmentID: string(envA1), KeyNames: []string{"DATABASE_URL"},
					DestinationEnvironmentIDs: dests,
				})
				if c.refused != errors.Is(err, domain.ErrLimitExceeded) || (!c.refused && err != nil) {
					t.Fatalf("copy = %v, want refused=%v", err, c.refused)
				}
				if c.refused {
					for i, id := range dests {
						if after := destinationState(t, db, id); after != before[i] {
							t.Fatalf("refused copy changed destination %d's entries or revisions: %q, was %q", i, after, before[i])
						}
					}
				}
			})
		}
	})
}

// The protection generation counts flips of the protected flag, not rewrites of
// the other settings, so a copy refuses on a flip and not on a window change.
func TestProtectionGenerationCountsFlips(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		s := settingsSvc(t, db)
		s.Auth.ReauthWindow = 5 * time.Minute
		actor := service.LocalPrincipal(orgAdmin)
		scope := envScope(envProd)
		generation := func() int64 {
			return queryInt(t, db, `SELECT protection_generation FROM environments WHERE id='`+string(envProd)+`'`)
		}
		set := func(settings service.EnvironmentSettings) {
			t.Helper()
			if _, err := s.SetEnvironment(t.Context(), actor, scope, settings); err != nil {
				t.Fatal(err)
			}
		}
		start := generation()
		set(service.EnvironmentSettings{HasWindow: true, Window: 2 * time.Minute})
		if got := generation(); got != start {
			t.Fatalf("a window change moved the generation %d -> %d", start, got)
		}
		set(service.EnvironmentSettings{Protected: true})
		if got := generation(); got != start+1 {
			t.Fatalf("one flip moved the generation %d -> %d, want +1", start, got)
		}
		set(service.EnvironmentSettings{})
		set(service.EnvironmentSettings{Protected: true})
		if got := generation(); got != start+3 {
			t.Fatalf("protect, unprotect, protect moved the generation %d -> %d, want +3", start, got)
		}
	})
}

// The preflight's headroom can be gone by the time a destination is written,
// because another publisher may commit in between. The destination transaction
// judges the live total again with its own snapshot, so a copy that no longer
// fits is refused with nothing written to that destination.
func TestCopyRechecksStorageInTheDestinationTransaction(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		execRaw(t, db, `UPDATE keys SET classification='secret' WHERE name='DATABASE_URL'`) // secret copies need the custodian
		actor := service.LocalPrincipal(custodian)
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		create := func(name string) string {
			env, err := envs.CreateConfirming(t.Context(), actor, projectScope, name, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			return env.ID
		}
		dest, other := create("recheck-dest"), create("recheck-other")
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": strings.Repeat("y", 100)})
		publishDeliveryValues(t, db, domain.EnvID(dest), map[string]string{"DATABASE_URL": strings.Repeat("x", 90)})
		stored := projectStored(t, db)
		copied := queryInt(t, db, fmt.Sprintf(`SELECT LENGTH(ciphertext) FROM value_entries WHERE key_id=(SELECT id FROM keys WHERE name='DATABASE_URL' AND project_id='prj_a1') AND environment_id='%s'`, envA1))
		before := destinationState(t, db, dest)

		svc := valueSvc(t, db)
		svc.ProjectStorageHighWater = stored + storageDelta(t, db, copied, dest) + 1 // the copy fits, with one byte to spare
		calls := 0
		svc.CopyProbe = func(context.Context) {
			calls++
			if calls == 2 { // after the preflight, before the destination write
				publishDeliveryValues(t, db, domain.EnvID(other), map[string]string{"DATABASE_URL": strings.Repeat("z", 100)})
			}
		}
		_, err := svc.Copy(t.Context(), actor, projectScope, service.CopyRequest{
			SourceEnvironmentID: string(envA1), KeyNames: []string{"DATABASE_URL"},
			DestinationEnvironmentIDs: []string{dest},
		})
		if !errors.Is(err, domain.ErrLimitExceeded) {
			t.Fatalf("copy after another publisher used the headroom = %v, want ErrLimitExceeded", err)
		}
		if after := destinationState(t, db, dest); after != before {
			t.Fatalf("refused copy changed the destination's entries or revisions: %q, was %q", after, before)
		}
	})
}

// The snapshot a destination publishes also stores its parameter contract, and
// the project's payload counts it, so a destination that declares parameters
// needs that much more room than one that does not.
func TestCopyStoragePreflightCountsTheParameterContract(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		execRaw(t, db, `UPDATE keys SET classification='secret' WHERE name='DATABASE_URL'`) // secret copies need the custodian
		actor := service.LocalPrincipal(custodian)
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		dest, err := envs.CreateConfirming(t.Context(), actor, projectScope, "contract-dest", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := envs.SetParameter(t.Context(), service.LocalPrincipal(identAdmin), scopeEnv(orgA, prjA1, domain.EnvID(dest.ID)), "NUMBER", "[0-9]+", false); err != nil {
			t.Fatal(err)
		}
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": strings.Repeat("y", 100)})
		publishDeliveryValues(t, db, domain.EnvID(dest.ID), map[string]string{"DATABASE_URL": strings.Repeat("x", 100)})
		contract := queryInt(t, db, fmt.Sprintf(`SELECT LENGTH(parameter_contract) FROM snapshots WHERE environment_id='%s' AND parameter_contract <> '{}' ORDER BY revision DESC LIMIT 1`, dest.ID))
		if contract == 0 {
			t.Fatal("the destination's snapshot carries no parameter contract, so this test proves nothing")
		}
		stored := projectStored(t, db)
		copied := queryInt(t, db, fmt.Sprintf(`SELECT LENGTH(ciphertext) FROM value_entries WHERE key_id=(SELECT id FROM keys WHERE name='DATABASE_URL' AND project_id='prj_a1') AND environment_id='%s'`, envA1))
		need := stored + storageDelta(t, db, copied, dest.ID) + contract // what the copy leaves behind
		for _, c := range []struct {
			name    string
			water   int64
			refused bool
		}{
			{"one byte short of the entries and the contract", need, true},
			{"one byte to spare", need + 1, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				svc := valueSvc(t, db)
				svc.ProjectStorageHighWater = c.water
				_, err := svc.Copy(t.Context(), actor, projectScope, service.CopyRequest{
					SourceEnvironmentID: string(envA1), KeyNames: []string{"DATABASE_URL"},
					DestinationEnvironmentIDs: []string{dest.ID},
				})
				if c.refused != errors.Is(err, domain.ErrLimitExceeded) || (!c.refused && err != nil) {
					t.Fatalf("copy = %v, want refused=%v", err, c.refused)
				}
			})
		}
	})
}

// A fault in the second destination leaves the first one written, and the error
// says so, with the findings of what landed and no value or fragment (#1846).
func TestCopyPartFailureReportsCommittedDestinationsAndFindings(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		actor := service.LocalPrincipal(custodian)
		projectScope := domain.Scope{Org: orgA, Project: prjA1}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		create := func(name string) string {
			env, err := envs.CreateConfirming(t.Context(), actor, projectScope, name, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			return env.ID
		}
		first, second := create("partial-first"), create("partial-second")
		const secretValue = "s3cr3t-database-password"
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": plantedCredential, "DATABASE_PASSWORD": secretValue})
		rs, err := scanning.Load()
		if err != nil {
			t.Fatal(err)
		}
		svc := valueSvc(t, db)
		svc.Scan = rs
		calls := 0
		svc.CopyProbe = func(context.Context) {
			calls++
			if calls == 3 { // before the second destination's write
				execRaw(t, db, fmt.Sprintf(`UPDATE environments SET protected = %s WHERE id = '%s'`, sqlTrue(db), second))
			}
		}
		out, err := svc.Copy(t.Context(), actor, projectScope, service.CopyRequest{
			SourceEnvironmentID: string(envA1), KeyNames: []string{"DATABASE_URL", "DATABASE_PASSWORD"},
			DestinationEnvironmentIDs: []string{first, second},
		})
		var partial *service.CopyPartialError
		if !errors.As(err, &partial) || !errors.Is(err, domain.ErrConflict) || len(out.Copied) != 0 {
			t.Fatalf("copy = %+v, %v; want a conflict carrying the committed destination", out, err)
		}
		if len(partial.Result.Copied) != 2 || partial.Result.Copied[0].DestinationEnvironment != first || partial.Result.Copied[1].DestinationEnvironment != first {
			t.Fatalf("committed = %+v, want both keys in %s only", partial.Result.Copied, first)
		}
		if len(partial.Result.Findings) == 0 || partial.Result.Findings[0].Locator == "" {
			t.Fatalf("findings = %+v, want the config value's finding", partial.Result.Findings)
		}
		said := err.Error() + fmt.Sprintf("%+v", partial.Result)
		for _, value := range []string{secretValue, plantedCredential, plantedCredential[:8]} {
			if strings.Contains(said, value) {
				t.Fatalf("the partial result carries value material: %s", said)
			}
		}
		if got := queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM value_entries WHERE environment_id='%s'`, second)); got != 0 {
			t.Fatalf("the failed destination holds %d values", got)
		}
	})
}
