package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	storetx "github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// A restore cancels every open move. The adapter must then work again on its old route: the
// operator enters the credential, pushes, and moves the target again or removes it.
func TestARestoreReleasesTheTargetsOfAnOpenMove(t *testing.T) {
	t.Parallel()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		for _, kind := range []string{"target", "origin"} {
			for _, then := range []string{"move", "remove"} {
				t.Run(fmt.Sprintf("%s/%s/%s", engine, kind, then), func(t *testing.T) {
					t.Parallel()
					db := repositoryRecoveryDB(t, engine)
					now := time.Now().UTC().Truncate(time.Second)
					seedMovePolicy(t, db, true)
					write := func(op authz.Operation, fn func(context.Context, store.Repos, authz.Proof) error) {
						t.Helper()
						if err := storetx.Write(t.Context(), db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
							p, err := az.Authorize(ctx, authz.Identity{Principal: "usr_744"}, op, domain.Scope{Org: "org_744", Project: "prj_744"})
							if err != nil {
								return err
							}
							return fn(ctx, r, p)
						}); err != nil {
							t.Fatalf("%s: %v", op, err)
						}
					}
					move := func(id string) {
						t.Helper()
						write(authz.OpAdapterConfigure, func(ctx context.Context, r store.Repos, p authz.Proof) error {
							if kind == "origin" {
								_, err := r.Adapters().MoveOrigin(ctx, p, store.AdapterOriginMoveMutation{MoveID: id, AdapterID: "adp_move", Origin: "https://next.example", PendingCredentialCiphertext: []byte("next-sealed"), KeepRemote: then == "remove", AuthorityPrincipalID: "usr_744", At: now})
								return err
							}
							generation := recoveryCount(t, db, `SELECT generation FROM adapter_targets WHERE id='tgt_pause'`)
							_, err := r.Adapters().MoveTarget(ctx, p, store.AdapterRouteMoveMutation{MoveID: id, Target: movePolicyTarget("tgt_pause", "next"), ExpectedGeneration: int64(generation), KeepRemote: then == "remove", AuthorityPrincipalID: "usr_744", At: now})
							return err
						})
					}
					runtime := store.NewAdapterRuntime(db, func(context.Context, adapter.Job, adapter.Effect) error { return nil })
					move("move_before")
					moved := map[string]int{"target": 1, "origin": 2}[kind]
					switch {
					case then == "remove": // The archive can hold a job that runs, and that has just written.
						if job, ok, err := runtime.ClaimDue(t.Context(), "worker", now.Add(time.Second), now.Add(adapter.LeaseTime)); err != nil || !ok {
							t.Fatalf("claim before the restore: %+v, %t, %v", job, ok, err)
						}
						execAdapter(t, db, `UPDATE adapter_targets SET provider_lease_job_id=active_job_id,provider_lease_effect_id='effect',provider_lease_expires_at='2999-01-01T00:00:00Z' WHERE id='tgt_pause'`)
					case kind == "origin": // The move waits for an operator.
						execAdapter(t, db, `UPDATE adapter_outbox SET state='superseded',finished_at=created_at WHERE route_move_id='move_before'`)
						execAdapter(t, db, `UPDATE adapter_targets SET active_job_id=NULL,sync_status='failed' WHERE state='moving'`)
						execAdapter(t, db, `UPDATE adapter_route_moves SET state='attention_required' WHERE id='move_before'`)
					}
					// A deleted adapter keeps its target, also one that an earlier restore left in a move.
					execAdapter(t, db, `INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('adp_gone','org_744','prj_744','forgejo','https://gone.example','usr_744','tombstoned','2026-08-17T00:00:00Z')`)
					for id, state := range map[string]string{"tgt_gone": "tombstoned", "tgt_left": "moving"} {
						execAdapter(t, db, fmt.Sprintf(`INSERT INTO adapter_targets (id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,created_at) VALUES ('%[1]s','org_744','prj_744','env_744','adp_gone','repository','team','%[1]s',44,'',1,'%[2]s','converging','2026-08-17T00:00:00Z')`, id, state))
					}
					execAdapter(t, db, `INSERT INTO adapter_outbox (id,org_id,project_id,environment_id,target_id,kind,authority_principal_id,generation,dedup_key,next_attempt_at,state,created_at) VALUES ('job_gone','org_744','prj_744','env_744','tgt_gone','scrub','usr_744',1,'tgt_gone','2999-01-01T00:00:00Z','queued','2026-08-17T00:00:00Z')`)

					if err := storetx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
						return az.InvalidateRestoredAdapterCredentials(ctx, now)
					}); err != nil {
						t.Fatal(err)
					}
					if n := recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_targets t JOIN adapters a ON a.id=t.adapter_id WHERE t.state='active' AND a.state='active' AND t.sync_status='failed' AND t.active_job_id IS NULL AND t.provider_lease_job_id IS NULL AND t.provider_lease_effect_id IS NULL AND t.provider_lease_expires_at IS NULL AND a.origin='https://old.example' AND t.destination_name IN ('app','other')`); n != moved {
						t.Fatalf("%d targets wait for a push on their old route, want %d", n, moved)
					}
					if n := recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_outbox WHERE route_move_id='move_before' AND state='superseded' AND finished_at IS NOT NULL AND lease_owner IS NULL AND lease_expires_at IS NULL`); n != moved {
						t.Fatalf("%d jobs of the canceled move are settled, want %d", n, moved)
					}
					if n := recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_targets t JOIN adapters a ON a.id=t.adapter_id LEFT JOIN adapter_outbox j ON j.target_id=t.id WHERE a.state='tombstoned' AND t.sync_status='converging' AND (t.id='tgt_gone' AND t.state='tombstoned' AND j.state='queued' OR t.id='tgt_left' AND t.state='moving')`); n != 2 {
						t.Fatalf("the restore left %d of the 2 targets of the deleted adapter alone", n)
					}
					write(authz.OpAdapterCredentialSet, func(ctx context.Context, r store.Repos, p authz.Proof) error {
						result, err := r.Adapters().ReplaceCredential(ctx, p, store.AdapterCredentialMutation{AdapterID: "adp_move", CredentialCiphertext: []byte("again-sealed"), AuthorityPrincipalID: "usr_744", At: now})
						if err == nil && result.TargetCount != 2 {
							t.Errorf("the new credential reaches %d targets, want 2", result.TargetCount)
						}
						return err
					})
					write(authz.OpAdapterSync, func(ctx context.Context, r store.Repos, p authz.Proof) error {
						_, err := r.Adapters().EnqueueManual(ctx, p, "tgt_pause", "usr_744", now)
						return err
					})
					if job, ok, err := runtime.ClaimDue(t.Context(), "worker", now.Add(time.Second), now.Add(adapter.LeaseTime)); err != nil || !ok || job.Kind != adapter.Converge || job.TargetID != "tgt_pause" {
						t.Fatalf("claim the push after the restore: %+v, %t, %v", job, ok, err)
					}
					if then == "move" {
						move("move_after")
						return
					}
					write(authz.OpAdapterDelete, func(ctx context.Context, r store.Repos, p authz.Proof) error {
						_, err := r.Adapters().TeardownTarget(ctx, p, "tgt_pause", false, now)
						return err
					})
				})
			}
		}
	}
}
