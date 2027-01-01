package service

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

func TestSelfConfigOriginRecovery(t *testing.T) {
	t.Parallel()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			for _, test := range []struct {
				name, factor, target, old, served, next            string
				password, totp, unconfirmed, removed, wrongAccount bool
				passwordStale, totpStale, staleReview, unknownOld  bool
				unreadableOld                                      bool
				age                                                time.Duration
				want                                               error
			}{
				{name: "passkey_cannot_retire_own_rp", factor: "webauthn", password: true, totp: true, want: domain.ErrInvalid},
				{name: "totp_and_password", factor: "totp", password: true, totp: true},
				{name: "same_hostname_port_change", factor: "webauthn", target: "https://old.example:8443"},
				// A passkey belongs to the exact text of the hostname.
				{name: "to_capitals", factor: "totp", password: true, totp: true, target: "https://OLD.example", want: domain.ErrInvalid},
				{name: "from_capitals", factor: "totp", password: true, totp: true, old: "https://OLD.example", target: "https://old.example"},
				{name: "from_capitals_passkey", factor: "webauthn", password: true, totp: true, old: "https://OLD.example", target: "https://old.example", want: domain.ErrInvalid},
				{name: "same_capitals_port_change", factor: "webauthn", old: "https://OLD.example", target: "https://OLD.example:8443"},
				// The first managed origin can keep the capitals that the listener of the node has.
				{name: "keep_served_capitals", factor: "totp", password: true, totp: true, unknownOld: true, served: "http://Old.example:8080", next: "https://Old.example", target: "https://Old.example"},
				{name: "listener_to_capitals", factor: "totp", password: true, totp: true, old: "http://localhost:8080", target: "http://localhost:8080", served: "http://old.example:8080", next: "http://New.example:8080", want: domain.ErrInvalid},
				{name: "listener_passkey", factor: "webauthn", password: true, totp: true, old: "http://localhost:8080", target: "http://localhost:8080", served: "http://old.example:8080", next: "http://new.example:8080", want: domain.ErrInvalid},
				{name: "listener", factor: "totp", password: true, totp: true, old: "http://localhost:8080", target: "http://localhost:8080", served: "http://old.example:8080", next: "http://new.example:8080"},
				{name: "password_missing", factor: "totp", totp: true, want: domain.ErrInvalid},
				{name: "totp_missing", factor: "totp", password: true, want: domain.ErrInvalid},
				{name: "totp_unconfirmed", factor: "totp", password: true, totp: true, unconfirmed: true, want: domain.ErrInvalid},
				{name: "factor_removed_after_proof", factor: "totp", password: true, totp: true, removed: true, want: domain.ErrInvalid},
				{name: "another_accounts_credentials", factor: "totp", password: true, totp: true, wrongAccount: true, want: domain.ErrInvalid},
				{name: "password_stale_epoch", factor: "totp", password: true, totp: true, passwordStale: true, want: domain.ErrInvalid},
				{name: "totp_stale_epoch", factor: "totp", password: true, totp: true, totpStale: true, want: domain.ErrInvalid},
				{name: "stale_exact_proof", factor: "totp", password: true, totp: true, age: 5 * time.Minute, want: ErrReauthWindowExpired},
				// An instance that booted without a managed origin can be given
				// one, under the proof a hostname change needs (#1786).
				{name: "unset_old_origin", factor: "totp", password: true, totp: true, unknownOld: true},
				{name: "unset_old_origin_passkey", factor: "webauthn", password: true, totp: true, unknownOld: true, want: domain.ErrInvalid},
				{name: "unset_old_origin_of_served_hostname_passkey", factor: "webauthn", password: true, totp: true, unknownOld: true, served: "http://new.example:8080", want: domain.ErrInvalid},
				{name: "unset_old_origin_password_missing", factor: "totp", totp: true, unknownOld: true, want: domain.ErrInvalid},
				{name: "unset_old_origin_totp_missing", factor: "totp", password: true, unknownOld: true, want: domain.ErrInvalid},
				{name: "origin_removed", factor: "totp", password: true, totp: true, target: "unset", want: domain.ErrInvalid},
				{name: "unreadable_old_origin", factor: "totp", password: true, totp: true, unreadableOld: true, want: domain.ErrInvalid},
				{name: "stale_worker_review", factor: "totp", password: true, totp: true, staleReview: true, want: domain.ErrConflict},
			} {
				t.Run(test.name, func(t *testing.T) {
					t.Parallel()
					cfg := store.Config{Engine: engine, Path: filepath.Join(t.TempDir(), "origin.db")}
					if engine == store.EnginePostgres {
						cfg = selfConfigPostgres(t)
					}
					s, local := selfConfigFixtureConfig(t, cfg, map[string]string{"HIKYO_UPDATE_CHANNEL": "off"})
					actor, session := selfConfigSession(t, s, local)
					binding, err := s.bindingForActor(t.Context(), actor, authz.OpSelfConfigApply)
					if err != nil {
						t.Fatal(err)
					}
					job := store.SelfConfigJob{SnapshotID: binding.DesiredSnapshotID, Revision: binding.DesiredRevision}
					review := &selfConfigOriginReview{owner: binding.OwnerInstanceID, incarnation: binding.Incarnation, oldSnapshot: binding.DesiredSnapshotID, generation: binding.Generation, candidateSnapshot: job.SnapshotID, candidateRevision: job.Revision, oldOrigin: "https://old.example", candidateOrigin: "https://new.example"}
					if test.target != "" {
						review.candidateOrigin = test.target
					}
					if test.old != "" {
						review.oldOrigin = test.old
					}
					if test.unknownOld {
						review.oldOrigin = ""
					}
					if test.unreadableOld {
						review.oldOrigin = "old.example"
					}
					if test.target == "unset" {
						review.candidateOrigin = ""
					}
					// The node serves the managed origin, or else one of its listener.
					review.servedOrigin = cmp.Or(test.served, review.oldOrigin, "http://old.example:8080")
					review.nextOrigin = cmp.Or(test.next, review.candidateOrigin, "http://old.example:8080")
					if test.staleReview {
						review.generation++
					}
					s.originReview.Store(review)
					intent, err := NewSelfConfigReauthIntent(SelfConfigReauthTarget{Action: "apply", OwnerInstanceID: binding.OwnerInstanceID, Revision: job.Revision, SchemaVersion: runtimeconfig.SchemaVersion, ExpectedGeneration: binding.Generation})
					if err != nil {
						t.Fatal(err)
					}
					exact, err := intent.bindingFor("")
					if err != nil {
						t.Fatal(err)
					}
					now := time.Now().UTC().Truncate(time.Second)
					err = tx.Write(t.Context(), s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
						account, err := az.AccountByPrincipal(ctx, local.principal)
						if err != nil {
							return err
						}
						if test.wrongAccount {
							if err := az.CreateHumanPrincipal(ctx, "usr_other", now); err != nil {
								return err
							}
							account = authz.Account{ID: "acc_other", PrincipalID: "usr_other", Username: "other", DisplayName: "Other", CreatedAt: now}
							if err := az.CreateAccount(ctx, account); err != nil {
								return err
							}
						}
						epoch, err := az.CredentialEpoch(ctx)
						if err != nil {
							return err
						}
						if test.password {
							credentialEpoch := epoch
							if test.passwordStale {
								credentialEpoch--
							}
							// Only credential presence/epoch is under test; cryptographic
							// verification belongs to the existing reauth ceremony.
							if err := az.WritePasswordCredential(ctx, authz.PasswordCredential{AccountID: account.ID, Verifier: []byte("fixture-verifier"), KDF: authz.KDFParams{MemoryKiB: 65536, Time: 3, Parallelism: 1}, DEKVersion: 1, CredentialEpoch: credentialEpoch}, now); err != nil {
								return err
							}
						}
						if test.totp {
							credentialEpoch := epoch
							if test.totpStale {
								credentialEpoch--
							}
							if err := az.CreateTOTP(ctx, authz.NewTOTPCredential{ID: "tot_origin", AccountID: account.ID, Seed: []byte("fixture-sealed-seed"), DEKVersion: 1, CredentialEpoch: credentialEpoch, CreatedStep: 1, CreatedAt: now}); err != nil {
								return err
							}
							if !test.unconfirmed {
								ok, err := az.ConfirmTOTP(ctx, "tot_origin", 1, 1, now)
								if err != nil {
									return err
								}
								if !ok {
									return domain.ErrConflict
								}
							}
						}
						if err := az.OpenReauthWindow(ctx, authz.NewReauthWindow{ID: "raw_origin", SessionID: session, EnvironmentID: intent.environmentID, CeremonyID: "origin-ceremony", FactorClass: test.factor, SingleDecision: true, AuthenticatedAt: now.Add(-test.age), WindowExpiresAt: now.Add(time.Hour), HardExpiresAt: now.Add(time.Hour), CredentialEpoch: epoch, CreatedAt: now, BoundPurpose: string(exact.purpose), BoundOperation: string(exact.operation), BoundKeySet: exact.keySet}); err != nil {
							return err
						}
						if test.removed {
							return az.RemoveTOTPForAccount(ctx, account.ID)
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					consume := func() error {
						return tx.Write(t.Context(), s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
							caller, err := az.Authenticate(ctx, actor.bearer, now)
							if err != nil {
								return err
							}
							if _, err := s.requireOriginRecovery(ctx, az, caller, binding, job, intent, now); err != nil {
								return err
							}
							return s.Auth.ConsumeSelfConfigReauth(ctx, az, caller, intent, now)
						})
					}
					if err := consume(); !errors.Is(err, test.want) {
						t.Fatalf("origin decision = %v, want %v", err, test.want)
					}
					if test.want == nil {
						if err := consume(); !errors.Is(err, ErrReauthWindowSpent) {
							t.Fatalf("proof replay = %v", err)
						}
					}
				})
			}
		})
	}
}

func TestSelfConfigOriginReviewLoadsRetainedOriginWithoutActiveGraph(t *testing.T) {
	t.Parallel()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			cfg := store.Config{Engine: engine, Path: filepath.Join(t.TempDir(), "retained-origin.db")}
			if engine == store.EnginePostgres {
				cfg = selfConfigPostgres(t)
			}
			s, actor := selfConfigFixtureConfig(t, cfg, map[string]string{"HIKYO_UPDATE_CHANNEL": "off", "HIKYO_EXTERNAL_ORIGIN": "https://old.example"})
			binding, err := s.bindingForActor(t.Context(), actor, authz.OpSelfConfigApply)
			if err != nil {
				t.Fatal(err)
			}
			candidate, err := runtimeconfig.Prepare(map[string]string{"HIKYO_EXTERNAL_ORIGIN": "https://new.example"})
			if err != nil {
				t.Fatal(err)
			}
			if s.active.Load() != nil {
				t.Fatal("fixture already has active graph")
			}
			job := store.SelfConfigJob{SnapshotID: binding.DesiredSnapshotID, Revision: binding.DesiredRevision}
			if err := s.prepareOriginReview(t.Context(), binding, job, candidate); err != nil {
				t.Fatal(err)
			}
			review := s.originReview.Load()
			if review == nil || review.oldOrigin != "https://old.example" || review.candidateOrigin != "https://new.example" {
				t.Fatal("retained snapshot origin was not reviewed")
			}
		})
	}
}

// A replica that never installed the committed first origin must not let a
// repair drop it (#1786).
func TestSelfConfigOriginReviewRefusesRemovalFromALaggingReplica(t *testing.T) {
	t.Parallel()
	s, local := selfConfigFixtureConfig(t, store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "lagging.db")}, map[string]string{"HIKYO_EXTERNAL_ORIGIN": "https://committed.example"})
	actor, _ := selfConfigSession(t, s, local)
	binding, err := s.bindingForActor(t.Context(), actor, authz.OpSelfConfigApply)
	if err != nil {
		t.Fatal(err)
	}
	without, err := runtimeconfig.Prepare(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	s.installed.Store(&selfConfigActive{owner: binding.OwnerInstanceID, incarnation: binding.Incarnation, generation: binding.Generation - 1, snapshotID: "behind", bundle: without})
	job := store.SelfConfigJob{SnapshotID: binding.DesiredSnapshotID, Revision: binding.DesiredRevision}
	if err := s.prepareOriginReview(t.Context(), binding, job, without); err != nil {
		t.Fatal(err)
	}
	intent := ReauthIntent{}
	if _, err := s.requireOriginRecovery(t.Context(), nil, authz.Identity{}, binding, job, intent, time.Now()); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("lagging replica dropped the committed origin: %v", err)
	}
}

func TestSelfConfigOriginReviewCannotCrossDecisionBoundary(t *testing.T) {
	t.Parallel()
	binding := store.SelfConfigBinding{OwnerInstanceID: "owner", Incarnation: "incarnation", Generation: 2, DesiredSnapshotID: "old"}
	job := store.SelfConfigJob{SnapshotID: "candidate", Revision: 3}
	for _, change := range []struct {
		name   string
		mutate func(*selfConfigOriginReview)
	}{
		{"owner", func(r *selfConfigOriginReview) { r.owner = "another" }},
		{"incarnation", func(r *selfConfigOriginReview) { r.incarnation = "restored" }},
		{"old_snapshot", func(r *selfConfigOriginReview) { r.oldSnapshot = "another" }},
		{"generation", func(r *selfConfigOriginReview) { r.generation++ }},
		{"candidate_snapshot", func(r *selfConfigOriginReview) { r.candidateSnapshot = "another" }},
		{"candidate_revision", func(r *selfConfigOriginReview) { r.candidateRevision++ }},
	} {
		t.Run(change.name, func(t *testing.T) {
			s := &SelfConfig{}
			review := &selfConfigOriginReview{owner: "owner", incarnation: "incarnation", oldSnapshot: "old", generation: 2, candidateSnapshot: "candidate", candidateRevision: 3}
			change.mutate(review)
			s.originReview.Store(review)
			if _, err := s.requireOriginRecovery(t.Context(), nil, authz.Identity{}, binding, job, ReauthIntent{}, time.Now()); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("changed %s reused review: %v", change.name, err)
			}
		})
	}
}

// Passkeys work for one hostname. Whatever changes the one that this node really serves, or the
// committed one, needs more than a passkey. A change of only the port does not.
func TestSelfConfigOriginApplyRefusesRetiringPasskeyHostname(t *testing.T) {
	t.Parallel()
	listen := func(address string) string {
		t.Helper()
		nodes, err := runtimeconfig.EncodeNodeOverrides(map[string]map[string]string{"local": {"HIKYO_LISTEN": address, "HIKYO_OPERATIONAL_LISTEN": "127.0.0.1:8081", "HIKYO_ADMISSION_BUDGET_MIB": "272"}})
		if err != nil {
			t.Fatal(err)
		}
		return nodes
	}
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		for _, test := range []struct {
			name, committed, key, value string
			serving                     string // of a node that is not on the committed revision
			joining                     bool   // that node has no installed configuration
			want                        error
		}{
			{name: "managed_origin", committed: "https://old.example", key: "HIKYO_EXTERNAL_ORIGIN", value: "https://new.example", want: domain.ErrInvalid},
			// Without a managed origin the listener names the address.
			{name: "listener", key: config.ManagedNodeOverridesKey, value: listen("new.example:8080"), want: domain.ErrInvalid},
			{name: "listener_port", key: config.ManagedNodeOverridesKey, value: listen("127.0.0.1:9090")},
			// The parser takes a managed origin that repeats the default for no origin.
			{name: "listener_under_the_default", committed: "http://localhost:8080", key: config.ManagedNodeOverridesKey, value: listen("new.example:8080"), want: domain.ErrInvalid},
			// Another node may serve the committed origin already.
			{name: "back_after_a_partial_rollout", committed: "https://new.example", serving: "https://old.example", key: "HIKYO_EXTERNAL_ORIGIN", value: "https://old.example:9443", want: domain.ErrInvalid},
			{name: "on_after_a_partial_rollout", committed: "https://new.example", serving: "https://old.example", key: "HIKYO_ARGON2_TIME", value: "4", want: domain.ErrInvalid},
			{name: "retry_after_a_partial_rollout", committed: "https://new.example", serving: "https://old.example", want: domain.ErrInvalid},
			{name: "port_after_a_partial_rollout", committed: "https://old.example:8443", serving: "https://old.example", key: "HIKYO_EXTERNAL_ORIGIN", value: "https://old.example:9443"},
			{name: "joining_node_keeps_its_own", committed: "https://new.example", serving: "https://old.example", joining: true, key: "HIKYO_EXTERNAL_ORIGIN", value: "https://old.example", want: domain.ErrInvalid},
			{name: "joining_node_sets_the_first", serving: "https://old.example", joining: true, key: "HIKYO_EXTERNAL_ORIGIN", value: "https://old.example", want: domain.ErrInvalid},
			{name: "joining_node_without_a_managed_origin", serving: "http://localhost:9090", joining: true, key: "HIKYO_ARGON2_TIME", value: "4"},
		} {
			t.Run(string(engine)+"/"+test.name, func(t *testing.T) {
				t.Parallel()
				cfg := store.Config{Engine: engine, Path: filepath.Join(t.TempDir(), "origin-apply.db")}
				if engine == store.EnginePostgres {
					cfg = selfConfigPostgres(t)
				}
				seed := map[string]string{"HIKYO_UPDATE_CHANNEL": "off", "HIKYO_ARGON2_TIME": "3"}
				if test.committed != "" {
					seed["HIKYO_EXTERNAL_ORIGIN"] = test.committed
				}
				s, local := selfConfigFixtureConfig(t, cfg, seed)
				probe := &installerProbe{activateFailures: make(map[string]int)}
				s.Installer = probe
				t.Cleanup(func() {
					if err := s.CloseRuntime(); err != nil {
						t.Error(err)
					}
				})
				if err := s.LoadRuntime(t.Context()); err != nil {
					t.Fatal(err)
				}
				serving := s.installed.Load()
				if test.serving != "" {
					old, err := runtimeconfig.Prepare(map[string]string{"HIKYO_EXTERNAL_ORIGIN": test.serving})
					if err != nil {
						t.Fatal(err)
					}
					serving = &selfConfigActive{owner: serving.owner, incarnation: serving.incarnation, generation: serving.generation - 1, snapshotID: "behind", bundle: old}
					if test.joining {
						serving = nil
					}
					s.installed.Store(serving)
					s.active.Store(nil)
					probe.origin = test.serving
				}
				origin := probe.origin
				actor, session := selfConfigSession(t, s, local)
				status, err := s.Status(t.Context(), actor)
				if err != nil {
					t.Fatal(err)
				}
				scope := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
				values := &Values{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
				if test.key != "" { // Without one the committed revision is applied again.
					draft, err := values.Set(t.Context(), actor, scope, test.key, test.value, nil)
					if err != nil {
						t.Fatal(err)
					}
					revisions := &Revisions{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
					if _, err := revisions.PublishPlanned(t.Context(), actor, scope, PublishRequest{VersionIDs: []string{draft.VersionID}}); err != nil {
						t.Fatal(err)
					}
				}
				status, err = s.Status(t.Context(), actor)
				if err != nil {
					t.Fatal(err)
				}
				req := installerRequest(status, "origin-passkey")
				intent, err := NewSelfConfigReauthIntent(SelfConfigReauthTarget{Action: "apply", OwnerInstanceID: status.OwnerInstanceID, Revision: req.Revision, ExpectedGeneration: req.ExpectedGeneration, SchemaVersion: req.SchemaVersion})
				if err != nil {
					t.Fatal(err)
				}
				exact, err := intent.bindingFor("")
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now()
				err = tx.Write(t.Context(), s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
					epoch, err := az.CredentialEpoch(ctx)
					if err != nil {
						return err
					}
					return az.OpenReauthWindow(ctx, authz.NewReauthWindow{ID: "raw_origin_apply", SessionID: session, EnvironmentID: intent.environmentID, CeremonyID: "origin-apply-ceremony", FactorClass: "webauthn", SingleDecision: true, AuthenticatedAt: now.Add(-time.Second), WindowExpiresAt: now.Add(time.Minute), HardExpiresAt: now.Add(time.Minute), CredentialEpoch: epoch, CreatedAt: now, BoundPurpose: string(exact.purpose), BoundOperation: string(exact.operation), BoundKeySet: exact.keySet})
				})
				if err != nil {
					t.Fatal(err)
				}
				done := beginInstallerApply(t, s, actor, req)
				if err := s.ReconcileRuntime(t.Context()); err != nil {
					t.Fatal(err)
				}
				result := awaitInstallerApply(t, done)
				if !errors.Is(result.err, test.want) {
					t.Fatalf("Apply with a passkey = %v, want %v", result.err, test.want)
				}
				after, err := s.Status(t.Context(), actor)
				if err != nil {
					t.Fatal(err)
				}
				if test.want == nil {
					if after.Generation != status.Generation+1 {
						t.Fatal("the accepted change committed no generation")
					}
					if err := s.ReconcileRuntime(t.Context()); err != nil {
						t.Fatal(err)
					}
					if s.installed.Load() == serving || s.originReview.Load() != nil {
						t.Fatal("the node did not install the change, or kept the comparison with what it served before")
					}
					return
				}
				if after.Generation != status.Generation || s.installed.Load() != serving || probe.origin != origin {
					t.Fatal("refused origin change committed a generation, or replaced the served one")
				}
				if review := s.originReview.Load(); review.servedOrigin != origin {
					t.Fatalf("the change was compared with %q, but the node serves %q", review.servedOrigin, origin)
				}
			})
		}
	}
}
