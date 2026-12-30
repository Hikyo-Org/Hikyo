package isolation

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A failed custody write is a domain refusal only when the database answered. A
// serialization failure or outage must not read as "exists, unowned".
func TestAdapterCustodyWriteFailureIsNotConflict(t *testing.T) {
	t.Parallel()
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
		if err == nil || !strings.Contains(err.Error(), "custody datastore unavailable") || errors.Is(err, adapter.ErrConflict) || errors.Is(err, domain.ErrConflict) || errors.Is(err, adapter.ErrSuperseded) {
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
	t.Run("aws move claim", func(t *testing.T) {
		forEngines(t, func(t *testing.T, db *store.DB) {
			seedAWSPhysicalNamespace(t, db)
			refuse(t, db, "adapter_route_move_claims", "INSERT")
			target := gitLabPendingTarget("tgt_gitlab_a", "", "other/")
			target.DestinationKind, target.DestinationOwner, target.NamePrefix, target.VariableProtected = "per-key", "123456789012", "", false
			check(t, gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
				_, err := r.Adapters().MoveTarget(ctx, p, store.AdapterRouteMoveMutation{MoveID: "arm_unavailable", Target: target, ExpectedGeneration: 1, AuthorityPrincipalID: "usr_gitlab", KeepRemote: true, At: time.Now().UTC()})
				return err
			}))
		})
	})
	for _, action := range []string{"cancel", "replace"} {
		t.Run("move "+action, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				seedGitLabMoves(t, db, "staging")
				if err := gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
					_, err := r.Adapters().MoveTarget(ctx, p, store.AdapterRouteMoveMutation{MoveID: "arm_unavailable", Target: gitLabPendingTarget("tgt_gitlab_a", "production", "new-api"), ExpectedGeneration: 1, AuthorityPrincipalID: "usr_gitlab", KeepRemote: true, At: time.Now().UTC()})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				gitLabAttention(t, db, "arm_unavailable")
				refuse(t, db, "adapter_outbox", "INSERT")
				check(t, gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
					var err error
					if action == "cancel" {
						_, err = r.Adapters().CancelMove(ctx, p, "arm_unavailable", "usr_gitlab", time.Now().UTC())
					} else {
						_, err = r.Adapters().ReplaceMoveTarget(ctx, p, "arm_unavailable", gitLabPendingTarget("tgt_gitlab_a", "production", "newer-api"), "usr_gitlab", time.Now().UTC())
					}
					return err
				}))
			})
		})
	}
}
