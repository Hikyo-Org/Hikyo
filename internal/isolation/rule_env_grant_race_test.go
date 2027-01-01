package isolation

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// grantRace is a machine whose rule reads the name staging, no reveal grant,
// a reveal grant to it over the project, and a confirmed rename of dev to
// staging (#1447). Either alone passes its gate: the grant reaches nothing
// yet, and the renamer holds the `read` and the window that giving the machine
// config values needs (#1630). After the other, each side would also give it
// secret plaintext: the granter holds no window, the renamer no `reveal`.
type grantRace struct {
	db      *store.DB
	machine domain.PrincipalID
	grant   func() error
	rename  func() error
}

func newGrantRace(t *testing.T) grantRace {
	t.Helper()
	db := seededDB(t, openPostgres)
	identityFixtures(t, db)
	ctx := t.Context()
	execRaw(t, db, `UPDATE projects SET machine_reveal = TRUE WHERE id = 'prj_a1'`)
	renamer := windowedActor(t, db)
	for _, c := range []string{"definitions-edit", "edit", "publish"} {
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_race_"+c+"', 'usr_windowed', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
	}
	sa, err := identitySvc(db).CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), "racing-revealer", domain.ClassAutomation)
	if err != nil {
		t.Fatal(err)
	}
	// The granter may disclose project-wide, so only reauthentication can refuse it.
	execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_race_reveal', '"+string(identAdmin)+"', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
	seedOrigins(t, db)
	if _, err := (&service.Rules{DB: db, Auth: authWithWindow(db)}).Create(ctx, service.LocalPrincipal(identAdmin), service.RuleSpec{
		Target: sa.Principal, Capability: domain.CapRead, Org: orgA,
		Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"staging"}, KeyMode: domain.AxisAll}}); err != nil {
		t.Fatalf("named rule: %v", err)
	}
	grants := &service.Grants{DB: db, Auth: authWithWindow(db)}
	envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
	return grantRace{
		db: db, machine: sa.Principal,
		grant: func() error {
			_, err := grants.Create(ctx, service.LocalPrincipal(identAdmin), service.GrantSpec{
				Target: sa.Principal, Capability: domain.CapReveal, Scope: prjScope()})
			return err
		},
		rename: func() error {
			_, err := envs.RenameConfirming(ctx, renamer, envScope(envA1), "staging", nil, []domain.PrincipalID{sa.Principal})
			return err
		},
	}
}

// failedClosed fails t unless exactly one side committed and the other was
// refused for the secret plaintext the two would give together.
func (g grantRace) failedClosed(t *testing.T, granted, renamed error) {
	t.Helper()
	reveals := queryInt(t, g.db, "SELECT COUNT(*) FROM grants WHERE principal_id = '"+string(g.machine)+"' AND capability = 'reveal'")
	staging := queryInt(t, g.db, "SELECT COUNT(*) FROM environments WHERE id = '"+string(envA1)+"' AND name = 'staging'")
	t.Logf("grant: %v; rename: %v", granted, renamed)
	switch {
	case granted == nil && renamed == nil:
		t.Fatal("the reveal grant and the rename both committed: the machine reads and reveals staging, and neither gate saw it")
	case granted == nil:
		if !errors.Is(renamed, service.ErrDisclosureAuthority) || reveals != 1 || staging != 0 {
			t.Fatalf("rename after the grant = %v (reveal grants %d, renamed %d), want ErrDisclosureAuthority and no rename", renamed, reveals, staging)
		}
	case renamed == nil:
		if !errors.Is(granted, service.ErrReauthRequired) || reveals != 0 || staging != 1 {
			t.Fatalf("grant after the rename = %v (reveal grants %d, renamed %d), want ErrReauthRequired and no grant", granted, reveals, staging)
		}
	default:
		t.Fatalf("both refused: grant %v, rename %v", granted, renamed)
	}
}

// pausedAt runs first until it issues the named query, runs second to its
// end or until it waits on a lock, then lets first go on. It reports both
// results. The first side failing to reach its query, or the second neither
// ending nor waiting, fails the test. Both sides must run under t's context:
// it is cancelled when the test ends, before the cleanup waits for them, so
// no side outlives the test.
func pausedAt(t *testing.T, db *store.DB, query string, first, second func() error) (error, error) {
	t.Helper()
	paused, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	// Only the first side's first such query pauses; a sync.Once would also
	// hold the second side's, since Do waits for the running call.
	var pausedOnce atomic.Bool
	restore := authn.SetQueryObserver(func(q string) {
		if strings.Contains(q, "-- name: "+query+" ") && pausedOnce.CompareAndSwap(false, true) {
			close(paused)
			<-release
		}
	})
	defer restore()
	defer releaseOnce.Do(func() { close(release) })
	var sides sync.WaitGroup
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		sides.Wait()
	})
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	sides.Go(func() { firstDone <- first() })
	select {
	case <-paused:
	case err := <-firstDone:
		t.Fatalf("the first side ended (%v) before %s", err, query)
	case <-time.After(30 * time.Second): // awaitBlocked's deadline
		t.Fatalf("the first side did not reach %s", query)
	}
	base := writerWaiters(t, db)
	sides.Go(func() { secondDone <- second() })
	secondEnded, secondErr := awaitBlocked(t, db, base, secondDone, func() { releaseOnce.Do(func() { close(release) }) })
	t.Logf("the second side ended before the first resumed: %v", secondEnded)
	releaseOnce.Do(func() { close(release) })
	err1 := <-firstDone
	if !secondEnded {
		secondErr = <-secondDone
	}
	return err1, secondErr
}

// A machine reveal grant and a rename binding the machine's rule to an
// environment cannot both commit (#1447): each side's machine gate
// reads what the other writes. No lock orders them: the PostgreSQL write
// transactions are SERIALIZABLE (internal/store/tx), so one of them aborts
// and its retry meets its gate. Run with READ COMMITTED writes, all three
// interleavings commit both sides; a principal lock in the rename's machine
// gate adds a deadlock per interleaving (the rename holds the project row,
// the grant's insert needs it) and no safety. SQLite admits one writer at a
// time, as TestMachineRuleCreateRacingEnvironmentRenameFailsClosed notes, so
// neither side can be held mid-transaction while the other runs there.
func TestMachineRevealGrantRacingEnvironmentRenameFailsClosed(t *testing.T) {
	postgresTestDSN(t) // PostgreSQL only: it skips when no server is configured
	t.Run("control_grant_then_rename", func(t *testing.T) {
		g := newGrantRace(t)
		granted := g.grant()
		if granted != nil {
			t.Fatalf("the grant alone, with no staging = %v, want it committed without a window", granted)
		}
		g.failedClosed(t, granted, g.rename())
	})
	t.Run("control_rename_then_grant", func(t *testing.T) {
		g := newGrantRace(t)
		renamed := g.rename()
		if renamed != nil {
			t.Fatalf("the rename alone, with no reveal = %v, want it committed under its window", renamed)
		}
		g.failedClosed(t, g.grant(), renamed)
	})
	// The grant has passed its gate over the name dev and holds the
	// machine's row lock; the rename runs while the grant row is unwritten.
	t.Run("grant_held_before_insert", func(t *testing.T) {
		g := newGrantRace(t)
		granted, renamed := pausedAt(t, g.db, "InsertGrant", g.grant, g.rename)
		g.failedClosed(t, granted, renamed)
	})
	// The rename holds the project lock and reads its census, before it
	// writes the new name; the grant runs while the rename is open.
	t.Run("rename_held_at_census", func(t *testing.T) {
		g := newGrantRace(t)
		renamed, granted := pausedAt(t, g.db, "ListRulesForProject", g.rename, g.grant)
		g.failedClosed(t, granted, renamed)
	})
	// The rename has written the new name and is in its machine gate, before
	// it reads the machine's grants; the grant runs while the rename is open.
	t.Run("rename_held_in_machine_gate", func(t *testing.T) {
		g := newGrantRace(t)
		renamed, granted := pausedAt(t, g.db, "ListEnvironmentIDsInProject", g.rename, g.grant)
		g.failedClosed(t, granted, renamed)
	})
}
