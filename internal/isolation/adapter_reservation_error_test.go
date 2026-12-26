package isolation

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A failed custody write is a conflict only when a constraint refused it. A
// serialization failure or outage must not read as "exists, unowned".
func TestAdapterCustodyWriteFailureIsNotConflict(t *testing.T) {
	refuse := func(t *testing.T, db *store.DB, table, event string) {
		t.Helper()
		if db.Engine() == store.EngineSQLite {
			execRaw(t, db, `CREATE TRIGGER custody_unavailable BEFORE `+event+` ON `+table+` BEGIN SELECT RAISE(ABORT,'custody datastore unavailable'); END`)
			return
		}
		execRaw(t, db, `CREATE FUNCTION custody_unavailable() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'custody datastore unavailable'; END $$`)
		execRaw(t, db, `CREATE TRIGGER custody_unavailable BEFORE `+event+` ON `+table+` FOR EACH ROW EXECUTE FUNCTION custody_unavailable()`)
	}
	check := func(t *testing.T, err error) {
		t.Helper()
		if err == nil || errors.Is(err, adapter.ErrConflict) || errors.Is(err, domain.ErrConflict) {
			t.Fatalf("failed custody write = %v, want the datastore error", err)
		}
	}
	for _, event := range []string{"INSERT", "UPDATE"} {
		t.Run("reserve "+event, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				seedGitLabMoves(t, db, "staging")
				journal := generatedAdapterRuntime(db).Journal(claimReservationJob(t, generatedAdapterRuntime(db)))
				effect := adapter.Effect{Surface: adapter.Secret, EffectiveName: "P_TOKEN", Disposition: adapter.Create}
				if event == "UPDATE" {
					if _, err := journal.Reserve(t.Context(), effect); err != nil {
						t.Fatal(err)
					}
					execRaw(t, db, `UPDATE adapter_ledger SET state='released' WHERE target_id='tgt_gitlab_a'`)
				}
				refuse(t, db, "adapter_ledger", event)
				_, err := journal.Reserve(t.Context(), effect)
				check(t, err)
			})
		})
	}
	t.Run("move claim", func(t *testing.T) {
		forEngines(t, func(t *testing.T, db *store.DB) {
			seedGitLabMoves(t, db, "staging")
			refuse(t, db, "adapter_route_move_claims", "INSERT")
			check(t, gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
				_, err := r.Adapters().MoveTarget(ctx, p, store.AdapterRouteMoveMutation{MoveID: "arm_unavailable", Target: gitLabPendingTarget("tgt_gitlab_a", "production", "new-api"), ExpectedGeneration: 1, AuthorityPrincipalID: "usr_gitlab", KeepRemote: true, At: time.Now().UTC()})
				return err
			}))
		})
	})
}
