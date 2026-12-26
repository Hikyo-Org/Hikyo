package isolation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// A group sync reads its members as a set and skips exactly the grants whose
// own `scim` origin is already stored. These tests hold the two halves apart:
// the cost of a repeated push, and everything a push must still do.

// syncState counts every row a push could have written.
func syncState(t *testing.T, db *store.DB) [5]int64 {
	t.Helper()
	return [5]int64{
		queryInt(t, db, `SELECT COUNT(*) FROM grants`),
		queryInt(t, db, `SELECT COUNT(*) FROM grant_origins`),
		queryInt(t, db, `SELECT COUNT(*) FROM scim_groups`),
		queryInt(t, db, `SELECT COUNT(*) FROM scim_group_members`),
		queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events`),
	}
}

// scimOrigins counts the `scim` origins on one principal's rows for one triple;
// tripleRows counts the rows themselves, which must never exceed one.
func scimOrigins(t *testing.T, db *store.DB, p domain.PrincipalID, c domain.Capability) int64 {
	t.Helper()
	return queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM grant_origins AS o INNER JOIN grants AS g ON g.id = o.grant_id `+
		`WHERE o.kind = 'scim' AND g.principal_id = '%s' AND g.capability = '%s'`, p, c))
}

func tripleRows(t *testing.T, db *store.DB, p domain.PrincipalID, c domain.Capability) int64 {
	t.Helper()
	return queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM grants WHERE principal_id = '%s' AND capability = '%s'`, p, c))
}

// dropRestoredOrigins runs the store half of the operator's reconciliation
// commit for one principal: every `scim` origin written before markRestored goes.
// It fails when there was nothing to drop, so no caller can pass by accident.
func dropRestoredOrigins(t *testing.T, db *store.DB, p domain.PrincipalID) error {
	t.Helper()
	return tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		before, err := az.GrantOriginsForPrincipal(ctx, p)
		if err != nil {
			return err
		}
		if _, err := az.ReconcilePrincipal(ctx, p); err != nil {
			return err
		}
		after, err := az.GrantOriginsForPrincipal(ctx, p)
		if err == nil && len(after) >= len(before) {
			err = fmt.Errorf("the reconciliation commit dropped nothing: %d origins, then %d", len(before), len(after))
		}
		return err
	})
}

// assertScimRows fails unless p holds read and edit once each, from the mapping.
func assertScimRows(t *testing.T, db *store.DB, p domain.PrincipalID) {
	t.Helper()
	for _, c := range []domain.Capability{domain.CapRead, domain.CapEdit} {
		if rows, origins := tripleRows(t, db, p, c), scimOrigins(t, db, p, c); rows != 1 || origins != 1 {
			t.Fatalf("%s %s: %d rows, %d scim origins, want one of each", p, c, rows, origins)
		}
	}
}

func markRestored(t *testing.T, db *store.DB) {
	t.Helper()
	at := `'` + time.Now().UTC().Format("2006-01-02T15:04:05.000000Z") + `'`
	execRaw(t, db, `UPDATE auth_instance_state SET reactivated_at = `+at+` WHERE id = 1`)
}

type groupSyncFixture struct {
	svc     *service.SCIM
	db      *store.DB
	binding string
	wire    service.Actor
	group   string
}

func newGroupSyncFixture(t *testing.T, db *store.DB) groupSyncFixture {
	t.Helper()
	f := groupSyncFixture{svc: scimSvc(db), db: db}
	var token string
	f.binding, token = newSCIMBinding(t, db, "okta")
	f.wire = service.SCIMCredentialActor(token, f.binding)
	group, err := f.svc.CreateGroup(t.Context(), f.wire, orgA, f.binding, service.DesiredGroup{DisplayName: "Synced"})
	if err != nil {
		t.Fatal(err)
	}
	f.group = group.ID
	if _, err := f.svc.CreateMapping(t.Context(), service.LocalPrincipal(orgAdmin), orgA, f.binding, service.SCIMMappingSpec{
		GroupID: f.group, Template: domain.TemplateEditor, ProjectID: string(prjA1),
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f groupSyncFixture) user(t *testing.T, name string, active bool) (string, domain.PrincipalID) {
	t.Helper()
	u, err := f.svc.CreateUser(t.Context(), f.wire, orgA, f.binding, service.DesiredUser{
		UserName: name + "@example.test", ExternalID: name, SubjectRaw: name, Active: active,
	})
	if err != nil {
		t.Fatal(err)
	}
	return u.ID, principalOf(t, f.db, accountOf(t, f.db, u.ID))
}

func (f groupSyncFixture) push(t *testing.T, members ...string) error {
	t.Helper()
	_, err := f.svc.ReplaceGroup(t.Context(), f.wire, orgA, f.binding, f.group,
		service.DesiredGroup{DisplayName: "Synced", Members: members})
	return err
}

func (f groupSyncFixture) setTemplate(t *testing.T, template domain.Template) error {
	t.Helper()
	_, err := f.svc.UpdateMapping(t.Context(), service.LocalPrincipal(orgAdmin), orgA, f.binding, service.SCIMMappingSpec{
		GroupID: f.group, Template: template, ProjectID: string(prjA1),
	})
	return err
}

func (f groupSyncFixture) mustPush(t *testing.T, members ...string) {
	t.Helper()
	if err := f.push(t, members...); err != nil {
		t.Fatalf("push: %v", err)
	}
}

func TestSCIMGroupSyncRebuildsOnlyMissingOrigins(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := newGroupSyncFixture(t, db)
		ann, annPrincipal := f.user(t, "ann", true)
		bob, bobPrincipal := f.user(t, "bob", true)
		off, offPrincipal := f.user(t, "off", false)

		// The trail follows the order the identity provider listed the members
		// in, each member's capabilities in template order, membership last.
		f.mustPush(t, bob, off, ann)
		want := []struct {
			principal  domain.PrincipalID
			capability domain.Capability
		}{
			{bobPrincipal, domain.CapRead}, {bobPrincipal, domain.CapEdit},
			{annPrincipal, domain.CapRead}, {annPrincipal, domain.CapEdit},
		}
		last := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events`)
		if typ := queryString(t, db, `SELECT type FROM audit_tenant_events ORDER BY seq DESC LIMIT 1`); typ != "scim.group_membership_changed" {
			t.Fatalf("last event = %q", typ)
		}
		for i, w := range want {
			at := last - 1 - int64(len(want)) + int64(i)
			id := queryString(t, db, fmt.Sprintf(`SELECT object_id FROM audit_tenant_events ORDER BY seq LIMIT 1 OFFSET %d`, at))
			got := queryInt(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM grants WHERE id = '%s' AND principal_id = '%s' AND capability = '%s'`, id, w.principal, w.capability))
			if got != 1 {
				t.Fatalf("event %d does not record %s for %s", i, w.capability, w.principal)
			}
		}

		// An inactive user is a member and holds nothing.
		if n := queryInt(t, db, `SELECT COUNT(*) FROM scim_group_members WHERE user_id = '`+off+`'`); n != 1 {
			t.Fatal("an inactive user's membership was not recorded")
		}
		if n := tripleRows(t, db, offPrincipal, domain.CapRead); n != 0 {
			t.Fatal("an inactive user holds a grant")
		}

		before := syncState(t, db)
		f.mustPush(t, bob, off, ann)
		if after := syncState(t, db); after != before {
			t.Fatalf("an unchanged push wrote something: %v -> %v", before, after)
		}

		// Ann also holds `read` by hand. The commit after a restore drops her two
		// `scim` origins: `read` survives on the manual one, `edit` goes away.
		// Her membership is untouched, so only the origins can tell.
		if _, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.GrantSpec{
			Target: annPrincipal, Capability: domain.CapRead, Scope: prjScope(),
		}); err != nil {
			t.Fatal(err)
		}
		markRestored(t, db)
		if err := dropRestoredOrigins(t, db, annPrincipal); err != nil {
			t.Fatal(err)
		}
		if scimOrigins(t, db, annPrincipal, domain.CapRead) != 0 || tripleRows(t, db, annPrincipal, domain.CapEdit) != 0 {
			t.Fatal("setup: the reconciliation commit kept a restored origin")
		}
		bobGrant := queryString(t, db, `SELECT id FROM grants WHERE capability = 'read' AND principal_id = '`+string(bobPrincipal)+`'`)
		created, modified := auditCount(t, db, "grant.created"), auditCount(t, db, "grant.modified")
		before = syncState(t, db)
		f.mustPush(t, bob, off, ann)
		for _, c := range []domain.Capability{domain.CapRead, domain.CapEdit} {
			if scimOrigins(t, db, annPrincipal, c) != 1 || tripleRows(t, db, annPrincipal, c) != 1 {
				t.Fatalf("the next push did not rebuild the dropped %s origin", c)
			}
		}
		if got := auditCount(t, db, "grant.created") - created; got != 1 {
			t.Fatalf("rebuild recorded %d created grants, want 1", got)
		}
		if got := auditCount(t, db, "grant.modified") - modified; got != 1 {
			t.Fatalf("rebuild recorded %d modified grants, want 1", got)
		}
		want5 := [5]int64{before[0] + 1, before[1] + 2, before[2], before[3], before[4] + 2}
		if after := syncState(t, db); after != want5 {
			t.Fatalf("rebuild wrote %v -> %v, want %v", before, after, want5)
		}
		if got := queryString(t, db, `SELECT id FROM grants WHERE capability = 'read' AND principal_id = '`+string(bobPrincipal)+`'`); got != bobGrant {
			t.Fatal("rebuilding one member rewrote another's grant")
		}
	})
}

// Two mappings hold one grant at one scope. Losing the origin of the first is
// not hidden by the second still holding the same row.
func TestSCIMGroupSyncRebuildsEachMappingsOrigin(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := newGroupSyncFixture(t, db)
		ann, principal := f.user(t, "ann", true)
		f.mustPush(t, ann)
		markRestored(t, db)
		if _, err := f.svc.CreateMapping(t.Context(), service.LocalPrincipal(orgAdmin), orgA, f.binding, service.SCIMMappingSpec{
			GroupID: f.group, Template: domain.TemplateViewer, ProjectID: string(prjA1),
		}); err != nil {
			t.Fatal(err)
		}
		if err := dropRestoredOrigins(t, db, principal); err != nil {
			t.Fatal(err)
		}
		if n := scimOrigins(t, db, principal, domain.CapRead); n != 1 {
			t.Fatalf("setup: read holds %d scim origins, want only the new mapping's", n)
		}
		f.mustPush(t, ann)
		if n := scimOrigins(t, db, principal, domain.CapRead); n != 2 {
			t.Fatalf("read holds %d scim origins, want one per mapping", n)
		}
		if rows, origins := tripleRows(t, db, principal, domain.CapEdit), scimOrigins(t, db, principal, domain.CapEdit); rows != 1 || origins != 1 {
			t.Fatalf("edit: %d rows, %d scim origins, want one of each", rows, origins)
		}
	})
}

// One account behind two resources: the group's origins last until the final
// one leaves, and neither push writes the shared grant twice.
func TestSCIMGroupSyncSharedAccount(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := newGroupSyncFixture(t, db)
		work, principal := f.user(t, "work", true)
		home, _ := f.user(t, "home", true)
		execRaw(t, db, `UPDATE scim_users SET account_id = '`+accountOf(t, db, work)+`' WHERE id = '`+home+`'`)

		for range 2 {
			f.mustPush(t, work, home)
			if scimOrigins(t, db, principal, domain.CapRead) != 1 || tripleRows(t, db, principal, domain.CapRead) != 1 {
				t.Fatal("two resources of one account must share one grant and one origin")
			}
		}
		f.mustPush(t, home)
		if scimOrigins(t, db, principal, domain.CapRead) != 1 {
			t.Fatal("removing one resource released access the other still asserts")
		}
		f.mustPush(t)
		if tripleRows(t, db, principal, domain.CapRead) != 0 {
			t.Fatal("removing the last resource kept the grant")
		}
	})
}

func TestSCIMGroupSyncUnknownMemberChangesNothing(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := newGroupSyncFixture(t, db)
		old, _ := f.user(t, "old", true)
		fresh, _ := f.user(t, "fresh", true)
		f.mustPush(t, old)
		before := syncState(t, db)
		for _, members := range [][]string{
			{old, "scu_missing"}, {old, fresh, "scu_missing"}, {"scu_missing", fresh}, {"scu_missing"},
			// PostgreSQL refuses these bytes in text; that must not turn into a server error.
			{"scu_missing", "scu_\x00"}, {fresh, "scu_\x00"}, {fresh, "scu_\xff"},
		} {
			if err := f.push(t, members...); !errors.Is(err, service.ErrSCIMUnknownMember) {
				t.Fatalf("push %v = %v, want ErrSCIMUnknownMember", members, err)
			}
			if after := syncState(t, db); after != before {
				t.Fatalf("refused push %v wrote something: %v -> %v", members, before, after)
			}
		}
	})
}

// A grant change commits while a push is inside its transaction. sqlite makes
// the change wait for the push; postgres lets it commit first, after the push
// has taken its snapshot.
func TestSCIMGroupSyncConcurrentGrantChange(t *testing.T) {
	read := func(p domain.PrincipalID) service.GrantSpec {
		return service.GrantSpec{Target: p, Capability: domain.CapRead, Scope: prjScope()}
	}
	admin := service.LocalPrincipal(orgAdmin)
	restore := func(t *testing.T, db *store.DB, member, _ domain.PrincipalID) error {
		return dropRestoredOrigins(t, db, member)
	}
	rebuilt := func(t *testing.T, db *store.DB, member, _ domain.PrincipalID) {
		// sqlite reconciles after the sync, so there only the next push can rebuild.
		if db.Engine() == store.EnginePostgres {
			assertScimRows(t, db, member)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, db *store.DB, member, fresh domain.PrincipalID) error
		check  func(t *testing.T, db *store.DB, member, fresh domain.PrincipalID)
		// start is the mapping's template before the sync; empty keeps Editor.
		start domain.Template
		// act is the sync; nil pushes the old and the added member.
		act func(t *testing.T, f groupSyncFixture, old, added string) error
	}{
		{name: "manual grant to a new member", change: func(t *testing.T, db *store.DB, _, fresh domain.PrincipalID) error {
			_, err := grantSvc(db).Create(t.Context(), admin, read(fresh))
			return err
		}, check: func(t *testing.T, db *store.DB, _, fresh domain.PrincipalID) {
			if n := queryInt(t, db, `SELECT COUNT(*) FROM grant_origins AS o INNER JOIN grants AS g ON g.id = o.grant_id `+
				`WHERE o.kind = 'manual' AND g.capability = 'read' AND g.principal_id = '`+string(fresh)+`'`); n != 1 {
				t.Fatal("the push lost the concurrent manual origin")
			}
		}},
		{name: "manual revoke beside the origin", change: func(t *testing.T, db *store.DB, member, _ domain.PrincipalID) error {
			return grantSvc(db).Revoke(t.Context(), admin, read(member))
		}, check: func(t *testing.T, db *store.DB, member, _ domain.PrincipalID) {
			if n := queryInt(t, db, `SELECT COUNT(*) FROM grant_origins AS o INNER JOIN grants AS g ON g.id = o.grant_id `+
				`WHERE o.kind = 'manual' AND g.principal_id = '`+string(member)+`'`); n != 0 {
				t.Fatal("the manual origin survived its revoke")
			}
			// Checked before the next push could repair it.
			if tripleRows(t, db, member, domain.CapRead) != 1 || scimOrigins(t, db, member, domain.CapRead) != 1 {
				t.Fatal("the push and the revoke together lost the provider's own origin")
			}
		}},
		{name: "restore drops the origins", change: restore, check: rebuilt},
		// The next two write no grant, so only the lock taken by the read can tell
		// them that the origins they skipped are gone.
		{
			name: "restore drops the origins of an unchanged push", change: restore, check: rebuilt,
			act: func(t *testing.T, f groupSyncFixture, old, _ string) error { return f.push(t, old) },
		},
		{
			name: "restore drops the origins of an unchanged mapping", change: restore, check: rebuilt,
			act: func(t *testing.T, f groupSyncFixture, _, _ string) error {
				return f.setTemplate(t, domain.TemplateEditor)
			},
		},
		{
			name: "restore drops the origins as a mapping widens", change: restore, check: rebuilt, start: domain.TemplateViewer,
			act: func(t *testing.T, f groupSyncFixture, _, _ string) error {
				return f.setTemplate(t, domain.TemplateEditor)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEnginesSequential(t, func(t *testing.T, db *store.DB) {
				f := newGroupSyncFixture(t, db)
				old, member := f.user(t, "old", true)
				added, fresh := f.user(t, "added", true)
				f.mustPush(t, old)
				if _, err := grantSvc(db).Create(t.Context(), admin, read(member)); err != nil {
					t.Fatal(err)
				}
				if tc.start != "" {
					if err := f.setTemplate(t, tc.start); err != nil {
						t.Fatal(err)
					}
				}
				act := tc.act
				if act == nil {
					act = func(t *testing.T, f groupSyncFixture, old, added string) error { return f.push(t, old, added) }
				}
				markRestored(t, db)

				var once sync.Once
				done := make(chan error, 1)
				unobserve := service.SetSCIMPhaseObserver(func(phase string, _ map[string]int) {
					if phase != "wire-enter:"+f.binding {
						return
					}
					once.Do(func() {
						result := make(chan error, 1)
						go func() { result <- tc.change(t, db, member, fresh) }()
						if db.Engine() == store.EnginePostgres {
							done <- <-result
							return
						}
						go func() { done <- <-result }()
					})
				})
				err := act(t, f, old, added)
				unobserve()
				if cerr := <-done; cerr != nil {
					t.Fatalf("concurrent change: %v", cerr)
				}
				if err != nil {
					t.Fatalf("sync beside a concurrent change: %v", err)
				}
				tc.check(t, db, member, fresh)
				// Whichever committed first, the provider's next cycle ends in
				// the state it asserts.
				f.mustPush(t, old, added)
				for _, p := range []domain.PrincipalID{member, fresh} {
					assertScimRows(t, db, p)
				}
			})
		})
	}
}

// Two bindings can share people while each already holds a different part of
// them. A push must therefore take every member's lock in one id-ordered read,
// not the held ones first and the rest later. Here it waits for the second
// member, whose origins it holds, and must already have the first. An inactive
// member is granted nothing, so the push must not wait for that one at all.
func TestSCIMGroupSyncLocksMembersInOneOrder(t *testing.T) {
	db := seededDB(t, openPostgres)
	f := newGroupSyncFixture(t, db)
	added, first := f.user(t, "added", true)
	old, second := f.user(t, "old", true)
	if first >= second {
		t.Fatalf("fixture ids are not in order: %s, %s", first, second)
	}
	idle, inactive := f.user(t, "idle", false)
	f.mustPush(t, old)

	holdRowLock(t, db, "principals", string(inactive))
	assertLocksInOrder(t, db, first, second, func() error { return f.push(t, old, added, idle) })
}

// Everything that releases several people's origins must lock them in id order
// too, or it can deadlock with a member removal. The two users here are linked
// so that the directory lists them in the opposite order.
func TestSCIMReleaseLocksMembersInOneOrder(t *testing.T) {
	spec := service.SCIMMappingSpec{Template: domain.TemplateEditor, ProjectID: string(prjA1)}
	for _, tc := range []struct {
		name    string
		oneOnly bool // only the first principal is a member at the start
		act     func(f groupSyncFixture, listedFirst string) error
	}{
		{"everyone leaves", false, func(f groupSyncFixture, _ string) error { return f.push(t) }},
		{"one leaves and one joins", true, func(f groupSyncFixture, listedFirst string) error { return f.push(t, listedFirst) }},
		{"group deleted", false, func(f groupSyncFixture, _ string) error {
			return f.svc.DeleteGroup(t.Context(), f.wire, orgA, f.binding, f.group)
		}},
		{"mapping deleted", false, func(f groupSyncFixture, _ string) error {
			spec := spec
			spec.GroupID = f.group
			_, err := f.svc.DeleteMapping(t.Context(), service.LocalPrincipal(orgAdmin), orgA, f.binding, spec)
			return err
		}},
		{"connection deleted", false, func(f groupSyncFixture, _ string) error {
			return f.svc.DeleteBinding(t.Context(), service.LocalPrincipal(orgAdmin), orgA, f.binding)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := seededDB(t, openPostgres)
			f := newGroupSyncFixture(t, db)
			a, first := f.user(t, "a", true)
			b, second := f.user(t, "b", true)
			if first >= second || a >= b {
				t.Fatalf("fixture ids are not in order: %s, %s and %s, %s", first, second, a, b)
			}
			execRaw(t, db, `UPDATE scim_users SET account_id = CASE id WHEN '`+a+`' THEN '`+accountOf(t, db, b)+`' ELSE '`+accountOf(t, db, a)+`' END WHERE id IN ('`+a+`', '`+b+`')`)
			if tc.oneOnly {
				f.mustPush(t, b)
			} else {
				f.mustPush(t, a, b)
			}
			assertLocksInOrder(t, db, first, second, func() error { return tc.act(f, a) })
			if n := scimOrigins(t, db, first, domain.CapRead); n != 0 {
				t.Fatalf("%d origins left after the release", n)
			}
		})
	}
}

// Releasing a member manager locks every member manager, to keep the last one. A
// removal takes the same people in id order, so the release must hold a manager
// outside the group before it waits for the one it releases.
func TestSCIMReleaseLocksManagersInOneOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		act  func(f groupSyncFixture, user string) error
	}{
		{"leaves the group", func(f groupSyncFixture, _ string) error { return f.push(t) }},
		{"user deleted", func(f groupSyncFixture, user string) error {
			return f.svc.DeleteUser(t.Context(), f.wire, orgA, f.binding, user)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := seededDB(t, openPostgres)
			f := newGroupSyncFixture(t, db)
			_, outside := f.user(t, "outside", true)
			user, released := f.user(t, "released", true)
			if outside >= released {
				t.Fatalf("fixture ids are not in order: %s, %s", outside, released)
			}
			if _, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: outside, Capability: domain.CapManageMembers, Scope: domain.Scope{Org: orgA}}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.CreateMapping(t.Context(), service.LocalPrincipal(orgAdmin), orgA, f.binding, service.SCIMMappingSpec{GroupID: f.group, Template: domain.TemplateAdmin}); err != nil {
				t.Fatal(err)
			}
			f.mustPush(t, user)
			if n := queryInt(t, db, `SELECT COUNT(*) FROM grants WHERE org_id = 'org_a' AND project_id IS NULL AND capability = 'manage-members' AND principal_id = '`+string(released)+`'`); n != 1 {
				t.Fatalf("the mapping made %d member managers, want 1", n)
			}
			assertLocksInOrder(t, db, outside, released, func() error { return tc.act(f, user) })
		})
	}
}

// Revoking one manage-members grant counts the other managers too, so it takes
// them and the target in the same order as a SCIM release and a removal.
func TestGrantRevokeLocksManagersInOneOrder(t *testing.T) {
	db := seededDB(t, openPostgres)
	f := newGroupSyncFixture(t, db)
	_, outside := f.user(t, "outside", true)
	_, revoked := f.user(t, "revoked", true)
	if outside >= revoked {
		t.Fatalf("fixture ids are not in order: %s, %s", outside, revoked)
	}
	spec := func(p domain.PrincipalID) service.GrantSpec {
		return service.GrantSpec{Target: p, Capability: domain.CapManageMembers, Scope: domain.Scope{Org: orgA}}
	}
	for _, p := range []domain.PrincipalID{outside, revoked} {
		if _, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(orgAdmin), spec(p)); err != nil {
			t.Fatal(err)
		}
	}
	assertLocksInOrder(t, db, outside, revoked, func() error {
		return grantSvc(db).Revoke(t.Context(), service.LocalPrincipal(orgAdmin), spec(revoked))
	})
}

// assertLocksInOrder runs act while second is locked elsewhere, and fails unless
// act already holds first when it waits for second.
func assertLocksInOrder(t *testing.T, db *store.DB, first, second domain.PrincipalID, act func() error) {
	t.Helper()
	release := holdRowLock(t, db, "principals", string(second))
	done := make(chan error, 1)
	go func() { done <- act() }()
	until := time.Now().Add(3 * time.Second)
	for queryInt(t, db, `SELECT COUNT(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%principals%'`) == 0 {
		if time.Now().After(until) {
			t.Fatal("nothing waited on the held principal row")
		}
		time.Sleep(5 * time.Millisecond)
	}
	locked := false
	awaitRowUnlocked(t, db, "principals", string(first), func() { locked = true; release() })
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !locked {
		t.Fatal("it waited for one member without holding the member before it")
	}
}

// A repeated push, a one-member change and a repeated mapping update must not
// cost more statements in a larger group. Writes still cost statements per
// member written, so pushes of new members are not held to this.
func TestSCIMGroupSyncStatementsDoNotGrowWithTheGroup(t *testing.T) {
	for _, engine := range scimCountedEngines {
		t.Run(engine.name, func(t *testing.T) {
			db, counted := engine.open(t)
			f := newGroupSyncFixture(t, db)
			cost := func(prefix string, n int) []int64 {
				seedSCIMPageDirectory(t, db, f.binding, prefix, n+1)
				members := make([]string, n)
				for i := range members {
					members[i] = fmt.Sprintf("%s%06d", prefix, i)
				}
				extra := fmt.Sprintf("%s%06d", prefix, n)
				f.mustPush(t, members...)
				var out []int64
				for _, act := range []func() error{
					func() error { return f.push(t, members...) },
					func() error {
						_, err := f.svc.PatchGroup(t.Context(), f.wire, orgA, f.binding, f.group,
							[]service.GroupPatchCommand{service.GroupPatchAddMembers{Members: []string{extra}}})
						return err
					},
					func() error { return f.push(t, members...) },
					func() error { return f.setTemplate(t, domain.TemplateEditor) },
				} {
					counted.statements.Store(0)
					if err := act(); err != nil {
						t.Fatal(err)
					}
					out = append(out, counted.statements.Load())
				}
				f.mustPush(t)
				return out
			}
			few, many := cost("few", 2), cost("many", 40)
			t.Logf("unchanged, add one, remove one, update mapping: %v", many)
			if many[0] == 0 || !slices.Equal(few, many) {
				t.Fatalf("statements grew with the group: 2 members %v, 40 members %v", few, many)
			}
		})
	}
}
