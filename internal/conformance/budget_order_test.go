package conformance

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

func init() {
	corpus = append(corpus,
		scenario{"budget_follows_authorization", scenarioBudgetFollowsAuthorization},
		scenario{"budget_follows_authorization_http", scenarioBudgetFollowsAuthorizationHTTP},
		scenario{"budget_export_slots_held_for_the_stream", scenarioBudgetExportSlotsHeld},
		scenario{"budget_slots_released_on_failure", scenarioBudgetSlotsReleased},
	)
}

// countedBudget counts every time the budget is consulted: each charge reads
// the clock once.
func countedBudget() (*service.Budget, *atomic.Int64) {
	var consulted atomic.Int64
	return service.NewBudgetWithClock(func() time.Time {
		consulted.Add(1)
		return time.Now()
	}), &consulted
}

// A caller with no rights in the addressed org is refused before the budget is
// consulted, so it holds none of that org's or the instance's slots. Each
// operation also runs as an admitted member, which must reach the budget.
func scenarioBudgetFollowsAuthorization(t *testing.T, db *store.DB) {
	who, scope, values, envs, keys := valueFixture(t, db, "budgetorder")
	owner := service.LocalPrincipal(who)
	envScope := mustEnv(t, envs, owner, scope, "dev")
	if _, err := keys.Create(t.Context(), owner, scope, keySpec("BUDGET_ORDER", string(schema.Config), decl(schema.Rule{Type: schema.TypeString})), nil); err != nil {
		t.Fatal(err)
	}
	staged, err := values.Set(t.Context(), owner, envScope, "BUDGET_ORDER", "one", nil)
	if err != nil {
		t.Fatal(err)
	}
	orgScope := domain.Scope{Org: scope.Org}
	member := service.LocalPrincipal(newPrincipal(t, db, "usr_budgetordermember", []grantSpec{
		{"read", orgScope}, {"publish", orgScope}, {"audit-read", orgScope}, {"manage-adapters", orgScope},
		{"audit-read", domain.Scope{}},
	}))
	outsiderID, _ := tenantFixture(t, db, "budgetorderother")
	outsider := service.LocalPrincipal(outsiderID)

	budget, consulted := countedBudget()
	keyring := sharedKeyring(t, db)
	audits := &service.Audits{DB: db, Budget: budget}
	revisions := &service.Revisions{DB: db, Keyring: keyring, Budget: budget}
	adapters := &service.Adapters{DB: db, Keyring: keyring, Budget: budget}
	definitions := &service.Definitions{DB: db, Keyring: keyring, Budget: budget}

	for name, call := range map[string]func(context.Context, service.Actor) error{
		"audit export, org": func(ctx context.Context, actor service.Actor) error {
			_, err := audits.ExportActor(ctx, actor, orgScope, store.AuditFilter{}, 10, io.Discard)
			return err
		},
		"audit export, project": func(ctx context.Context, actor service.Actor) error {
			_, err := audits.ExportActor(ctx, actor, scope, store.AuditFilter{}, 10, io.Discard)
			return err
		},
		"audit export, instance": func(ctx context.Context, actor service.Actor) error {
			return audits.InstanceExportActor(ctx, actor, store.AuditFilter{}, 10, io.Discard)
		},
		"value export": func(ctx context.Context, actor service.Actor) error {
			_, _, err := revisions.ExportWithParameters(ctx, actor, envScope, 0, false, nil)
			return err
		},
		"revision diff": func(ctx context.Context, actor service.Actor) error {
			_, err := revisions.Diff(ctx, actor, envScope, 1, 2, "")
			return err
		},
		"publish": func(ctx context.Context, actor service.Actor) error {
			_, err := revisions.PublishPlanned(ctx, actor, envScope, service.PublishRequest{VersionIDs: []string{staged.VersionID}})
			return err
		},
		"adapter sync": func(ctx context.Context, actor service.Actor) error {
			_, err := adapters.SyncTarget(ctx, actor, scope, "tgt_absent")
			return err
		},
		"adapter resume": func(ctx context.Context, actor service.Actor) error {
			_, err := adapters.ResumeTarget(ctx, actor, scope, "tgt_absent")
			return err
		},
		"default budget, definitions export": func(ctx context.Context, actor service.Actor) error {
			_, err := definitions.Export(ctx, actor, scope, true)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			consulted.Store(0)
			err := call(t.Context(), outsider)
			if !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrUnauthorized) {
				t.Fatalf("outsider call = %v, want the authorization refusal", err)
			}
			if n := consulted.Load(); n != 0 {
				t.Fatalf("budget consulted %d times for a refused caller, want 0", n)
			}
			err = call(t.Context(), member)
			if consulted.Load() == 0 {
				t.Fatalf("member call = %v without reaching the budget", err)
			}
		})
	}
}

// The same order over the real route, with the request budget wired as the
// server wires it. The request bucket has its own Budget so that only the
// operation's charges are counted.
func scenarioBudgetFollowsAuthorizationHTTP(t *testing.T, db *store.DB) {
	_, scope := tenantFixture(t, db, "budgetorderhttp")
	outsider, _ := tenantFixture(t, db, "budgetorderhttpother")
	bearer := cliSession(t, db, "ses_budgetorderhttp", outsider)
	member := newPrincipal(t, db, "usr_budgetorderhttpmember", []grantSpec{{"audit-read", domain.Scope{Org: scope.Org}}})
	memberBearer := cliSession(t, db, "ses_budgetorderhttpmember", member)

	budget, consulted := countedBudget()
	auth := &service.Auth{DB: db, Keyring: sharedKeyring(t, db)}
	srv := httptest.NewServer(server.New(&server.API{Auth: auth, Audits: &service.Audits{DB: db, Budget: budget}, RequestBudget: service.NewBudget()}, nil))
	defer srv.Close()

	get := func(bearer string) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/v1/orgs/"+string(scope.Org)+"/audit/export", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		response, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := response.Body.Close(); err != nil {
				t.Error(err)
			}
		}()
		if _, err := io.Copy(io.Discard, response.Body); err != nil {
			t.Fatal(err)
		}
		return response.StatusCode
	}
	if status := get(bearer); status != http.StatusNotFound {
		t.Fatalf("outsider export status = %d, want 404", status)
	}
	if n := consulted.Load(); n != 0 {
		t.Fatalf("budget consulted %d times for a refused caller, want 0", n)
	}
	if status := get(memberBearer); status != http.StatusOK || consulted.Load() == 0 {
		t.Fatalf("member export status = %d, budget consulted %d times", status, consulted.Load())
	}
}

// A call that fails after it took its slot gives the slot back: one more call
// than the org bound still gets the operation's own error.
func scenarioBudgetSlotsReleased(t *testing.T, db *store.DB) {
	who, scope, values, envs, keys := valueFixture(t, db, "budgetrelease")
	owner := service.LocalPrincipal(who)
	envScope := mustEnv(t, envs, owner, scope, "dev")
	if _, err := keys.Create(t.Context(), owner, scope, keySpec("BUDGET_RELEASE", string(schema.Config), decl(schema.Rule{Type: schema.TypeString})), nil); err != nil {
		t.Fatal(err)
	}
	staged, err := values.Set(t.Context(), owner, envScope, "BUDGET_RELEASE", "one", nil)
	if err != nil {
		t.Fatal(err)
	}
	budget, consulted := countedBudget()
	revisions := &service.Revisions{DB: db, Keyring: sharedKeyring(t, db), Budget: budget}
	for name, op := range map[string]struct {
		bound int
		call  func() error
	}{
		"value export": {service.BudgetExportOrgConcurrency, func() error {
			_, _, err := revisions.ExportWithParameters(t.Context(), owner, envScope, 99, false, nil)
			return err
		}},
		"publish": {service.BudgetPublishOrgConcurrency, func() error {
			_, err := revisions.PublishPlanned(t.Context(), owner, envScope, service.PublishRequest{VersionIDs: []string{staged.VersionID, "pcv_absent"}})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			consulted.Store(0)
			for range op.bound + 1 {
				if err := op.call(); err == nil || errors.Is(err, admission.ErrOverloaded) {
					t.Fatalf("call = %v, want the operation's own failure", err)
				}
			}
			if consulted.Load() == 0 {
				t.Fatal("the calls failed without reaching the budget")
			}
		})
	}
}

// heldWriter keeps an export inside its first write until release is closed.
type heldWriter struct {
	once             sync.Once
	entered, release chan struct{}
}

func (w *heldWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}

// A running audit export holds its org and instance slots until its stream
// ends, and org and instance exports share the instance bound.
func scenarioBudgetExportSlotsHeld(t *testing.T, db *store.DB) {
	_, scope := tenantFixture(t, db, "budgetheld")
	orgScope := domain.Scope{Org: scope.Org}
	grants := []grantSpec{{"audit-read", orgScope}, {"audit-read", domain.Scope{}}}
	first := service.LocalPrincipal(newPrincipal(t, db, "usr_budgetheldfirst", grants))
	second := service.LocalPrincipal(newPrincipal(t, db, "usr_budgetheldsecond", grants))
	audits := &service.Audits{DB: db, Budget: service.NewBudget()}

	orgExport := func(actor service.Actor, w io.Writer) error {
		_, err := audits.ExportActor(t.Context(), actor, orgScope, store.AuditFilter{}, 100, w)
		return err
	}
	instanceExport := func(actor service.Actor, w io.Writer) error {
		return audits.InstanceExportActor(t.Context(), actor, store.AuditFilter{}, 100, w)
	}

	release := make(chan struct{})
	var running []chan error
	var once sync.Once
	finish := func() {
		once.Do(func() {
			close(release)
			for _, done := range running {
				if err := <-done; err != nil {
					t.Errorf("held export: %v", err)
				}
			}
		})
	}
	defer finish()
	hold := func(actor service.Actor, export func(service.Actor, io.Writer) error) {
		t.Helper()
		w := &heldWriter{entered: make(chan struct{}), release: release}
		done := make(chan error, 1)
		go func() { done <- export(actor, w) }()
		select {
		case <-w.entered:
			running = append(running, done)
		case err := <-done:
			t.Fatalf("export ended without writing: %v", err)
		}
	}

	for range service.BudgetExportOrgConcurrency {
		hold(first, orgExport)
	}
	if err := orgExport(second, io.Discard); !errors.Is(err, admission.ErrOverloaded) {
		t.Fatalf("org export with every org slot held = %v, want ErrOverloaded", err)
	}
	// Three more for the first principal reach its rate of five a minute, so
	// the last slot goes to the second.
	for range 3 {
		hold(first, instanceExport)
	}
	hold(second, instanceExport)
	if err := instanceExport(second, io.Discard); !errors.Is(err, admission.ErrOverloaded) {
		t.Fatalf("instance export with every instance slot held = %v, want ErrOverloaded", err)
	}
	finish()
	// The first principal has had its five exports for this minute.
	for name, export := range map[string]func(service.Actor, io.Writer) error{"org": orgExport, "instance": instanceExport} {
		if err := export(first, io.Discard); !errors.Is(err, admission.ErrOverloaded) {
			t.Fatalf("sixth export in a minute, %s = %v, want ErrOverloaded", name, err)
		}
	}
	if err := orgExport(second, io.Discard); err != nil {
		t.Fatalf("org export after the streams ended: %v", err)
	}
}

// cliSession mints a live two-factor CLI session for principal, which reading
// an audit trail requires, and returns its bearer.
func cliSession(t *testing.T, db *store.DB, id string, principal domain.PrincipalID) string {
	t.Helper()
	artifact, verifier, err := crypto.NewArtifact(crypto.ArtifactCLISession)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		generation, err := az.PrincipalGeneration(ctx, principal)
		if err != nil {
			return err
		}
		epoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		return az.MintSession(ctx, authz.NewSession{ID: id, PrincipalID: principal, Verifier: verifier, Artifact: "cli", SessionGeneration: generation, CredentialEpoch: epoch, AuthMethod: "local-password", Factors: `["password", "totp"]`, AuthenticatedAt: now, CreatedAt: now, IdleExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(24 * time.Hour)})
	}); err != nil {
		t.Fatal(err)
	}
	return artifact
}
