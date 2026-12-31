package isolation

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	storetx "github.com/Hikyo-Org/hikyo/internal/store/tx"
	"github.com/Hikyo-Org/hikyo/internal/testutil/sealfixture"
)

func TestGitLabPendingReservationUsesExactDestinationScope(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"production", "staging"} {
		t.Run(scope, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				seedGitLabMoves(t, db, scope)
				runtime := generatedAdapterRuntime(db)
				now := time.Now().UTC()
				queued, err := runtime.Enqueue(t.Context(), adapter.Job{OrgID: "org_gitlab", ProjectID: "prj_gitlab", EnvironmentID: "env_gitlab_second", TargetID: "tgt_gitlab_b", Kind: adapter.Converge, AuthorityPrincipal: "usr_gitlab"}, now.Add(-time.Second))
				if err != nil {
					t.Fatal(err)
				}
				if err := gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
					_, err := r.Adapters().MoveTarget(ctx, p, store.AdapterRouteMoveMutation{MoveID: "arm_reserve_scope", Target: gitLabPendingTarget("tgt_gitlab_a", "production", "new-api"), ExpectedGeneration: 1, AuthorityPrincipalID: "usr_gitlab", KeepRemote: true, At: now})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				// Reproduce the provider-name collision independently of configure
				// preflight, including its same-scope refusal control.
				execRealAdoption(t, db, `UPDATE adapter_targets SET destination_name='new-api',destination_id=99 WHERE id='tgt_gitlab_b'`)
				job, ok, err := runtime.ClaimDue(t.Context(), "scope-reserve", now.Add(time.Second), now.Add(time.Minute))
				if err != nil || !ok || job.ID != queued.ID {
					t.Fatalf("claim reservation: %+v %v %v", job, ok, err)
				}
				effect := adapter.Effect{Surface: adapter.Secret, EffectiveName: "P_TOKEN", Disposition: adapter.Create, KeyID: "key_gitlab_move"}
				journal := runtime.Journal(job)
				if err := journal.Gate(t.Context(), effect); err != nil {
					t.Fatalf("reservation authority gate: %v", err)
				}
				state, err := journal.Reserve(t.Context(), effect)
				if scope == "production" {
					if !errors.Is(err, adapter.ErrConflict) {
						t.Fatalf("same-scope reservation accepted: %s %v", state, err)
					}
					if n := queryInt(t, db, `SELECT COUNT(*) FROM adapter_ledger WHERE target_id='tgt_gitlab_b'`); n != 0 {
						t.Fatalf("refused reservation wrote custody: %d", n)
					}
				} else if err != nil || state != adapter.Reserved {
					t.Fatalf("distinct-scope reservation refused: %s %v", state, err)
				} else if got := queryString(t, db, `SELECT destination_scope FROM adapter_ledger WHERE target_id='tgt_gitlab_b'`); got != scope {
					t.Fatalf("reservation scope=%q want %q", got, scope)
				}
			})
		})
	}
}

func TestGitLabActivationUsesExactConfiguredAndLedgerScope(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"production", "staging"} {
		t.Run(scope, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				seedGitLabMoves(t, db, scope)
				now := time.Now().UTC()
				if err := gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
					_, err := r.Adapters().MoveTarget(ctx, p, store.AdapterRouteMoveMutation{MoveID: "arm_activate_scope", Target: gitLabPendingTarget("tgt_gitlab_a", "production", "new-api"), ExpectedGeneration: 1, AuthorityPrincipalID: "usr_gitlab", KeepRemote: true, At: now})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				execRealAdoption(t, db, `UPDATE adapter_targets SET destination_name='new-api',destination_id=99 WHERE id='tgt_gitlab_b'`)
				execRealAdoption(t, db, fmt.Sprintf(`INSERT INTO adapter_ledger(id,org_id,project_id,environment_id,target_id,provider_origin,destination_kind,repository_id,destination_id,destination_scope,surface,effective_name,normalized_name,state,updated_at) VALUES ('led_scope_control','org_gitlab','prj_gitlab','env_gitlab_second','tgt_gitlab_b','https://gitlab.old.example','repository',0,99,'%s','secret','P_TOKEN','P_TOKEN','owned','2026-10-01T00:00:00Z')`, scope))
				runtime := generatedAdapterRuntime(db)
				job, ok, err := runtime.ClaimDue(t.Context(), "scope-activate", now.Add(time.Second), now.Add(time.Minute))
				if err != nil || !ok || job.Kind != adapter.Activate {
					t.Fatalf("claim activation: %+v %v %v", job, ok, err)
				}
				if err := runtime.Journal(job).Gate(t.Context(), adapter.Effect{}); err != nil {
					t.Fatalf("activation authority gate: %v", err)
				}
				if _, err := runtime.LoadActivation(t.Context(), job); err != nil {
					t.Fatalf("load pending route: %v", err)
				}
				err = runtime.Activate(t.Context(), job, adapter.Connection{Version: "scope-fixture", DestinationID: 99}, now.Add(2*time.Second))
				if scope == "production" {
					if !errors.Is(err, adapter.ErrConflict) {
						t.Fatalf("same-scope activation accepted: %v", err)
					}
					if got := queryString(t, db, `SELECT state FROM adapter_outbox WHERE route_move_id='arm_activate_scope'`); got != "running" {
						t.Fatalf("refused activation did not roll back: %s", got)
					}
				} else if err != nil {
					t.Fatalf("distinct-scope activation refused: %v", err)
				} else if got := queryString(t, db, `SELECT state FROM adapter_route_moves WHERE id='arm_activate_scope'`); got != "completed" {
					t.Fatalf("distinct-scope activation unfinished: %s", got)
				}
				if got := queryString(t, db, `SELECT state||':'||destination_scope FROM adapter_ledger WHERE id='led_scope_control'`); got != "owned:"+scope {
					t.Fatalf("activation changed sibling custody: %s", got)
				}
			})
		})
	}
}

func seedGitLabMoves(t *testing.T, db *store.DB, secondScope string) {
	t.Helper()
	seedGitLabDB(t, db, gitLabE2E{origin: "https://gitlab.old.example"}, adapter.Target{ID: "tgt_gitlab_a", Environment: "env_gitlab_e2e", NamePrefix: "P_", Destination: adapter.Destination{Owner: "team", Name: "api-a", Scope: "production", NumericID: 42}})
	execRealAdoption(t, db, `INSERT INTO environments(id,org_id,project_id,name,note,created_at,display_order) VALUES ('env_gitlab_second','org_gitlab','prj_gitlab','second','','2026-08-17T00:00:00Z',1)`)
	execRealAdoption(t, db, `UPDATE adapters SET credential_ciphertext=$1 WHERE id='adp_gitlab'`, []byte("sealed-fixture"))
	for _, q := range []string{
		`INSERT INTO grants(id,principal_id,capability,org_id,project_id,created_at) VALUES ('gr_gitlab_moves','usr_gitlab','manage-adapters','org_gitlab','prj_gitlab','2026-08-17T00:00:00Z')`,
		`INSERT INTO grants(id,principal_id,capability,org_id,project_id,created_at) VALUES ('gr_gitlab_reveal','usr_gitlab','reveal','org_gitlab','prj_gitlab','2026-08-17T00:00:00Z')`,
		`INSERT INTO keys(id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,created_at) VALUES ('key_gitlab_move','org_gitlab','prj_gitlab','TOKEN','','secret','',FALSE,'','optional','none','none','2026-08-17T00:00:00Z')`,
		`INSERT INTO adapter_target_keys(org_id,project_id,environment_id,target_id,adapter_id,key_id) VALUES ('org_gitlab','prj_gitlab','env_gitlab_e2e','tgt_gitlab_a','adp_gitlab','key_gitlab_move')`,
	} {
		execRealAdoption(t, db, q)
	}
	execRealAdoption(t, db, `INSERT INTO adapter_targets(id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,created_at,destination_scope) VALUES ('tgt_gitlab_b','org_gitlab','prj_gitlab','env_gitlab_second','adp_gitlab','repository','team','api-b',43,'P_',1,'active','never','2026-08-17T00:00:00Z',$1)`, secondScope)
	execRealAdoption(t, db, `INSERT INTO adapter_target_keys(org_id,project_id,environment_id,target_id,adapter_id,key_id) VALUES ('org_gitlab','prj_gitlab','env_gitlab_second','tgt_gitlab_b','adp_gitlab','key_gitlab_move')`)
}

// gitLabMoveService is a service with a readable stored credential, which the
// destination shape check of a move needs.
func gitLabMoveService(t *testing.T, db *store.DB) *service.Adapters {
	t.Helper()
	keyring := probeKeyring(t, db)
	sealer, err := keyring.ForProject(t.Context(), "org_gitlab", "prj_gitlab")
	if err != nil {
		t.Fatal(err)
	}
	execRealAdoption(t, db, `UPDATE adapters SET credential_ciphertext=$1 WHERE id='adp_gitlab'`,
		sealfixture.Field(t, sealer, adapter.CredentialAAD("org_gitlab", "prj_gitlab", "adp_gitlab"), []byte("glpat-fixture")))
	return &service.Adapters{DB: db, Keyring: keyring, ModuleFactory: func(adapter.Provider, adapter.Config, string) (*adapter.ModuleLease, error) {
		return adapter.NewModuleLease(shapeModule{}, func() {})
	}}
}

func gitLabMoveWrite(t *testing.T, db *store.DB, fn func(context.Context, store.Repos, authz.Proof) error) error {
	t.Helper()
	return storetx.Write(t.Context(), db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		p, err := az.Authorize(ctx, authz.Identity{Principal: "usr_gitlab"}, authz.OpAdapterConfigure, domain.Scope{Org: "org_gitlab", Project: "prj_gitlab"})
		if err != nil {
			return err
		}
		return fn(ctx, r, p)
	})
}
func gitLabPendingTarget(id, scope, name string) store.AdapterTargetMutation {
	return store.AdapterTargetMutation{ID: id, AdapterID: "adp_gitlab", EnvironmentID: "env_gitlab_e2e", DestinationKind: "repository", DestinationOwner: "team", DestinationName: name, DestinationScope: scope, NamePrefix: "P_", VariableProtected: true, KeyIDs: []string{"key_gitlab_move"}}
}
func gitLabAttention(t *testing.T, db *store.DB, move string) {
	t.Helper()
	execRealAdoption(t, db, `UPDATE adapter_outbox SET state='superseded' WHERE route_move_id=$1`, move)
	execRealAdoption(t, db, `UPDATE adapter_targets SET active_job_id=NULL,provider_lease_job_id=NULL,provider_lease_expires_at=NULL WHERE id IN (SELECT target_id FROM adapter_route_move_targets WHERE move_id=$1)`, move)
	execRealAdoption(t, db, `UPDATE adapter_route_moves SET state='attention_required' WHERE id=$1`, move)
}
func assertGitLabMoveScopes(t *testing.T, move store.AdapterMove, want map[string]string) {
	t.Helper()
	if len(move.Targets) != len(want) {
		t.Fatalf("targets=%d want%d", len(move.Targets), len(want))
	}
	for _, target := range move.Targets {
		if target.DestinationScope != want[target.TargetID] {
			t.Fatalf("target%s scope=%q want%q", target.TargetID, target.DestinationScope, want[target.TargetID])
		}
	}
}
func TestGitLabOriginMoveScopesSurviveResume(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		seedGitLabMoves(t, db, "staging")
		// Same GitLab destination and prefix, separated only by scope.
		execRealAdoption(t, db, `UPDATE adapter_targets SET destination_name='api-a',destination_id=42 WHERE id='tgt_gitlab_b'`)
		err := gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
			_, err := r.Adapters().MoveOrigin(ctx, p, store.AdapterOriginMoveMutation{MoveID: "arm_scopes", AdapterID: "adp_gitlab", Origin: "https://gitlab.new.example", PendingCredentialCiphertext: []byte("sealed-fixture"), AuthorityPrincipalID: "usr_gitlab", KeepRemote: true, At: time.Now().UTC()})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"tgt_gitlab_a": "production", "tgt_gitlab_b": "staging"}
		if err := gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
			m, err := r.Adapters().Move(ctx, p, "arm_scopes")
			if err == nil {
				assertGitLabMoveScopes(t, m, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		gitLabAttention(t, db, "arm_scopes")
		if err := gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
			m, err := r.Adapters().ReplaceMoveOrigin(ctx, p, "arm_scopes", "https://gitlab.retry.example", []byte("sealed-replacement"), "usr_gitlab", time.Now().UTC())
			if err == nil {
				assertGitLabMoveScopes(t, m, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
}
func TestGitLabTargetMovesScopeClaimsAndResume(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		seedGitLabMoves(t, db, "staging")
		move := func(id, scope, moveID string) error {
			return gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
				_, err := r.Adapters().MoveTarget(ctx, p, store.AdapterRouteMoveMutation{MoveID: moveID, Target: gitLabPendingTarget(id, scope, "new-api"), ExpectedGeneration: 1, AuthorityPrincipalID: "usr_gitlab", KeepRemote: true, At: time.Now().UTC()})
				return err
			})
		}
		if err := move("tgt_gitlab_a", "staging", "arm_wrong_scope"); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("initial move changed scope: %v", err)
		}
		if err := move("tgt_gitlab_a", "production", "arm_a"); err != nil {
			t.Fatal(err)
		}
		add := func(scope string) error {
			return gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
				target := gitLabPendingTarget("tgt_gitlab_c", scope, "new-api")
				target.EnvironmentID = "env_gitlab_second"
				target.DestinationID = 99
				_, err := r.Adapters().AddTarget(ctx, p, store.AdapterTargetUpdate{Target: target, AuthorityPrincipalID: "usr_gitlab", At: time.Now().UTC()})
				return err
			})
		}
		if err := add("production"); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("same pending scope allowed: %v", err)
		}
		if err := add("staging"); err != nil {
			t.Fatalf("distinct pending scope refused: %v", err)
		}
		gitLabAttention(t, db, "arm_a")
		replace := func(scope string) error {
			m, err := gitLabMoveService(t, db).ResumeTargetMove(t.Context(), service.LocalPrincipal("usr_gitlab"), domain.Scope{Org: "org_gitlab", Project: "prj_gitlab"}, "arm_a", service.UpdateAdapterTargetRequest{
				TargetID: "tgt_gitlab_a", Target: service.AdapterTargetInput{EnvironmentID: "env_gitlab_e2e", DestinationKind: "repository", DestinationOwner: "team", DestinationName: "retry-api", DestinationScope: scope, NamePrefix: "P_", VariableProtected: true, KeyIDs: []string{"key_gitlab_move"}},
			})
			if err == nil {
				assertGitLabMoveScopes(t, m, map[string]string{"tgt_gitlab_a": "production"})
			}
			return err
		}
		if err := replace("staging"); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("scope mutation accepted: %v", err)
		}
		// Older clients omit scope; service must retain the immutable pending scope.
		if err := replace(""); err != nil {
			t.Fatalf("resume lost scope: %v", err)
		}
	})
}
func TestGitLabConfiguredMoveScopeConflicts(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"production", "staging"} {
		t.Run(scope, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				seedGitLabMoves(t, db, scope)
				err := gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
					_, err := r.Adapters().MoveTarget(ctx, p, store.AdapterRouteMoveMutation{MoveID: "arm_configured", Target: gitLabPendingTarget("tgt_gitlab_a", "production", "api-b"), ExpectedGeneration: 1, AuthorityPrincipalID: "usr_gitlab", KeepRemote: true, At: time.Now().UTC()})
					return err
				})
				if scope == "production" && !errors.Is(err, domain.ErrConflict) {
					t.Fatalf("configured same-scope collision: %v", err)
				}
				if scope == "staging" && err != nil {
					t.Fatalf("different configured scope refused: %v", err)
				}
			})
		})
	}
}

func TestGitLabMovesRejectFlagChangesAndPreservePendingState(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		seedGitLabMoves(t, db, "staging")
		execRealAdoption(t, db, `UPDATE adapter_targets SET variable_protected=TRUE,variable_hidden=TRUE WHERE id='tgt_gitlab_a'`)
		target := gitLabPendingTarget("tgt_gitlab_a", "production", "new-api")
		target.VariableProtected, target.VariableHidden = true, true
		changes := []func(*store.AdapterTargetMutation){func(x *store.AdapterTargetMutation) { x.VariableProtected = false }, func(x *store.AdapterTargetMutation) { x.VariableHidden = false }, func(x *store.AdapterTargetMutation) { x.VariableExpand = true }}
		begin := func(m store.AdapterTargetMutation) error {
			return gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
				_, err := r.Adapters().MoveTarget(ctx, p, store.AdapterRouteMoveMutation{MoveID: "arm_flags", Target: m, ExpectedGeneration: 1, AuthorityPrincipalID: "usr_gitlab", KeepRemote: true, At: time.Now().UTC()})
				return err
			})
		}
		for _, change := range changes {
			changed := target
			change(&changed)
			if err := begin(changed); !errors.Is(err, domain.ErrInvalid) {
				t.Fatalf("move flag change: %v", err)
			}
		}
		if got := queryInt(t, db, "SELECT COUNT(*) FROM adapter_route_moves WHERE id='arm_flags'"); got != 0 {
			t.Fatal("refused move persisted route")
		}
		if err := begin(target); err != nil {
			t.Fatalf("unchanged flags: %v", err)
		}
		gitLabAttention(t, db, "arm_flags")
		assertPending := func() {
			t.Helper()
			if err := gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
				move, err := r.Adapters().Move(ctx, p, "arm_flags")
				if err != nil {
					return err
				}
				assertGitLabMoveScopes(t, move, map[string]string{"tgt_gitlab_a": "production"})
				if move.State != "attention_required" || move.Targets[0].DestinationName != "new-api" {
					t.Fatalf("refusal changed pending move: %+v", move)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if got := queryInt(t, db, "SELECT COUNT(*) FROM adapter_targets WHERE id='tgt_gitlab_a' AND variable_protected=TRUE AND variable_hidden=TRUE AND variable_expand=FALSE"); got != 1 {
				t.Fatal("refusal changed variable flags")
			}
		}
		for _, change := range changes {
			changed := target
			changed.DestinationName = "ignored"
			change(&changed)
			err := gitLabMoveWrite(t, db, func(ctx context.Context, r store.Repos, p authz.Proof) error {
				_, err := r.Adapters().ReplaceMoveTarget(ctx, p, "arm_flags", changed, "usr_gitlab", time.Now().UTC())
				return err
			})
			if !errors.Is(err, domain.ErrInvalid) {
				t.Fatalf("replacement flag change: %v", err)
			}
			assertPending()
		}
		disabled := false
		svc := gitLabMoveService(t, db)
		req := service.UpdateAdapterTargetRequest{TargetID: target.ID, Target: service.AdapterTargetInput{EnvironmentID: target.EnvironmentID, DestinationKind: target.DestinationKind, DestinationOwner: target.DestinationOwner, DestinationName: "retry-api", DestinationScope: "production", NamePrefix: "P_", KeyIDs: target.KeyIDs}, Flags: &service.AdapterTargetFlagPatch{VariableProtected: &disabled}}
		scope := domain.Scope{Org: "org_gitlab", Project: "prj_gitlab"}
		if _, err := svc.ResumeTargetMove(t.Context(), service.LocalPrincipal("usr_gitlab"), scope, "arm_flags", req); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("service resumed changed flags: %v", err)
		}
		assertPending()
		req.Flags = nil
		if _, err := svc.ResumeTargetMove(t.Context(), service.LocalPrincipal("usr_gitlab"), scope, "arm_flags", req); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("direct all-false flags accepted: %v", err)
		}
		assertPending()
		req.Flags = &service.AdapterTargetFlagPatch{}
		resumed, err := svc.ResumeTargetMove(t.Context(), service.LocalPrincipal("usr_gitlab"), scope, "arm_flags", req)
		if err != nil {
			t.Fatalf("omitted flags resume: %v", err)
		}
		assertGitLabMoveScopes(t, resumed, map[string]string{"tgt_gitlab_a": "production"})
	})
}
