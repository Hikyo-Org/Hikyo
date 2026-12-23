package rowsec

import (
	"testing"
)

func TestForNamesTheScopeOrFails(t *testing.T) {
	t.Parallel()
	inA := InOrg(t.Context(), "org_a")
	for _, tc := range []struct {
		sql     string
		touches bool
	}{
		{"SELECT 1 FROM keys", true},
		{"SELECT 1 FROM public.snapshots s", true},
		{"INSERT INTO value_entries(id) VALUES ($1)", true},
		{`DELETE FROM "personal_values"`, true},
		{"SELECT 1 FROM orgs JOIN\n\tsnapshot_entries USING (org_id)", true},
		{"SELECT 1 FROM tier3_keys", false},
		{"SELECT x.keys FROM orgs x -- not the keys table", false},
		{"SELECT oid FROM pg_class WHERE relname = 'audit_tenant_events'", false},
		{"SELECT id FROM prune_tenant_audit($1, $2, $3)", false},
	} {
		scope, ok, err := For(inA, tc.sql)
		if err != nil || ok != tc.touches || ok && scope != (Scope{Org: "org_a"}) {
			t.Errorf("%q: scope %+v touches=%t err=%v", tc.sql, scope, ok, err)
		}
		if _, _, err := For(t.Context(), tc.sql); (err != nil) != tc.touches {
			t.Errorf("%q without an org: %v", tc.sql, err)
		}
	}
	// Only a generated query name is pinned.
	for sql, want := range map[string]Scope{
		"-- name: SumValuePayloadByProject :many\nSELECT 1 FROM value_entries": Every,
		"-- name: ListValueEntries :many\nSELECT 1 FROM value_entries":         {Org: "org_a"},
		"SELECT 1 FROM value_entries -- SumValuePayloadByProject":              {Org: "org_a"},
	} {
		if scope, _, err := For(inA, sql); err != nil || scope != want {
			t.Errorf("%q: scope %+v err=%v, want %+v", sql, scope, err, want)
		}
	}
}

func TestInProofOrgNeverYieldsToTheCaller(t *testing.T) {
	t.Parallel()
	inA := InOrg(t.Context(), "org_a")
	if ctx, err := InProofOrg(t.Context(), "org_a"); err != nil || Org(ctx) != "org_a" {
		t.Errorf("proof org was not set: %q %v", Org(ctx), err)
	}
	if ctx, err := InProofOrg(inA, ""); err != nil || Org(ctx) != "org_a" {
		t.Errorf("proof without an org dropped the row's org: %q %v", Org(ctx), err)
	}
	if _, err := InProofOrg(inA, "org_b"); err == nil {
		t.Error("a statement of org A ran under a proof for org B")
	}
}
