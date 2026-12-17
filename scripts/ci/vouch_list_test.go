package ci_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Writers and bots have no exemption from the vouch policy, so every
// maintainer and automation that opens PRs must be enrolled on main.
func TestVouchListEnrollsCurrentWritersAndBots(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/VOUCHED.td"))
	if err != nil {
		t.Fatal(err)
	}
	var logins []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			login, found := strings.CutPrefix(line, "github:")
			if !found || strings.ContainsAny(login, " \t") {
				t.Fatalf("unexpected entry %q: only plain github: logins belong in the list", line)
			}
			logins = append(logins, login)
		}
	}
	lower := func(s string) string { return strings.ToLower(s) }
	if !slices.IsSortedFunc(logins, func(a, b string) int { return strings.Compare(lower(a), lower(b)) }) {
		t.Fatalf("VOUCHED.td entries are not sorted case-insensitively: %v", logins)
	}
	for _, want := range []string{"DefinitelyFrenchName", "Dunky13", "SharpMox", "dependabot[bot]", "hikyo-nightly-release[bot]", "posthog-eu[bot]", "valentinhl"} {
		if !slices.Contains(logins, want) {
			t.Errorf("%s is not enrolled in VOUCHED.td", want)
		}
	}
}
