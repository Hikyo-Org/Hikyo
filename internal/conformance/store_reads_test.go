package conformance

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

func grantProjectCaps(t *testing.T, db *store.DB, who domain.PrincipalID, scope domain.Scope, caps ...string) {
	t.Helper()
	for _, capability := range caps {
		seed(t, db, []string{fmt.Sprintf(
			`INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at)
			 VALUES ('grt_%s_%s', '%s', '%s', '%s', NULL, NULL, '2026-01-01T00:00:00Z')`,
			who, capability, who, capability, scope.Org)})
	}
}

// scenarioCoveringPolicy pins policy precedence over every combination of
// exact-environment and project-wide (”) policy: access takes the exact row
// even when disabled, approvals consider enabled rows only.
func scenarioCoveringPolicy(t *testing.T, db *store.DB) {
	envs := &service.Environments{DB: db, Keyring: sharedKeyring(t, db)}
	who, scope := tenantFixture(t, db, "covering")
	grantProjectCaps(t, db, who, scope, "project-settings", "manage-members")
	env, err := envs.CreateConfirming(t.Context(), service.LocalPrincipal(who), scope, "dev", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	envScope := scope
	envScope.Env = domain.EnvID(env.ID)
	identity := authz.Identity{Principal: who}
	rollback := errors.New("rollback")
	states := []string{"absent", "enabled", "disabled"}

	for _, exact := range states {
		for _, wide := range states {
			t.Run("exact_"+exact+"/wide_"+wide, func(t *testing.T) {
				var gotAccess, gotApproval string
				err := tx.Write(t.Context(), db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
					accessWrite, err := az.Authorize(ctx, identity, authz.OpAccessPolicyWrite, scope)
					if err != nil {
						return err
					}
					approvalWrite, err := az.Authorize(ctx, identity, authz.OpApprovalPolicyWrite, scope)
					if err != nil {
						return err
					}
					for _, p := range []struct{ id, env, state string }{{"exact", env.ID, exact}, {"wide", "", wide}} {
						if p.state == "absent" {
							continue
						}
						at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
						if err := r.Access().InsertPolicy(ctx, accessWrite, store.NewAccessPolicy{
							ID: p.id, EnvironmentID: p.env, Capabilities: []string{"read"}, MaxDurationSeconds: 3600,
							MinApprovals: 1, RequestTTLSeconds: 3600, Enabled: p.state == "enabled", CreatedBy: string(who), CreatedAt: at,
						}); err != nil {
							return err
						}
						if err := r.Approvals().InsertPolicy(ctx, approvalWrite, store.NewApprovalPolicy{
							ID: p.id, EnvironmentID: p.env, MinApprovals: 1, RequestTTLSeconds: 3600,
							Enabled: p.state == "enabled", CreatedBy: string(who), CreatedAt: at,
						}); err != nil {
							return err
						}
					}
					request, err := az.Authorize(ctx, identity, authz.OpAccessRequestCreate, envScope)
					if err != nil {
						return err
					}
					access, _, err := r.Access().CoveringPolicy(ctx, request, env.ID)
					if err != nil {
						return err
					}
					publish, err := az.Authorize(ctx, identity, authz.OpValuePublish, envScope)
					if err != nil {
						return err
					}
					approval, _, err := r.Approvals().CoveringPolicy(ctx, publish, env.ID)
					if err != nil {
						return err
					}
					gotAccess, gotApproval = access.ID, approval.ID
					return rollback
				})
				if !errors.Is(err, rollback) {
					t.Fatal(err)
				}
				wantAccess := ""
				switch {
				case exact != "absent":
					wantAccess = "exact"
				case wide != "absent":
					wantAccess = "wide"
				}
				wantApproval := ""
				switch {
				case exact == "enabled":
					wantApproval = "exact"
				case wide == "enabled":
					wantApproval = "wide"
				}
				if gotAccess != wantAccess || gotApproval != wantApproval {
					t.Fatalf("covering = access %q approval %q, want %q %q", gotAccess, gotApproval, wantAccess, wantApproval)
				}
			})
		}
	}
}

// scenarioEnvironmentPage walks the keyset page from every cursor, with ties in
// display_order so the name half of the key is exercised.
func scenarioEnvironmentPage(t *testing.T, db *store.DB) {
	envs := &service.Environments{DB: db, Keyring: sharedKeyring(t, db)}
	who, scope := tenantFixture(t, db, "envpage")
	actor := service.LocalPrincipal(who)
	for _, e := range []struct {
		name  string
		order int
	}{{"delta", 0}, {"alpha", 1}, {"charlie", 1}, {"bravo", 1}, {"echo", 2}} {
		env, err := envs.CreateConfirming(t.Context(), actor, scope, e.name, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		seed(t, db, []string{fmt.Sprintf(`UPDATE environments SET display_order = %d WHERE id = '%s'`, e.order, env.ID)})
	}
	want := []string{"delta", "alpha", "bravo", "charlie", "echo"}
	all, err := envs.ListPage(t.Context(), actor, scope, -1, "", len(want)+1)
	if err != nil {
		t.Fatal(err)
	}
	cursorOrder, cursorName := int64(-1), ""
	for from := 0; from <= len(want); from++ {
		for limit := 1; limit <= len(want); limit++ {
			page, err := envs.ListPage(t.Context(), actor, scope, cursorOrder, cursorName, limit)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, env := range page {
				got = append(got, env.Name)
			}
			if expected := want[from:min(from+limit, len(want))]; !slices.Equal(got, expected) {
				t.Fatalf("page after (%d,%q) limit %d = %v, want %v", cursorOrder, cursorName, limit, got, expected)
			}
		}
		if from < len(want) {
			cursorOrder, cursorName = all[from].DisplayOrder, all[from].Name
		}
	}
}

// scenarioFileTargetKeys pins each target's selection: grouped per target,
// ordered by key name bytes, not by the database collation (DBB before DB_A).
func scenarioFileTargetKeys(t *testing.T, db *store.DB) {
	envs := &service.Environments{DB: db, Keyring: sharedKeyring(t, db)}
	keys := &service.Keys{DB: db, Keyring: sharedKeyring(t, db)}
	identities := &service.Identities{DB: db}
	targets := &service.FileTargets{DB: db}
	who, scope := tenantFixture(t, db, "filekeys")
	grantProjectCaps(t, db, who, scope, "manage-adapters", "manage-identities")
	actor := service.LocalPrincipal(who)
	env, err := envs.CreateConfirming(t.Context(), actor, scope, "dev", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"CHARLIE", "ALPHA", "BRAVO", "DB_A", "DBB"} {
		if _, err := keys.Create(t.Context(), actor, scope,
			keySpec(name, string(schema.Config), decl(schema.Rule{Type: schema.TypeString})), nil); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string][]string{
		"one": {"ALPHA", "BRAVO", "CHARLIE", "DBB", "DB_A"},
		"two": {"BRAVO", "CHARLIE"},
	}
	for name, selected := range want {
		account, err := identities.CreateServiceAccount(t.Context(), actor, scope, name, domain.ClassWorkload)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := targets.Create(t.Context(), actor, scope, service.FileTargetInput{
			EnvironmentID: env.ID, Name: name, ServiceAccountID: account.ID,
			KeySelection: service.AdapterKeySelection{Names: selected},
		}); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := targets.List(t.Context(), actor, scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != len(want) {
		t.Fatalf("listed %d targets, want %d", len(listed), len(want))
	}
	for _, target := range listed {
		var got []string
		for _, key := range target.Keys {
			got = append(got, key.Name)
		}
		if !slices.Equal(got, want[target.Name]) {
			t.Fatalf("target %s keys = %v, want %v", target.Name, got, want[target.Name])
		}
		single, err := targets.Get(t.Context(), actor, scope, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(single.Keys, target.Keys) {
			t.Fatalf("target %s single read keys = %v, want %v", target.Name, single.Keys, target.Keys)
		}
	}
}
