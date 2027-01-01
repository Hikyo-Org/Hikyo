package isolation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/operation"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

const projectKeyRows = `SELECT COUNT(*) FROM tier3_keys WHERE purpose = 'project'`

func mintProjectKey(t *testing.T, kr *crypto.Keyring, org, project string) {
	t.Helper()
	if _, err := kr.ForProject(t.Context(), org, project); err != nil {
		t.Fatal(err)
	}
}

// strayProjectKeys adds keys without a project.
func strayProjectKeys(t *testing.T, kr *crypto.Keyring, n int) {
	t.Helper()
	for i := range n {
		mintProjectKey(t, kr, "org_stray", fmt.Sprintf("prj_stray_%d", i))
	}
	// An existing project id under another org is not that project.
	mintProjectKey(t, kr, "org_stray", string(prjA1))
}

func newProject(t *testing.T, db *store.DB, name string) string {
	t.Helper()
	project, err := (&service.Projects{DB: db}).Create(t.Context(), service.LocalPrincipal(alice), orgA, name)
	if err != nil {
		t.Fatal(err)
	}
	return project.ID
}

func TestDeleteUnusedProjectKeys(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		kr, keys := probeKeyring(t, db), &service.ProjectKeys{DB: db}
		// Keys to keep: a project with environments, and one without.
		mintProjectKey(t, kr, string(orgA), string(prjA1))
		mintProjectKey(t, kr, string(orgA), newProject(t, db, "key-without-environment"))
		rows := func() string {
			return queryStrings(t, db, `SELECT id || state || master_key_version FROM tier3_keys ORDER BY id`) +
				queryStrings(t, db, `SELECT scope || generation FROM key_generations ORDER BY scope`)
		}
		want := rows()
		strayProjectKeys(t, kr, 3)

		counts, err := keys.Counts(ctx)
		if err != nil || counts.Unused != 4 || counts.InUse != 2 || counts.Projects < 2 {
			t.Fatalf("counts = %+v, %v", counts, err)
		}
		// A second run with nothing left is safe and still recorded.
		for _, deleted := range []int64{4, 0} {
			got, err := keys.BreakGlassDeleteUnused(ctx)
			if err != nil || got != (store.ProjectKeyCleanUp{Deleted: deleted, Projects: counts.Projects, InUse: 2, Done: true}) {
				t.Fatalf("clean up = %+v, %v; want %d deleted from %+v", got, err, deleted, counts)
			}
			if got := rows(); got != want {
				t.Fatalf("keys after the clean up:\n%s\nwant:\n%s", got, want)
			}
		}
		mintProjectKey(t, reloadProbeKeyring(t, db), string(orgA), string(prjA1))
		if got := rows(); got != want {
			t.Fatal("the kept key does not open any more")
		}

		trail, err := (&service.Audits{DB: db}).InstanceQuery(ctx, root, service.AuditFilter{Type: string(audit.EventUnusedProjectKeysDeleted), Limit: 10})
		if err != nil || len(trail.Events) != 2 {
			t.Fatalf("audit = %+v, %v", trail, err)
		}
		var payloads string
		for _, e := range trail.Events {
			payloads += string(e.RawPayload)
			if e.Actor.Class != audit.ActorBreakGlass || e.Origin != audit.OriginCLI {
				t.Fatalf("audit event = %+v, want the host's own act", e)
			}
		}
		if strings.Count(payloads, `"keys_deleted":4,"keys_in_use":2,`) != 1 || strings.Count(payloads, `"keys_deleted":0,"keys_in_use":2,`) != 1 {
			t.Fatalf("audit payloads = %s", payloads)
		}
	})
}

// strayRows inserts key and generation rows of projects that do not exist.
func strayRows(t *testing.T, db *store.DB, keyRows, generationRows int) {
	t.Helper()
	series := func(n int) string {
		return fmt.Sprintf(`WITH RECURSIVE g(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM g WHERE i < %d)`, n)
	}
	execRaw(t, db, `INSERT INTO tier3_keys (id, purpose, org_id, project_id, version, master_key_version, state, blob, created_at) `+series(keyRows)+
		` SELECT 'stray_' || i, 'project', 'org_stray', 'prj_' || i, 1, k.master_key_version, 'active', k.blob, k.created_at FROM g, tier3_keys k WHERE k.purpose = 'token'`)
	execRaw(t, db, `INSERT INTO key_generations (scope, generation) `+series(generationRows)+` SELECT 'tier3:project:org_stray:prj_' || i, 1 FROM g`)
}

// More rows than one batch holds: every batch commits and is recorded, and a run
// that fails half way says what it deleted and can be continued.
func TestDeleteUnusedProjectKeysInBatches(t *testing.T) {
	// A clean up by hand can leave more rows of one kind than of the other.
	for name, rows := range map[string][2]int{"more keys": {751, 501}, "more generations": {501, 751}} {
		t.Run(name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				mintProjectKey(t, probeKeyring(t, db), string(orgA), string(prjA1))
				strayRows(t, db, rows[0], rows[1])
				keys, deleted := &service.ProjectKeys{DB: db}, int64(0)
				if db.Engine() == store.EngineSQLite {
					execRaw(t, db, `CREATE TRIGGER stop_second_batch BEFORE INSERT ON audit_instance_events
 WHEN EXISTS (SELECT 1 FROM audit_instance_events WHERE type = 'crypto.unused_project_keys_deleted') BEGIN SELECT RAISE(ABORT, 'stopped'); END`)
					got, err := keys.BreakGlassDeleteUnused(t.Context())
					if err == nil || got.Deleted != 250 || got.Done {
						t.Fatalf("stopped clean up = %+v, %v; want one batch of 250 and an error", got, err)
					}
					execRaw(t, db, `DROP TRIGGER stop_second_batch`)
					deleted = got.Deleted
				}
				started := time.Now()
				got, err := keys.BreakGlassDeleteUnused(t.Context())
				if err != nil || got.Deleted+deleted != int64(rows[0]) || got.InUse != 1 {
					t.Fatalf("clean up = %+v, %v", got, err)
				}
				if took := time.Since(started); db.Engine() == store.EngineSQLite && took < 200*time.Millisecond {
					t.Fatalf("3 batches took %s: no pause for other writers", took)
				}
				if left := queryInt(t, db, projectKeyRows); left != 1 {
					t.Fatalf("%d project keys left, want the one in use", left)
				}
				if left := queryInt(t, db, `SELECT COUNT(*) FROM key_generations WHERE scope LIKE 'tier3:project:org_stray:%'`); left != 0 {
					t.Fatalf("%d generation rows left", left)
				}
				if events := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = 'crypto.unused_project_keys_deleted'`); events != 4 {
					t.Fatalf("%d audit events, want one for each of 4 batches", events)
				}
			})
		})
	}
}

// Stopping it reports exactly what was deleted, and a new run continues.
func TestDeleteUnusedProjectKeysReportsWhatAStoppedRunDeleted(t *testing.T) {
	t.Parallel()
	db := seededDB(t, openSQLite)
	const n = 5_000
	mintProjectKey(t, probeKeyring(t, db), string(orgA), string(prjA1))
	strayRows(t, db, n, n)
	keys := &service.ProjectKeys{DB: db}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() {
		for ctx.Err() == nil {
			if counts, err := keys.Counts(ctx); err == nil && counts.Unused <= n-500 {
				stop()
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	got, err := keys.BreakGlassDeleteUnused(ctx)
	left := queryInt(t, db, projectKeyRows) - 1
	if !errors.Is(err, context.Canceled) || got.Deleted < 500 || got.Deleted != n-left {
		t.Fatalf("stopped clean up = %+v, %v; %d of %d keys are left", got, err, left, n)
	}
	if rest, err := keys.BreakGlassDeleteUnused(t.Context()); err != nil || rest.Deleted != left {
		t.Fatalf("second clean up = %+v, %v; want %d", rest, err, left)
	}
}

// The clean up is for the host only: a network context gets no authority.
func TestDeleteUnusedProjectKeysRefusesNetworkCallers(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		strayProjectKeys(t, probeKeyring(t, db), 1)
		keys, before := &service.ProjectKeys{DB: db}, queryInt(t, db, projectKeyRows)
		network := operation.WithNetwork(t.Context())
		if _, err := keys.Counts(network); err == nil {
			t.Error("a network caller counted the keys")
		}
		if got, err := keys.BreakGlassDeleteUnused(network); err == nil || got.Deleted != 0 {
			t.Errorf("a network caller cleaned up: %+v, %v", got, err)
		}
		if after := queryInt(t, db, projectKeyRows); after != before {
			t.Errorf("%d project keys, want %d", after, before)
		}
	})
}

// Clean ups at the same time share the work: none fails and no key counts twice.
func TestDeleteUnusedProjectKeysTwiceAtOnce(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		const n = 3_000
		mintProjectKey(t, probeKeyring(t, db), string(orgA), string(prjA1))
		strayRows(t, db, n, n)
		type result struct {
			got store.ProjectKeyCleanUp
			err error
		}
		results, deleted := make(chan result, 4), int64(0)
		for range cap(results) {
			go func() {
				got, err := (&service.ProjectKeys{DB: db}).BreakGlassDeleteUnused(t.Context())
				results <- result{got, err}
			}()
		}
		for range cap(results) {
			r := <-results
			if r.err != nil {
				t.Errorf("clean up = %+v, %v", r.got, r.err)
			}
			deleted += r.got.Deleted
		}
		if left := queryInt(t, db, projectKeyRows); deleted != n || left != 1 {
			t.Fatalf("%d keys deleted and %d left, want %d and 1", deleted, left, n)
		}
	})
}

// An environment without a readable project means the projects cannot be
// trusted: the key may protect that environment's values.
func TestDeleteUnusedProjectKeysUndoesABatchThatDoesNotAddUp(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		strayProjectKeys(t, probeKeyring(t, db), 2)
		if db.Engine() == store.EnginePostgres {
			execRaw(t, db, `ALTER TABLE environments DISABLE TRIGGER ALL`)
		} else {
			execRaw(t, db, `PRAGMA foreign_keys = OFF`)
		}
		execRaw(t, db, `INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_stray', 'org_stray', 'prj_stray_0', 'dev', '', `+ts+`, 0)`)
		before := queryInt(t, db, projectKeyRows)
		if got, err := (&service.ProjectKeys{DB: db}).BreakGlassDeleteUnused(t.Context()); !errors.Is(err, store.ErrProjectKeysMoved) || got.Deleted != 0 {
			t.Fatalf("clean up = %+v, %v; want ErrProjectKeysMoved", got, err)
		}
		if after := queryInt(t, db, projectKeyRows); after != before {
			t.Fatalf("%d project keys, want %d", after, before)
		}
	})
}

// A project that gets its first key while a clean up runs keeps it.
func TestDeleteUnusedProjectKeysWhileAKeyIsCreated(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		kr := probeKeyring(t, db)
		strayProjectKeys(t, kr, 1)
		project := newProject(t, db, "first-key-meanwhile")
		created := make(chan error, 1)
		started := false
		err := tx.Write(t.Context(), db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
			p, err := az.BreakGlassAuthority(ctx)
			if err != nil {
				return err
			}
			if _, err := r.Keys().DeleteUnusedProjectKeys(ctx, p); err != nil || started {
				return err
			}
			started = true
			go func() {
				_, err := kr.ForProject(t.Context(), string(orgA), project)
				created <- err
			}()
			select {
			case err := <-created:
				return fmt.Errorf("a key was created inside the clean up: %w", errors.Join(err, errors.New("no fence")))
			case <-time.After(200 * time.Millisecond):
				return nil
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := <-created; err != nil {
			t.Fatal(err)
		}
		if _, err := (&service.ProjectKeys{DB: db}).BreakGlassDeleteUnused(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := queryInt(t, db, projectKeyRows+` AND project_id = '`+project+`'`); n != 1 {
			t.Fatalf("the new project has %d keys, want 1", n)
		}
	})
}

// A login that cannot see every project must not decide which keys are unused.
func TestDeleteUnusedProjectKeysRefusesHiddenProjects(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner := seededDB(t, openPostgres)
	kr := probeKeyring(t, owner)
	mintProjectKey(t, kr, string(orgA), string(prjA1))
	strayProjectKeys(t, kr, 2)
	keys, before := &service.ProjectKeys{DB: runtimeLogin(t, owner)}, queryInt(t, owner, projectKeyRows)
	for _, table := range []string{"projects", "environments"} {
		execRaw(t, owner, "ALTER TABLE "+table+" ENABLE ROW LEVEL SECURITY")
		if _, err := keys.Counts(ctx); !errors.Is(err, store.ErrProjectsHidden) {
			t.Fatalf("counts with hidden %s: %v", table, err)
		}
		if _, err := keys.BreakGlassDeleteUnused(ctx); !errors.Is(err, store.ErrProjectsHidden) {
			t.Fatalf("clean up with hidden %s: %v", table, err)
		}
		if after := queryInt(t, owner, projectKeyRows); after != before {
			t.Fatalf("hidden %s: %d project keys, want %d", table, after, before)
		}
		execRaw(t, owner, "ALTER TABLE "+table+" DISABLE ROW LEVEL SECURITY")
	}
	// The server's own login has the rights the clean up needs.
	if deleted, err := keys.BreakGlassDeleteUnused(ctx); err != nil || deleted.Deleted != 3 {
		t.Fatalf("clean up with the server's login = %+v, %v", deleted, err)
	}
}
