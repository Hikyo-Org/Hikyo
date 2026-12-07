package isolation

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// This file holds only the row-lock test: it holds a raw PostgreSQL row lock and
// reads pg_blocking_pids, so it is the one raw-driver exemption for the incident
// owners (internal/lint/handle_positions.go), and the other owner tests stay checked.

// Confirming a restricted member that is already contained does not wait on the
// member's row lock on PostgreSQL: it answers while another transaction holds that
// row. The test waits for one of two events, the answer or a session blocked by that
// transaction, and they decide it. The 30s limit only ends a hang, as a failure.
func TestIncidentOrgContainConfirmsARestrictedMemberWithoutItsRowLock(t *testing.T) {
	db := seededDB(t, openPostgres)
	w := newIncidentWorld(t, db)
	w.realOwners()
	seedContainMember(t, db, "usr_member", [2]string{"read", "'org_a'"})
	inc := w.openOrg(t, incResponder)
	if res := w.resumeOwner(t, incResponder, inc, domain.OwnerAccountContain, domain.ObjectKindAccount, "usr_member", "org_a"); res != service.OwnerConfirmed {
		t.Fatalf("contain = %v, want confirmed", res)
	}
	restrictPrincipal(t, db, "usr_member")

	// The owner runs on a pool of its own: closing a pool waits for every connection,
	// so an owner that never returns would hang the cleanup of the shared one.
	// Its application_name tags its connections, so a cleanup can end only those.
	const ownerApp = "hikyo-rowlock-owner"
	dsn, err := url.Parse(db.PG().Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	q := dsn.Query()
	q.Set("application_name", ownerApp)
	dsn.RawQuery = q.Encode()
	ownerDB, err := store.Open(t.Context(), store.Config{Engine: store.EnginePostgres, DSN: dsn.String()}, isolationAdmission(t, db))
	if err != nil {
		t.Fatal(err)
	}
	w.svc.DB = ownerDB
	ownerCtx, cancelOwner := context.WithCancel(t.Context())
	done, ended := make(chan error, 1), make(chan struct{})
	started := false
	holder, err := db.PG().Begin(t.Context())
	if err != nil {
		cancelOwner()
		_ = ownerDB.Close()
		t.Fatal(err)
	}
	// Releases the lock and ends the owner, whichever way the test leaves.
	defer func() {
		_ = holder.Rollback(context.Background())
		cancelOwner()
		if started {
			select {
			case <-ended:
			case <-time.After(10 * time.Second):
				// Nothing ends a goroutine that ignores its context, but its transaction
				// must not outlive the test: the next one drops the schema.
				// Only the owner's own connections are ended (its pool's application_name),
				// and the call waits up to 5s for each to exit.
				t.Error("the owner ignored its cancelled context: ending its transaction on the server")
				var exited bool
				if err := db.PG().QueryRow(context.Background(), `SELECT COALESCE(bool_and(pg_terminate_backend(pid, 5000)), true) FROM pg_stat_activity
					WHERE datname=current_database() AND application_name=$1`, ownerApp).Scan(&exited); err != nil {
					t.Error(err)
				} else if !exited {
					t.Error("the owner's connection did not exit within 5s")
				}
				return // the owner may still hold its pool, so it stays open
			}
		}
		if err := ownerDB.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := holder.Exec(t.Context(), `SELECT 1 FROM principals WHERE id='usr_member' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	started = true
	go func() {
		defer close(ended)
		res, err := w.svc.Owners[domain.OwnerAccountContain](ownerCtx, w.as(incResponder), authz.IncidentItem{IncidentID: inc, OwnerFunction: domain.OwnerAccountContain, ObjectKind: domain.ObjectKindAccount, ObjectID: "usr_member", Scope: "org_a"})
		if err == nil && res != service.OwnerConfirmed {
			err = fmt.Errorf("result %v", res)
		}
		done <- err
	}()
	limit, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	blockedByHolder := `SELECT COUNT(*) FROM pg_stat_activity WHERE datname=current_database() AND ` + strconv.Itoa(int(holder.Conn().PgConn().PID())) + `=ANY(pg_blocking_pids(pid))`
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("contain while the row is locked = %v, want confirmed", err)
			}
			return
		case <-limit.Done():
			t.Error("the owner neither answered nor waited on the member's row lock within 30s")
			return
		case <-time.After(5 * time.Millisecond):
		}
		var blocked int
		if err := db.PG().QueryRow(limit, blockedByHolder).Scan(&blocked); err != nil && limit.Err() == nil {
			t.Fatal(err)
		}
		if blocked != 0 {
			t.Error("the confirmation waits on the member's row lock")
			return
		}
	}
}
