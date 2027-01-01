package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// startMove opens a move of the seeded adapter. A move that keeps its remote names has no scrub.
func startMove(t *testing.T, db *store.DB, kind string, job adapter.JobKind, at time.Time) (*store.AdapterRuntime, adapter.Job) {
	t.Helper()
	seedMovePolicy(t, db, kind == "origin")
	execAdapter(t, db, `UPDATE adapter_outbox SET state='superseded',finished_at=created_at`)
	execAdapter(t, db, `UPDATE adapter_targets SET active_job_id=NULL`)
	if err := movePolicyWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
		keep := job == adapter.Activate
		if kind == "origin" {
			_, err := r.Adapters().MoveOrigin(ctx, p, store.AdapterOriginMoveMutation{MoveID: "move_stop", AdapterID: "adp_move", Origin: "https://next.example", PendingCredentialCiphertext: []byte("next-sealed"), AuthorityPrincipalID: "usr_744", KeepRemote: keep, At: at})
			return err
		}
		_, err := r.Adapters().MoveTarget(ctx, p, store.AdapterRouteMoveMutation{MoveID: "move_stop", Target: movePolicyTarget("tgt_pause", "next"), ExpectedGeneration: 1, AuthorityPrincipalID: "usr_744", KeepRemote: keep, At: at})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	runtime := store.NewAdapterRuntime(db, func(context.Context, adapter.Job, adapter.Effect) error { return nil })
	claimed, ok, err := runtime.ClaimDue(t.Context(), "stop-worker", at.Add(time.Second), at.Add(adapter.LeaseTime))
	if err != nil || !ok || claimed.Kind != job || claimed.RouteMoveID != "move_stop" {
		t.Fatalf("claim %s: job=%+v ok=%t err=%v", job, claimed, ok, err)
	}
	return runtime, claimed
}

// The audit events of a job that ends, as jobAudit lists them.
const (
	lostGeneration   = `adapter.abort failure {"cause":"generation"}`
	lostAuthority    = `adapter.abort failure {"cause":"authority"}`
	leftNames        = `adapter.scrub failure {"orphaned":["secret:DB_URL"]}`
	leftNoNames      = `adapter.scrub success {"orphaned":null}`
	failedActivation = `adapter.test failure {}`
)

// What the operator reads when a stopped move cannot be resumed.
const heldNames = "the move still owns names on the old route; cancel it, then start it again, and keep the old names if Hikyo cannot remove them"

// Whatever final failure stops a job of a move, its operator can cancel the move.
func runStoppedMoveCanBeCanceled(t *testing.T, engine store.Engine) {
	other := errors.New("activation loader is not configured")
	for _, tt := range []struct {
		kind  string
		job   adapter.JobKind
		cause error
		class adapter.ErrorClass
		audit []string
	}{
		{"target", adapter.Scrub, adapter.ErrAckForged, adapter.ErrorClassProviderAmbiguous, []string{leftNames}},
		{"target", adapter.Scrub, adapter.ErrSuperseded, adapter.ErrorClassRefused, []string{lostGeneration, leftNames}},
		{"origin", adapter.Scrub, adapter.ErrAckForged, adapter.ErrorClassProviderAmbiguous, []string{leftNames}},
		{"origin", adapter.Scrub, adapter.ErrUnauthorized, adapter.ErrorClassRefused, []string{lostAuthority, leftNames}},
		{"target", adapter.Activate, adapter.ErrUnauthorized, adapter.ErrorClassRefused, []string{lostAuthority, failedActivation}},
		{"target", adapter.Activate, other, adapter.ErrorClassNetwork, []string{failedActivation}},
		{"origin", adapter.Activate, adapter.ErrSuperseded, adapter.ErrorClassRefused, []string{lostGeneration}},
		{"origin", adapter.Activate, adapter.ErrAckForged, adapter.ErrorClassProviderAmbiguous, []string{failedActivation}},
	} {
		t.Run(fmt.Sprintf("%s/%s/%v", tt.kind, tt.job, tt.cause), func(t *testing.T) {
			db := repositoryRecoveryDB(t, engine)
			now := time.Now().UTC()
			runtime, claimed := startMove(t, db, tt.kind, tt.job, now)
			targets := 1
			var sibling adapter.Job
			if tt.kind == "origin" {
				targets = 2
				// The job of the other target runs already.
				var ok bool
				var err error
				if sibling, ok, err = runtime.ClaimDue(t.Context(), "other-worker", now.Add(time.Second), now.Add(adapter.LeaseTime)); err != nil || !ok {
					t.Fatalf("claim the other target: ok=%t err=%v", ok, err)
				}
			}
			if err := runtime.Fail(t.Context(), claimed, 0, now, tt.cause); err != nil {
				t.Fatal(err)
			}
			if tt.kind == "origin" {
				if err := runtime.Fail(t.Context(), sibling, 0, now, tt.cause); !errors.Is(err, adapter.ErrSuperseded) {
					t.Fatalf("the job of the other target settled after the move stopped: %v", err)
				}
			}
			if got := jobAudit(t, db, claimed); !slices.Equal(got, tt.audit) {
				t.Errorf("the audit trail holds %q, want %q", got, tt.audit)
			}
			if recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_route_moves WHERE id='move_stop' AND state='attention_required'`) != 1 {
				t.Fatal("the move does not wait for its operator")
			}
			if n := recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_outbox WHERE state IN ('queued','running')`); n != 0 {
				t.Fatalf("%d jobs of the stopped move can still run", n)
			}
			if n := recoveryCount(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM adapter_targets WHERE state='moving' AND sync_status='failed' AND CAST(drift_attention AS INTEGER)=1 AND last_error_class='%s'`, tt.class)); n != targets {
				t.Fatalf("%d of %d targets show the class %s", n, targets, tt.class)
			}
			// The old names are still owned, so no other route may replace the pending one.
			if tt.job == adapter.Scrub {
				err := movePolicyWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
					if tt.kind == "origin" {
						_, err := r.Adapters().ReplaceMoveOrigin(ctx, p, "move_stop", "https://replacement.example", []byte("replacement-sealed"), "usr_744", now)
						return err
					}
					_, err := r.Adapters().ReplaceMoveTarget(ctx, p, "move_stop", movePolicyTarget("tgt_pause", "replacement"), "usr_744", now)
					return err
				})
				// The conflict answers 409 with this detail.
				var detail interface{ SafeDetail() string }
				if !errors.Is(err, adapter.ErrOperatorReview) || !errors.Is(err, store.ErrConflict) || !errors.As(err, &detail) || detail.SafeDetail() != heldNames {
					t.Fatalf("replacement with owned names = %v, want a conflict with %q", err, heldNames)
				}
			}
			if err := movePolicyWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
				_, err := r.Adapters().CancelMove(ctx, p, "move_stop", "usr_744", now)
				return err
			}); err != nil {
				t.Fatalf("cancel: %v", err)
			}
			if recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_route_moves WHERE id='move_stop' AND state='canceled'`) != 1 ||
				recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_outbox WHERE kind='converge' AND state='queued'`) != targets ||
				recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_targets WHERE state='active'`) != targets {
				t.Fatal("the cancel did not bring back the old route")
			}
		})
	}
}

func TestStoppedMoveCanBeCanceledSQLite(t *testing.T) {
	t.Parallel()
	runStoppedMoveCanBeCanceled(t, store.EngineSQLite)
}

func TestStoppedMoveCanBeCanceledPostgres(t *testing.T) {
	t.Parallel()
	runStoppedMoveCanBeCanceled(t, store.EnginePostgres)
}

// jobAudit lists every audit event of the database as type, outcome and payload. All of them
// must be about the given job and its target.
func jobAudit(t *testing.T, db *store.DB, job adapter.Job) []string {
	t.Helper()
	events := make([]string, recoveryCount(t, db, `SELECT COUNT(*) FROM audit_tenant_events`))
	for i := range events {
		var of string
		queryAdapterRow(t, db, fmt.Sprintf(`SELECT type || ' ' || outcome || ' ' || REPLACE(CAST(payload AS TEXT),' ',''),correlation_id || ' ' || object_id FROM audit_tenant_events ORDER BY type LIMIT 1 OFFSET %d`, i), &events[i], &of)
		if of != job.ID+" "+job.TargetID {
			t.Errorf("the event %q is about %s, not about %s %s", events[i], of, job.ID, job.TargetID)
		}
	}
	return events
}

// A restore by an older release closed every move and left its jobs. Each job must still settle
// once, or the worker claims it again after every lease.
func TestAJobOfAClosedMoveSettles(t *testing.T) {
	t.Parallel()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		for _, tt := range []struct {
			kind  string
			job   adapter.JobKind
			cause error
			audit []string
		}{
			{"target", adapter.Scrub, adapter.ErrSuperseded, []string{lostGeneration, leftNames}},
			{"target", adapter.Scrub, adapter.ErrUnauthorized, []string{lostAuthority, leftNames}},
			// The restore also removed the credential, so the names stay at the provider.
			{"target", adapter.Scrub, adapter.ErrProviderAuth, []string{leftNames}},
			{"origin", adapter.Scrub, adapter.ErrProviderAuth, []string{leftNames}},
			// The operator set a new credential after the restore.
			{"target", adapter.Scrub, nil, []string{leftNoNames}},
			{"origin", adapter.Scrub, nil, []string{leftNoNames}},
			// LoadActivation finds no open move, or the gate finds no authority.
			{"target", adapter.Activate, adapter.ErrSuperseded, []string{lostGeneration}},
			{"target", adapter.Activate, adapter.ErrUnauthorized, []string{lostAuthority, failedActivation}},
		} {
			t.Run(fmt.Sprintf("%s/%s/%s/%v", engine, tt.kind, tt.job, tt.cause), func(t *testing.T) {
				db := repositoryRecoveryDB(t, engine)
				now := time.Now().UTC()
				runtime, claimed := startMove(t, db, tt.kind, tt.job, now)
				execAdapter(t, db, `UPDATE adapter_route_moves SET pending_credential_ciphertext=NULL,pending_origin=NULL,state='canceled'`)
				jobs := recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_outbox`)
				if tt.job == adapter.Activate {
					if _, err := runtime.LoadActivation(t.Context(), claimed); !errors.Is(err, adapter.ErrSuperseded) {
						t.Fatalf("the activation of a closed move = %v, want %v", err, adapter.ErrSuperseded)
					}
				}
				state, names := "failed", `[]`
				if tt.cause == nil {
					state = "succeeded"
					// A successful scrub released the name before.
					execAdapter(t, db, `UPDATE adapter_ledger SET state='released' WHERE target_id='`+claimed.TargetID+`'`)
					if err := runtime.Succeed(t.Context(), claimed, 0, nil, now); err != nil {
						t.Fatal(err)
					}
				} else if err := runtime.Fail(t.Context(), claimed, 0, now, tt.cause); err != nil {
					t.Fatal(err)
				}
				if errors.Is(tt.cause, adapter.ErrProviderAuth) {
					names = `["secret:DB_URL"]`
				}
				if recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_outbox WHERE id='`+claimed.ID+`' AND state='`+state+`'`) != 1 || recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_outbox`) != jobs {
					t.Fatal("the job did not settle, or another one followed")
				}
				if recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_route_moves WHERE state='canceled'`) != 1 || recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_targets WHERE id='`+claimed.TargetID+`' AND state='moving' AND active_job_id IS NULL`) != 1 {
					t.Fatal("the job changed the closed move, or its target still names the job")
				}
				// The other target of an origin move settles its own job.
				if tt.kind == "origin" && recoveryCount(t, db, `SELECT COUNT(*) FROM adapter_targets t JOIN adapter_outbox o ON o.target_id=t.id JOIN adapter_ledger l ON l.target_id=t.id WHERE t.id<>'`+claimed.TargetID+`' AND CAST(t.drift_attention AS INTEGER)=0 AND o.kind='scrub' AND o.state='queued' AND l.state='owned'`) != 1 {
					t.Fatal("the job changed the other target")
				}
				var orphaned string
				var attention, held int
				queryAdapterRow(t, db, `SELECT CAST(m.orphaned_names AS TEXT),CAST(t.drift_attention AS INTEGER),(SELECT COUNT(*) FROM adapter_ledger l WHERE l.target_id=t.id AND l.state<>'released') FROM adapter_route_move_targets m JOIN adapter_targets t ON t.id=m.target_id WHERE t.id='`+claimed.TargetID+`'`, &orphaned, &attention, &held)
				if left := names != `[]`; tt.job == adapter.Scrub && (orphaned != names || (attention == 1) != left || (held == 0) != (left || tt.cause == nil)) {
					t.Fatalf("the move shows the names %s, attention %d and %d held names, want %s", orphaned, attention, held, names)
				}
				if got := jobAudit(t, db, claimed); !slices.Equal(got, tt.audit) {
					t.Fatalf("the audit trail holds %q, want %q", got, tt.audit)
				}
			})
		}
	}
}
