package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/operation"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/keyring"
	"github.com/Hikyo-Org/hikyo/internal/store/rowsec"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

func selfConfigFixture(t *testing.T) (*SelfConfig, Actor) {
	return selfConfigFixtureConfig(t, store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "self-config.db")}, map[string]string{"HIKYO_UPDATE_CHANNEL": "nightly"})
}

func selfConfigFixtureConfig(t testing.TB, cfg store.Config, seed map[string]string) (*SelfConfig, Actor) {
	t.Helper()
	db, err := openServiceFixture(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return selfConfigFixtureDB(t, db, seed)
}

func selfConfigFixtureDB(t testing.TB, db *store.DB, seed map[string]string) (*SelfConfig, Actor) {
	t.Helper()
	t.Cleanup(func() { _ = db.Close() })
	root := serviceFixtureRoot(t, db)
	defer crypto.Zero(root)
	kr, err := crypto.LoadKeyring(t.Context(), &keyring.Store{DB: db}, root)
	if err != nil {
		t.Fatal(err)
	}
	s := &SelfConfig{DB: db, Keyring: kr, NodeID: "local", Seed: func() (map[string]string, error) { return seed, nil }}
	s.Auth = &Auth{DB: db, Keyring: kr, SelfConfig: s}
	bootstrap, err := s.Auth.BootstrapAdmin(t.Context(), "operator", "Operator", "stdout")
	if err != nil {
		t.Fatal(err)
	}
	compatInstanceStepUp(t, db)
	return s, LocalPrincipal(bootstrap.PrincipalID)
}

// compatInstanceStepUp lifts DEC-24 enforcement, which BootstrapAdmin records,
// for fixtures whose sessions hold no step-up factor.
func compatInstanceStepUp(t testing.TB, db *store.DB) {
	t.Helper()
	if _, err := (&Auth{DB: db}).SetInstanceStepUp(t.Context(), false); err != nil {
		t.Fatal(err)
	}
}

// selfConfigPostgres names the PostgreSQL server only: the fixture makes and
// drops its own database, so a caller creates none.
func selfConfigPostgres(t testing.TB) store.Config {
	t.Helper()
	dsn := os.Getenv("HIKYO_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI requires HIKYO_TEST_POSTGRES_DSN")
		}
		t.Skip("HIKYO_TEST_POSTGRES_DSN not set")
	}
	return store.Config{Engine: store.EnginePostgres, DSN: dsn}
}

func selfConfigSession(t testing.TB, s *SelfConfig, local Actor) (Actor, string) {
	t.Helper()
	artifact, verifier, err := crypto.NewArtifact(crypto.ArtifactBrowserSession)
	if err != nil {
		t.Fatal(err)
	}
	sessionID, err := newID("ses")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	err = tx.Write(t.Context(), s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		generation, err := az.PrincipalGeneration(ctx, local.principal)
		if err != nil {
			return err
		}
		epoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		return az.MintSession(ctx, authz.NewSession{ID: sessionID, PrincipalID: local.principal, Verifier: verifier, Artifact: "browser", SessionGeneration: generation, CredentialEpoch: epoch, AuthMethod: "local-passkey", Factors: `["webauthn","mfa"]`, AuthenticatedAt: now, CreatedAt: now, IdleExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(24 * time.Hour), SourceIP: "127.0.0.1", UserAgent: "test"})
	})
	if err != nil {
		t.Fatal(err)
	}
	return Bearer(artifact), sessionID
}

func selfConfigReauthenticate(t *testing.T, s *SelfConfig, sessionID string, target SelfConfigReauthTarget) {
	t.Helper()
	intent, err := NewSelfConfigReauthIntent(target)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := intent.bindingFor("")
	if err != nil {
		t.Fatal(err)
	}
	id, err := newID("raw")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// The proof is a second old, so a small backward clock step cannot date it in the future.
	err = tx.Write(t.Context(), s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		return az.OpenReauthWindow(ctx, authz.NewReauthWindow{ID: id, SessionID: sessionID, EnvironmentID: intent.environmentID, CeremonyID: "test-ceremony", FactorClass: "totp", SingleDecision: true, AuthenticatedAt: now.Add(-time.Second), WindowExpiresAt: now.Add(time.Minute), HardExpiresAt: now.Add(time.Minute), CredentialEpoch: 1, CreatedAt: now, BoundPurpose: string(binding.purpose), BoundOperation: string(binding.operation), BoundKeySet: binding.keySet, BoundEnvironmentSet: binding.environmentSet})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func runSelfConfig(t *testing.T, s *SelfConfig) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func TestSelfConfigPublishNeedsExplicitReauthenticatedApply(t *testing.T) {
	t.Parallel()
	s, local := selfConfigFixture(t)
	testSelfConfigLifecycle(t, s, local)
}

func TestSelfConfigPostgresLifecycle(t *testing.T) {
	t.Parallel()
	s, local := selfConfigFixtureConfig(t, selfConfigPostgres(t), map[string]string{"HIKYO_UPDATE_CHANNEL": "nightly"})
	testSelfConfigLifecycle(t, s, local)
}

func testSelfConfigLifecycle(t *testing.T, s *SelfConfig, local Actor) {
	if err := s.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	actor, sessionID := selfConfigSession(t, s, local)
	status, err := s.Status(t.Context(), actor)
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
	values := &Values{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
	staged, err := values.Set(t.Context(), local, scope, "HIKYO_UPDATE_CHANNEL", "off", nil)
	if err != nil {
		t.Fatal(err)
	}
	revisions := &Revisions{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
	if _, err := revisions.PublishPlanned(t.Context(), local, scope, PublishRequest{VersionIDs: []string{staged.VersionID}}); err != nil {
		t.Fatal(err)
	}
	bundle, err := s.Capture(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if bundle.UpdateChannel() != "nightly" {
		t.Fatal("publishing silently activated configuration")
	}
	runSelfConfig(t, s)
	req := SelfConfigApplyRequest{Revision: 2, ExpectedGeneration: 1, SchemaVersion: runtimeconfig.SchemaVersion, IdempotencyKey: "test-apply"}
	// A lookup of a key that created nothing creates nothing (#2320).
	lookup := req
	lookup.LookupOnly = true
	for range 2 {
		if _, err := s.Apply(t.Context(), actor, lookup); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("lookup of an unknown key = %v, want not found", err)
		}
	}
	if _, err := s.Apply(t.Context(), actor, req); !errors.Is(err, ErrNoReauthWindow) {
		t.Fatalf("got %v, want exact reauthentication requirement", err)
	}
	// A lookup of the unfinished job answers for it and advances nothing.
	unfinished, err := s.Apply(t.Context(), actor, lookup)
	if err != nil || unfinished.Job == nil || unfinished.Job.State != "preparing" || unfinished.Generation != 1 {
		t.Fatalf("lookup of an unfinished apply = %+v, %v", unfinished.Job, err)
	}
	selfConfigReauthenticate(t, s, sessionID, SelfConfigReauthTarget{Action: "apply", OwnerInstanceID: status.OwnerInstanceID, Revision: 2, SchemaVersion: runtimeconfig.SchemaVersion, ExpectedGeneration: 1})
	if _, err := s.Apply(t.Context(), actor, req); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	bundle, err = s.Capture(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if bundle.UpdateChannel() != "off" {
		t.Fatal("explicit apply did not activate the published revision")
	}
	if _, err := s.Capture(operation.WithNetwork(t.Context())); err != nil {
		t.Fatalf("network consumer could not capture active bundle: %v", err)
	}
	if err := s.ReconcileRuntime(operation.WithNetwork(t.Context())); err == nil {
		t.Fatal("network handler minted runtime payload authority")
	}
	status, err = s.Apply(t.Context(), actor, req)
	if err != nil {
		t.Fatal(err)
	}
	if status.Generation != 2 || status.Job == nil || status.Job.State != "completed" {
		t.Fatalf("idempotent retry changed activation: %+v", status)
	}
	// The lookup answers for the finished job, under the same matching rules.
	found, err := s.Apply(t.Context(), actor, lookup)
	if err != nil || found.Job == nil || found.Job.ID != status.Job.ID || found.Job.State != "completed" {
		t.Fatalf("lookup of a finished apply = %+v, %v", found.Job, err)
	}
	lookup.Revision = 3
	if _, err := s.Apply(t.Context(), actor, lookup); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("lookup with another revision = %v, want conflict", err)
	}
}

func TestSelfConfigBootstrapLoadsItsPublishedConfiguration(t *testing.T) {
	t.Parallel()
	s, actor := selfConfigFixture(t)
	if err := s.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	bundle, err := s.Capture(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if bundle.UpdateChannel() != "nightly" {
		t.Fatal("runtime did not load bootstrapped project revision")
	}
	status, err := s.Status(t.Context(), actor)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Managed || status.State != "active" || status.Generation != 1 || len(status.Nodes) != 1 {
		t.Fatalf("unexpected status: %+v", status)
	}
	s.Seed = func() (map[string]string, error) { return nil, errors.New("stale process settings must not be read") }
	if err := s.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestSelfConfigSuspensionKeepsRecoveryInterfaceAvailable(t *testing.T) {
	t.Parallel()
	s, actor := selfConfigFixture(t)
	if err := s.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	err := tx.Write(t.Context(), s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		p, err := az.SelfConfigRuntimeAuthority(ctx, "")
		if err != nil {
			return err
		}
		return r.SelfConfig().FenceRestored(ctx, p, "restored-test-incarnation", time.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LoadRuntime(t.Context()); err != nil {
		t.Fatalf("suspension prevented admin/recovery boot: %v", err)
	}
	if _, err := s.Capture(t.Context()); !errors.Is(err, ErrSelfConfigUnavailable) {
		t.Fatalf("got %v, want suspended consumer refusal", err)
	}
	status, err := s.Status(t.Context(), actor)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "recovery_required" {
		t.Fatalf("got state %q", status.State)
	}
}

func publishSelfConfigChannel(t *testing.T, s *SelfConfig, local Actor, channel string) SelfConfigStatus {
	t.Helper()
	status, err := s.Status(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
	values := &Values{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
	draft, err := values.Set(t.Context(), local, scope, "HIKYO_UPDATE_CHANNEL", channel, nil)
	if err != nil {
		t.Fatal(err)
	}
	revisions := &Revisions{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
	if _, err := revisions.PublishPlanned(t.Context(), local, scope, PublishRequest{VersionIDs: []string{draft.VersionID}}); err != nil {
		t.Fatal(err)
	}
	return status
}

func TestSelfConfigHARefusesStaleTrafficAndConvergesAfterActorRevocation(t *testing.T) {
	t.Parallel()
	s, local := selfConfigFixtureConfig(t, selfConfigPostgres(t), map[string]string{"HIKYO_UPDATE_CHANNEL": "nightly"})
	second := &SelfConfig{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth, NodeID: "replica-b"}
	now := time.Now()
	for _, id := range []string{s.NodeID, second.NodeID} {
		if err := s.DB.Coordination().UpsertNode(t.Context(), store.HANode{NodeID: id, BinaryVersion: "self-config-test", SchemaVersion: 1, RootKeyFingerprint: "shared-test-root", StartedAt: now, HeartbeatAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := second.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	status := publishSelfConfigChannel(t, s, local, "off")
	actor, sessionID := selfConfigSession(t, s, local)
	selfConfigReauthenticate(t, s, sessionID, SelfConfigReauthTarget{Action: "apply", OwnerInstanceID: status.OwnerInstanceID, Revision: 2, SchemaVersion: runtimeconfig.SchemaVersion, ExpectedGeneration: 1})
	runSelfConfig(t, s)
	applyCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.Apply(applyCtx, actor, SelfConfigApplyRequest{Revision: 2, ExpectedGeneration: 1, SchemaVersion: runtimeconfig.SchemaVersion, IdempotencyKey: "HA-apply"})
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		current, err := s.Status(t.Context(), local)
		if err != nil {
			t.Fatal(err)
		}
		if current.Job != nil && current.Job.State == "preparing" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("apply did not publish its preparation job")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := second.ReconcileRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("all prepared replicas did not permit commit")
	}
	if _, err := second.Capture(operation.WithNetwork(t.Context())); !errors.Is(err, ErrSelfConfigUnavailable) {
		t.Fatalf("stale replica accepted affected traffic: %v", err)
	}
	grants := &Grants{DB: s.DB}
	if err := grants.Revoke(t.Context(), local, GrantSpec{Target: local.principal, Capability: domain.CapInstanceConfig}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := second.ReconcileRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, node := range []*SelfConfig{s, second} {
		bundle, err := node.Capture(operation.WithNetwork(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		if bundle.UpdateChannel() != "off" {
			t.Fatal("committed target stopped reconciling after actor revocation")
		}
	}
}

func TestSelfConfigInvalidMailPublishRetainsActiveConfiguration(t *testing.T) {
	t.Parallel()
	s, local := selfConfigFixture(t)
	if err := s.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	status, err := s.Status(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
	values := &Values{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
	draft, err := values.Set(t.Context(), local, scope, "HIKYO_MAIL_FROM", "hikyo@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	revisions := &Revisions{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
	if _, err := revisions.PublishPlanned(t.Context(), local, scope, PublishRequest{VersionIDs: []string{draft.VersionID}}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("invalid mail configuration published: %v", err)
	}
	status, err = s.Status(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	if status.Generation != 1 || status.Job != nil || status.State != "active" {
		t.Fatalf("invalid publication changed active status: %+v", status)
	}
	bundle, err := s.Capture(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if bundle.MailConfigured() || bundle.UpdateChannel() != "nightly" {
		t.Fatal("invalid candidate replaced the active bundle")
	}
}

func TestSelfConfigRestoreRequiresConfirmationBoundIntoReauthentication(t *testing.T) {
	t.Parallel()
	s, local := selfConfigFixture(t)
	err := tx.Write(t.Context(), s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		p, err := az.SelfConfigRuntimeAuthority(ctx, "")
		if err != nil {
			return err
		}
		return r.SelfConfig().FenceRestored(ctx, p, "previous-restored-incarnation", time.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	actor, sessionID := selfConfigSession(t, s, local)
	status, err := s.Status(t.Context(), actor)
	if err != nil {
		t.Fatal(err)
	}
	req := SelfConfigApplyRequest{Revision: 1, ExpectedGeneration: 1, SchemaVersion: runtimeconfig.SchemaVersion, IdempotencyKey: "recovery-apply"}
	if _, err := s.Apply(t.Context(), actor, req); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("unconfirmed recovery apply got %v", err)
	}
	req.ConfirmRestoredCredentials = true
	selfConfigReauthenticate(t, s, sessionID, SelfConfigReauthTarget{Action: "apply", OwnerInstanceID: status.OwnerInstanceID, Revision: 1, SchemaVersion: runtimeconfig.SchemaVersion, ExpectedGeneration: 1})
	runSelfConfig(t, s)
	if _, err := s.Apply(t.Context(), actor, req); !errors.Is(err, ErrReauthUnitMismatch) {
		t.Fatalf("unbound credential confirmation got %v", err)
	}
	if _, err := s.Capture(t.Context()); !errors.Is(err, ErrSelfConfigUnavailable) {
		t.Fatalf("unconfirmed credentials became active: %v", err)
	}
	selfConfigReauthenticate(t, s, sessionID, SelfConfigReauthTarget{Action: "apply", OwnerInstanceID: status.OwnerInstanceID, Revision: 1, SchemaVersion: runtimeconfig.SchemaVersion, ExpectedGeneration: 1, ConfirmRestoredCredentials: true})
	if _, err := s.Apply(t.Context(), actor, req); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Capture(t.Context()); err != nil {
		t.Fatal(err)
	}
	if status, err := s.Apply(t.Context(), actor, req); err != nil || status.Generation != 2 {
		t.Fatalf("recovery retry was not idempotent: generation=%d err=%v", status.Generation, err)
	}
}

func TestSelfConfigApplyRetryReturnsOriginalJobAfterCollection(t *testing.T) {
	t.Parallel()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			cfg := store.Config{Engine: engine, Path: filepath.Join(t.TempDir(), "retry.db")}
			if engine == store.EnginePostgres {
				cfg = selfConfigPostgres(t)
			}
			s, local := selfConfigFixtureConfig(t, cfg, map[string]string{"HIKYO_UPDATE_CHANNEL": "nightly"})
			if err := s.LoadRuntime(t.Context()); err != nil {
				t.Fatal(err)
			}
			actor, sessionID := selfConfigSession(t, s, local)
			status, err := s.Status(t.Context(), actor)
			if err != nil {
				t.Fatal(err)
			}
			scope := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
			runSelfConfig(t, s)
			firstRequest := SelfConfigApplyRequest{Revision: 1, ExpectedGeneration: 1, SchemaVersion: runtimeconfig.SchemaVersion, IdempotencyKey: "retry-original"}
			var firstJob string
			for revision := int64(1); revision <= 3; revision++ {
				if revision > 1 {
					values := &Values{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
					channel := "off"
					if revision == 3 {
						channel = "stable"
					}
					staged, err := values.Set(t.Context(), local, scope, "HIKYO_UPDATE_CHANNEL", channel, nil)
					if err != nil {
						t.Fatal(err)
					}
					revisions := &Revisions{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
					if _, err := revisions.PublishPlanned(t.Context(), local, scope, PublishRequest{VersionIDs: []string{staged.VersionID}}); err != nil {
						t.Fatal(err)
					}
				}
				req := firstRequest
				req.Revision, req.ExpectedGeneration = revision, revision
				if revision > 1 {
					req.IdempotencyKey = fmt.Sprintf("retry-newer-%d", revision)
				}
				selfConfigReauthenticate(t, s, sessionID, SelfConfigReauthTarget{Action: "apply", OwnerInstanceID: status.OwnerInstanceID, Revision: revision, SchemaVersion: runtimeconfig.SchemaVersion, ExpectedGeneration: revision})
				applied, err := s.Apply(t.Context(), actor, req)
				if err != nil {
					t.Fatal(err)
				}
				if applied.Job == nil {
					t.Fatal("missing apply job")
				}
				if revision == 1 {
					firstJob = applied.Job.ID
				}
				if err := s.ReconcileRuntime(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			// The first target is neither desired nor previous and may now be collected.
			err = tx.Write(t.Context(), s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
				_, proof, err := authorize(ctx, az, actor, authz.OpSelfConfigApply, scope, s.now())
				if err != nil {
					return err
				}
				job, err := r.SelfConfig().Job(ctx, proof, firstJob)
				if err != nil {
					return err
				}
				gcProof, err := authz.SystemAuthority(authz.SiteScheduler, az.Token())
				if err != nil {
					return err
				}
				collected, err := r.Retention().MarkCollected(rowsec.InOrg(ctx, scope.Org), gcProof, job.SnapshotID, "test", time.Now())
				if err != nil {
					return err
				}
				if !collected {
					return errors.New("released first target was unexpectedly retained")
				}
				_, err = r.Retention().DeleteCollectedEntries(rowsec.InOrg(ctx, scope.Org), gcProof, job.SnapshotID)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			retried, err := s.Apply(t.Context(), actor, firstRequest)
			if err != nil {
				t.Fatalf("retry after collection: %v", err)
			}
			if retried.Generation != 4 || retried.Job == nil || retried.Job.ID != firstJob || retried.Job.Revision != 1 || retried.Job.State != "completed" {
				t.Fatalf("retry lost original job or current binding: %+v", retried)
			}
			changedConfirmation := firstRequest
			changedConfirmation.ConfirmRestoredCredentials = true
			if _, err := s.Apply(t.Context(), actor, changedConfirmation); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("changed idempotent confirmation: %v", err)
			}
			changed := firstRequest
			changed.Revision = 2
			if _, err := s.Apply(t.Context(), actor, changed); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("changed idempotent request: %v", err)
			}
		})
	}
}

func TestSelfConfigExpiredApplyRetryDoesNotRestartPreparation(t *testing.T) {
	t.Parallel()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			cfg := store.Config{Engine: engine, Path: filepath.Join(t.TempDir(), "expired.db")}
			if engine == store.EnginePostgres {
				cfg = selfConfigPostgres(t)
			}
			s, local := selfConfigFixtureConfig(t, cfg, map[string]string{"HIKYO_UPDATE_CHANNEL": "nightly"})
			actor, _ := selfConfigSession(t, s, local)
			status, err := s.Status(t.Context(), actor)
			if err != nil {
				t.Fatal(err)
			}
			scope := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
			at, err := s.runtimeTimestamp(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			err = tx.Write(t.Context(), s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
				caller, proof, err := authorize(ctx, az, actor, authz.OpSelfConfigApply, scope, s.now())
				if err != nil {
					return err
				}
				snapshot, err := r.Snapshots().AtRevision(ctx, proof, 1)
				if err != nil {
					return err
				}
				_, err = r.SelfConfig().BeginJob(ctx, proof, store.SelfConfigJob{ID: "scj_expired", IdempotencyKey: "expired-request", PrincipalID: string(caller.Principal), SnapshotID: snapshot.ID, Revision: 1, SchemaVersion: runtimeconfig.SchemaVersion, ExpectedGeneration: 1, CreatedAt: at.Add(-store.SelfConfigPreparationTTL - time.Second), LocalNodeID: s.NodeID})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			// No worker prepares the candidate. A retry must return its expired job,
			// rather than start another 30-second preparation wait.
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			retried, err := s.Apply(ctx, actor, SelfConfigApplyRequest{Revision: 1, ExpectedGeneration: 1, SchemaVersion: runtimeconfig.SchemaVersion, IdempotencyKey: "expired-request"})
			if err != nil {
				t.Fatalf("expired retry started another preparation wait: %v", err)
			}
			if retried.Generation != 1 || retried.Job == nil || retried.Job.ID != "scj_expired" {
				t.Fatalf("expired retry changed target: %+v", retried)
			}
		})
	}
}

// A self-config publish that the runtime parser refuses must say WHICH key it
// refused, in the caller-safe detail the matrix quotes verbatim. A bare
// ErrInvalid renders as "error 400" with nothing to fix (the report that
// motivated this: CIDRs typed into HIKYO_MCP_ALLOWED_ORIGINS).
func TestSelfConfigInvalidOwnerValuePublishNamesTheKey(t *testing.T) {
	t.Parallel()
	s, local := selfConfigFixture(t)
	if err := s.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	status, err := s.Status(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
	values := &Values{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
	revisions := &Revisions{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
	enabled, err := values.Set(t.Context(), local, scope, "HIKYO_MCP_ENABLED", "true", nil)
	if err != nil {
		t.Fatal(err)
	}
	origins, err := values.Set(t.Context(), local, scope, "HIKYO_MCP_ALLOWED_ORIGINS", "192.168.0.0/24,95.99.20.1", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = revisions.PublishPlanned(t.Context(), local, scope, PublishRequest{VersionIDs: []string{enabled.VersionID, origins.VersionID}})
	if !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("CIDR origins published: %v", err)
	}
	carrier, ok := err.(interface{ SafeDetail() string })
	if !ok {
		t.Fatalf("refusal carries no caller-safe detail: %v", err)
	}
	if detail := carrier.SafeDetail(); !strings.Contains(detail, "HIKYO_MCP_ALLOWED_ORIGINS") || !strings.Contains(detail, "192.168.0.0/24") {
		t.Fatalf("detail does not name the key and the offending value: %q", detail)
	}

	// The corrected value publishes: the fixture's loopback origin admits MCP.
	origins, err = values.Set(t.Context(), local, scope, "HIKYO_MCP_ALLOWED_ORIGINS", "https://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := revisions.PublishPlanned(t.Context(), local, scope, PublishRequest{VersionIDs: []string{enabled.VersionID, origins.VersionID}}); err != nil {
		t.Fatalf("valid origins refused: %v", err)
	}
}

// A secret owner key never echoes its value: the refusal names the key only.
func TestSelfConfigInvalidSecretOwnerValuePublishNamesKeyOnly(t *testing.T) {
	t.Parallel()
	s, local := selfConfigFixture(t)
	if err := s.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	status, err := s.Status(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
	values := &Values{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
	revisions := &Revisions{DB: s.DB, Keyring: s.Keyring, Auth: s.Auth}
	const secret = "http://user:hunter2@proxy.internal"
	proxy, err := values.Set(t.Context(), local, scope, "HIKYO_DIRECTORY_PROXY", secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = revisions.PublishPlanned(t.Context(), local, scope, PublishRequest{VersionIDs: []string{proxy.VersionID}})
	if !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("plaintext directory proxy published: %v", err)
	}
	carrier, ok := err.(interface{ SafeDetail() string })
	if !ok {
		t.Fatalf("refusal carries no caller-safe detail: %v", err)
	}
	detail := carrier.SafeDetail()
	if !strings.Contains(detail, "HIKYO_DIRECTORY_PROXY") {
		t.Fatalf("detail does not name the key: %q", detail)
	}
	if strings.Contains(detail, "hunter2") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("secret value echoed: %q / %v", detail, err)
	}
}

// Capture must keep the cause of a failed metadata read, while still
// matching the closed wire policy (and not being mistaken for a fence).
func TestSelfConfigCaptureKeepsTheCauseOfAFailedMetadataRead(t *testing.T) {
	t.Parallel()
	s, _ := selfConfigFixture(t)
	if err := s.LoadRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := s.Capture(t.Context())
	if !errors.Is(err, ErrSelfConfigUnavailable) {
		t.Fatalf("got %v, want ErrSelfConfigUnavailable", err)
	}
	if errors.Is(err, ErrSelfConfigFenced) {
		t.Fatalf("a failed read is a fault, not a fence: %v", err)
	}
	if err.Error() == ErrSelfConfigUnavailable.Error() {
		t.Fatalf("the cause of the failed read was discarded: %v", err)
	}
}

// TestSelfConfigFenced covers what HTTP cannot stage: work that hides the
// refusal, work that opens no transaction, and a runtime replaced while
// the request runs. The refusals themselves are Capture's; the HTTP suite
// drives each of them.
func TestSelfConfigFenced(t *testing.T) {
	t.Parallel()
	for engine, cfg := range map[string]func(*testing.T) store.Config{
		"sqlite": func(t *testing.T) store.Config {
			return store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "fenced.db")}
		},
		"postgres": func(t *testing.T) store.Config { return selfConfigPostgres(t) },
	} {
		t.Run(engine, func(t *testing.T) {
			t.Parallel()
			s, _ := selfConfigFixtureConfig(t, cfg(t), map[string]string{"HIKYO_UPDATE_CHANNEL": "nightly"})
			if err := s.LoadRuntime(t.Context()); err != nil {
				t.Fatal(err)
			}
			reached := false
			read := func(ctx context.Context) error {
				return tx.Read(ctx, s.DB, func(context.Context, store.ReadRepos, *authz.TxAuthorizer) error { reached = true; return nil })
			}
			write := func(ctx context.Context) error {
				return tx.Write(ctx, s.DB, func(context.Context, store.Repos, *authz.TxAuthorizer) error { reached = true; return nil })
			}
			failure := errors.New("work failed")
			for name, work := range map[string]func(context.Context) error{"read": read, "write": write, "none": func(context.Context) error { return nil }} {
				if err := s.Fenced(t.Context(), work); err != nil {
					t.Errorf("%s on the current runtime: %v", name, err)
				}
				err := s.Fenced(t.Context(), func(ctx context.Context) error { return errors.Join(work(ctx), failure) })
				if !errors.Is(err, failure) || errors.Is(err, ErrSelfConfigUnavailable) {
					t.Errorf("%s lost the error of its work: %v", name, err)
				}
			}

			// A generation installed while the request runs: the request belongs
			// to the replaced runtime, although Capture now passes.
			serving := s.active.Load()
			replaced := *serving
			replaced.generation--
			s.active.Store(&replaced)
			reached = false
			err := s.Fenced(t.Context(), func(ctx context.Context) error {
				s.active.Store(serving)
				if _, err := s.Capture(ctx); err != nil {
					t.Errorf("capture after installation: %v", err)
				}
				return read(ctx)
			})
			if !errors.Is(err, ErrSelfConfigFenced) || reached {
				t.Errorf("request of a replaced runtime: got %v, reached domain work: %t", err, reached)
			}

			err = tx.Write(t.Context(), s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
				p, err := az.SelfConfigRuntimeAuthority(ctx, "")
				if err != nil {
					return err
				}
				return r.SelfConfig().FenceRestored(ctx, p, "replaced", time.Now())
			})
			if err != nil {
				t.Fatal(err)
			}
			for name, work := range map[string]func(context.Context) error{
				"read":                      read,
				"write":                     write,
				"swallowed":                 func(ctx context.Context) error { _ = read(ctx); _ = write(ctx); return nil },
				"mapped":                    func(ctx context.Context) error { _ = read(ctx); return domain.ErrUnauthenticated },
				"none":                      func(context.Context) error { return nil },
				"no transaction, own error": func(context.Context) error { return domain.ErrInvalid },
			} {
				reached = false
				if err := s.Fenced(t.Context(), work); !errors.Is(err, ErrSelfConfigFenced) {
					t.Errorf("%s on a fenced runtime: got %v, want the fence", name, err)
				}
				if reached {
					t.Errorf("%s reached domain work on a fenced runtime", name)
				}
			}

			if err := s.DB.Close(); err != nil {
				t.Fatal(err)
			}
			if err := s.Fenced(t.Context(), read); !errors.Is(err, ErrSelfConfigUnavailable) || errors.Is(err, ErrSelfConfigFenced) {
				t.Errorf("failed read: got %v, want unavailable, not fenced", err)
			}
		})
	}
}

// An abandoned preparation blocks the next apply until it expires (#1786):
// someone who may apply can end it early, and only while it is preparing.
func TestSelfConfigCancelPreparingApply(t *testing.T) {
	t.Parallel()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			cfg := store.Config{Engine: engine, Path: filepath.Join(t.TempDir(), "cancel.db")}
			if engine == store.EnginePostgres {
				cfg = selfConfigPostgres(t)
			}
			s, local := selfConfigFixtureConfig(t, cfg, map[string]string{"HIKYO_UPDATE_CHANNEL": "nightly"})
			if err := s.LoadRuntime(t.Context()); err != nil {
				t.Fatal(err)
			}
			actor, sessionID := selfConfigSession(t, s, local)
			status, err := s.Status(t.Context(), actor)
			if err != nil {
				t.Fatal(err)
			}
			scope := domain.Scope{Org: domain.OrgID(status.Binding.OrgID), Project: domain.ProjectID(status.Binding.ProjectID), Env: domain.EnvID(status.Binding.EnvironmentID)}
			begin := func(id string) error {
				at, err := s.runtimeTimestamp(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				return tx.Write(t.Context(), s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
					caller, proof, err := authorize(ctx, az, actor, authz.OpSelfConfigApply, scope, s.now())
					if err != nil {
						return err
					}
					snapshot, err := r.Snapshots().AtRevision(ctx, proof, 1)
					if err != nil {
						return err
					}
					_, err = r.SelfConfig().BeginJob(ctx, proof, store.SelfConfigJob{ID: id, IdempotencyKey: id, PrincipalID: string(caller.Principal), SnapshotID: snapshot.ID, Revision: 1, SchemaVersion: runtimeconfig.SchemaVersion, ExpectedGeneration: 1, CreatedAt: at, LocalNodeID: s.NodeID})
					return err
				})
			}
			if err := begin("scj_abandoned"); err != nil {
				t.Fatal(err)
			}
			var reason interface{ SafeDetail() string }
			if err := begin("scj_blocked"); !errors.Is(err, domain.ErrConflict) || !errors.As(err, &reason) || !strings.Contains(reason.SafeDetail(), "an apply is being prepared") {
				t.Fatalf("second apply = %v", err)
			}
			if _, err := s.Cancel(t.Context(), Bearer("not-a-session"), "scj_abandoned"); !errors.Is(err, domain.ErrUnauthenticated) {
				t.Fatalf("cancel without a session = %v", err)
			}
			for range 2 { // repeating a cancel changes nothing
				cancelled, err := s.Cancel(t.Context(), actor, "scj_abandoned")
				if err != nil {
					t.Fatal(err)
				}
				if cancelled.Generation != 1 || cancelled.Job == nil || cancelled.Job.State != "failed" || cancelled.Job.Error != "cancelled" {
					t.Fatalf("cancelled = %+v job %+v", cancelled, cancelled.Job)
				}
			}
			err = tx.Write(t.Context(), s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
				_, proof, err := authorize(ctx, az, actor, authz.OpSelfConfigApply, scope, s.now())
				if err != nil {
					return err
				}
				_, err = r.SelfConfig().CommitJob(ctx, proof, "scj_abandoned")
				return err
			})
			if !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("commit after cancel = %v", err)
			}
			if err := begin("scj_next"); err != nil {
				t.Fatalf("apply after cancel = %v", err)
			}

			// A signed-in account without apply authority cancels nothing.
			now := time.Now()
			if err := tx.Write(t.Context(), s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
				if err := az.CreateHumanPrincipal(ctx, "usr_other", now); err != nil {
					return err
				}
				// Enough to read the status, not to apply: no publish.
				if err := az.CreateGrant(ctx, "grant_other", "usr_other", domain.Grant{Capability: domain.CapInstanceConfig}, now); err != nil {
					return err
				}
				return az.CreateGrant(ctx, "grant_other_read", "usr_other", domain.Grant{Capability: domain.CapRead, Scope: domain.Scope{Org: scope.Org}}, now)
			}); err != nil {
				t.Fatal(err)
			}
			other, _ := selfConfigSession(t, s, Actor{principal: "usr_other"})
			if _, err := s.Status(t.Context(), other); err != nil {
				t.Fatalf("status with instance-config = %v", err)
			}
			if _, err := s.Cancel(t.Context(), other, "scj_next"); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("cancel without apply authority = %v", err)
			}
			if _, err := s.Cancel(t.Context(), actor, "scj_next"); err != nil {
				t.Fatal(err)
			}

			// A restore also aborts committed jobs, so cancel does not pass for one.
			if err := begin("scj_restored"); err != nil {
				t.Fatal(err)
			}
			at, err := s.runtimeTimestamp(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Write(t.Context(), s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
				_, proof, err := authorize(ctx, az, actor, authz.OpSelfConfigApply, scope, s.now())
				if err != nil {
					return err
				}
				return r.SelfConfig().FinishJob(ctx, proof, "scj_restored", "aborted", "restored", at)
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Cancel(t.Context(), actor, "scj_restored"); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("cancel of a restored job = %v", err)
			}

			// A committed apply is never stopped.
			selfConfigReauthenticate(t, s, sessionID, SelfConfigReauthTarget{Action: "apply", OwnerInstanceID: status.OwnerInstanceID, Revision: 1, SchemaVersion: runtimeconfig.SchemaVersion, ExpectedGeneration: 1})
			runSelfConfig(t, s)
			committed, err := s.Apply(t.Context(), actor, SelfConfigApplyRequest{Revision: 1, ExpectedGeneration: 1, SchemaVersion: runtimeconfig.SchemaVersion, IdempotencyKey: "committed"})
			if err != nil || committed.Generation != 2 || committed.Job == nil {
				t.Fatalf("apply = %+v %v", committed, err)
			}
			if _, err := s.Cancel(t.Context(), actor, committed.Job.ID); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("cancel of a committed apply = %v", err)
			}
			after, err := s.Status(t.Context(), actor)
			if err != nil || after.Generation != 2 || after.Job == nil || after.Job.ID != committed.Job.ID || after.Job.State == "failed" {
				t.Fatalf("committed apply changed: %+v %v", after, err)
			}
		})
	}
}
