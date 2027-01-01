package rowsec

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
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
		{"SELECT 1 FROM KEYS", true},
		{`SELECT 1 FROM "public".keys`, true},
		{`SELECT 1 FROM public . "keys"`, true},
		{"SELECT '--', 'it''s' FROM keys", true},
		{"SELECT 1 FROM orgs -- it isn't\nJOIN keys USING (org_id)", true},
		{"/* don't */ SELECT 1 FROM keys WHERE a = 'x'", true},
		{"SELECT $$it's$$ FROM keys WHERE a = 'x'", true},
		{`SELECT 1 AS "it's" FROM keys WHERE a = 'x'`, true},
		{`SELECT E'it\'s' FROM orgs WHERE EXISTS (SELECT 1 FROM keys) AND x = 'a'`, true},
		{"SELECT 1 FROM tier3_keys", false},
		{"SELECT x.keys FROM orgs x -- not the keys table", false},
		{"SELECT oid FROM pg_class WHERE relname = 'audit_tenant_events'", false},
		{"SELECT id FROM prune_tenant_audit($1, $2, $3, $4, $5)", false},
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

// Every generated query that mentions a protected table's name is classified as
// touching it, except the reviewed ones where the name is something else.
func TestTouchesFindsEveryGeneratedQuery(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("../pggen/*.go")
	if err != nil {
		t.Fatal(err)
	}
	query := regexp.MustCompile("(?s)`-- name: (\\w+) :\\w+\n(.*?)`")
	names := map[string]bool{}
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range query.FindAllStringSubmatch(string(source), -1) {
			names[match[1]] = true
			words := strings.FieldsFunc(match[2], func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) })
			mentions := slices.ContainsFunc(words, func(word string) bool { return slices.Contains(Tables, strings.ToLower(word)) })
			if mentions != Touches(match[2]) {
				t.Errorf("%s: mentions a protected table's name = %t, classified = %t", match[1], mentions, !mentions)
			}
		}
	}
	for name := range AllRows {
		if !names[name] {
			t.Errorf("pinned query %s does not exist", name)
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
