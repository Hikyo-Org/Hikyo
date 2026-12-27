package isolation

import (
	"errors"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/admission"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Discarding drafts (#1798): the owner drops their own, all or none, and a
// draft that is someone else's, in another environment or nonexistent is the
// same not-found. Also the runtime emitter of value.discarded.
func runDiscardDraft(t *testing.T, db *store.DB) {
	t.Helper()
	ctx := t.Context()
	kr := probeKeyring(t, db)
	values := &service.Values{DB: db, Keyring: kr, Auth: authService(t, db)}
	projectScope := domain.Scope{Org: orgA, Project: prjA1}
	env, err := (&service.Environments{DB: db, Keyring: kr}).CreateConfirming(ctx, service.LocalPrincipal(alice), projectScope, "discard-env", nil, nil)
	if err != nil {
		t.Fatalf("create environment: %v", err)
	}
	scope := domain.Scope{Org: orgA, Project: prjA1, Env: domain.EnvID(env.ID)}
	stage := func(actor domain.PrincipalID, key string) string {
		if _, err := (&service.Keys{DB: db, Keyring: kr}).Create(ctx, service.LocalPrincipal(alice), projectScope, service.KeySpec{
			Name: key, Classification: string(schema.Config),
			Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}},
			Presence:    schema.DefaultPresenceRules(),
		}, nil); err != nil {
			t.Fatalf("create key %s: %v", key, err)
		}
		staged, err := values.Set(ctx, service.LocalPrincipal(actor), scope, key, "discard-canary", nil)
		if err != nil {
			t.Fatalf("stage %s: %v", key, err)
		}
		return staged.VersionID
	}
	mine := stage(alice, "DISCARD_MINE")
	// A save never blocks on validity; the answer says so (#1799).
	if _, err := (&service.Keys{DB: db, Keyring: kr}).Create(ctx, service.LocalPrincipal(alice), projectScope, service.KeySpec{
		Name: "DISCARD_PORT", Classification: string(schema.Secret),
		Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeInteger}},
		Presence:    schema.DefaultPresenceRules(),
	}, nil); err != nil {
		t.Fatalf("create integer key: %v", err)
	}
	invalid, err := values.Set(ctx, service.LocalPrincipal(alice), scope, "DISCARD_PORT", "discard-canary", nil)
	if err != nil {
		t.Fatalf("stage an invalid value: %v", err)
	}
	if v := invalid.Advisory; v == nil || v.Valid || v.Problem == "" || strings.Contains(v.Problem, "discard-canary") {
		t.Fatalf("advisory on an invalid draft = %+v", v)
	}
	theirs := stage(custodian, "DISCARD_THEIRS")

	for name, ids := range map[string][]string{
		"another owner's draft": {theirs},
		"nonexistent":           {"pcv_does_not_exist"},
		"mixed with own":        {mine, theirs},
	} {
		if _, err := values.Discard(ctx, service.LocalPrincipal(alice), scope, ids); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s: discard = %v, want not found", name, err)
		}
	}
	assertDiscardUniform(t, values, alice, scope, theirs)
	other := scope
	other.Env = envA1
	if _, err := values.Discard(ctx, service.LocalPrincipal(alice), other, []string{mine}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("another environment: discard = %v, want not found", err)
	}
	count := func(id string) int64 {
		return queryInt(t, db, "SELECT COUNT(*) FROM pending_changes WHERE id = '"+id+"'")
	}
	if count(mine) != 1 || count(theirs) != 1 {
		t.Fatal("a refused discard removed a draft")
	}

	if _, err := values.Discard(ctx, service.LocalPrincipal(alice), scope, []string{mine}); err != nil {
		t.Fatalf("discard own draft: %v", err)
	}
	if count(mine) != 0 || count(theirs) != 1 {
		t.Fatalf("after discard: mine=%d theirs=%d, want 0 and 1", count(mine), count(theirs))
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'value.discarded' AND payload LIKE '%"+mine+
		"%' AND payload NOT LIKE '%discard-canary%'"); n != 1 {
		t.Fatalf("value.discarded events = %d, want 1 without the value", n)
	}
	if _, err := values.Discard(ctx, service.LocalPrincipal(alice), scope, []string{mine}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("second discard = %v, want not found", err)
	}
	// Discard is default-expensive: it trips the uniform overload refusal.
	budgeted := &service.Values{DB: db, Keyring: kr, Budget: service.NewBudget()}
	for i := range service.BudgetDefaultRatePerMin {
		if _, err := budgeted.Discard(ctx, service.LocalPrincipal(alice), scope, []string{mine}); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("discard %d inside the allowance = %v", i+1, err)
		}
	}
	if _, err := budgeted.Discard(ctx, service.LocalPrincipal(alice), scope, []string{mine}); !errors.Is(err, admission.ErrOverloaded) {
		t.Fatalf("discard over the allowance = %v, want overloaded", err)
	}
}

// assertDiscardUniform sends the two refusals a caller could use to probe for
// drafts, another owner's and a never-existing id. Both must be the bare
// domain.ErrNotFound: the HTTP status and body are a function of the error
// alone, so one identical value is one identical response.
func assertDiscardUniform(t *testing.T, values *service.Values, caller domain.PrincipalID, scope domain.Scope, theirs string) {
	t.Helper()
	for name, id := range map[string]string{"another owner's draft": theirs, "nonexistent": "pcv_does_not_exist"} {
		//nolint:errorlint // the unwrapped sentinel is the property under test
		if _, err := values.Discard(t.Context(), service.LocalPrincipal(caller), scope, []string{id}); err != domain.ErrNotFound {
			t.Errorf("%s by %s: discard = %v, want the bare not found", name, caller, err)
		}
	}
}

func TestDiscardDraft(t *testing.T) {
	forEngines(t, runDiscardDraft)
}
