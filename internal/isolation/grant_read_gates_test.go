package isolation

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// ListGrantsForPrincipalInOrg repeats the gates of ListGrantsForPrincipal in
// every arm. A gate added to the full read alone would be skipped by
// authorize(), so each of its predicates must appear in each narrowed arm over
// the same table.
func TestNarrowedGrantReadKeepsEveryGate(t *testing.T) {
	alias := regexp.MustCompile(`\b(mg|mj|g|j)\.`)
	principalAlias := regexp.MustCompile(`\b(jp|mp|p)\.`)
	parameter := regexp.MustCompile(`[?$]\d*`)
	// predicates is each arm's WHERE conjuncts, one per generated line, with
	// table aliases and parameter numbers normalised, keyed by its FROM table.
	normalise := func(line string) string {
		return parameter.ReplaceAllString(principalAlias.ReplaceAllString(alias.ReplaceAllString(line, "t."), "p."), "?")
	}
	// exists is each of the marker arm's EXISTS probes, keyed by its table.
	exists := regexp.MustCompile(`EXISTS \(SELECT 1 FROM (\w+) AS \w+ WHERE ([^)]*)\)`)
	predicates := func(sql string) (tables []string, arms [][]string) {
		for _, arm := range strings.Split(sql, "UNION ALL") {
			table, conjuncts := "", []string(nil)
			for _, line := range strings.Split(arm, "\n") {
				line = strings.TrimSuffix(strings.TrimSpace(normalise(line)), ";")
				if rest, ok := strings.CutPrefix(line, "FROM "); ok && table == "" {
					table, _, _ = strings.Cut(rest, " ")
				}
				for _, keyword := range []string{"WHERE ", "AND "} {
					if rest, ok := strings.CutPrefix(line, keyword); ok {
						conjuncts = append(conjuncts, rest)
					}
				}
			}
			tables, arms = append(tables, table), append(arms, conjuncts)
		}
		return tables, arms
	}
	for _, dialect := range []string{"sqlite", "postgres"} {
		fullTables, full := predicates(grantResolutionSQL(t, dialect, "listGrantsForPrincipal"))
		sql := grantResolutionSQL(t, dialect, "listGrantsForPrincipalInOrg")
		tables, narrowed := predicates(sql)
		if !slices.Equal(fullTables, []string{"grants", "access_grants"}) ||
			!slices.Equal(tables, []string{"grants", "grants", "access_grants", "access_grants", "principals"}) {
			t.Fatalf("%s: full arms read %v, narrowed arms %v; extend this test to the new shape", dialect, fullTables, tables)
		}
		for i, table := range tables {
			for j, fullTable := range fullTables {
				if fullTable != table && table != "principals" {
					continue
				}
				if len(full[j]) < 4 {
					t.Fatalf("%s: parsed only %v from the full %s arm", dialect, full[j], fullTable)
				}
				for _, gate := range full[j] {
					// Grant-row gates of the marker arm are checked below.
					if table == "principals" && !strings.HasPrefix(gate, "p.") {
						continue
					}
					if !slices.Contains(narrowed[i], gate) {
						t.Errorf("%s: narrowed arm %d over %s lost the gate %q", dialect, i, table, gate)
					}
				}
			}
		}
		// The marker reads no grant row of its own, so the full read's
		// grant-row gates must sit inside its EXISTS probes.
		probes := map[string][]string{}
		for _, m := range exists.FindAllStringSubmatch(sql[strings.LastIndex(sql, "UNION ALL"):], -1) {
			probes[m[1]] = strings.Split(normalise(m[2]), " AND ")
		}
		for j, fullTable := range fullTables {
			for _, gate := range full[j] {
				if strings.HasPrefix(gate, "t.") && !slices.Contains(probes[fullTable], gate) {
					t.Errorf("%s: the marker's EXISTS over %s lost the gate %q", dialect, fullTable, gate)
				}
			}
		}
	}
}
