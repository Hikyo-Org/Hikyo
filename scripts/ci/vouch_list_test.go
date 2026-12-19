package ci_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// vouchEntryLogins returns the github logins of a trust list in order. An entry
// is `[-]github:login [reason]`: the optional `-` denounces, the reason after the
// first space is free text, and only plain github: handles belong in the list.
func vouchEntryLogins(t *testing.T, contents string) (logins []string) {
	t.Helper()
	for _, line := range strings.Split(contents, "\n") {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		handle, _, _ := strings.Cut(strings.TrimPrefix(line, "-"), " ")
		login, found := strings.CutPrefix(handle, "github:")
		if !found || login == "" || strings.ContainsAny(login, ":\t") {
			t.Fatalf("unexpected entry %q: only plain github: logins belong in the list", line)
		}
		logins = append(logins, login)
	}
	return logins
}

func TestVouchEntryLoginsAcceptsDenouncementsAndReasons(t *testing.T) {
	got := vouchEntryLogins(t, "# header\n\ngithub:alice\n-github:bob spam, see #1\n  github:carol  trusted\n")
	if !slices.Equal(got, []string{"alice", "bob", "carol"}) {
		t.Fatalf("got %v", got)
	}
}

// Writers and bots have no exemption from the vouch policy, so every
// maintainer and automation that opens PRs must be enrolled on main.
func TestVouchListEnrollsCurrentWritersAndBots(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/VOUCHED.td"))
	if err != nil {
		t.Fatal(err)
	}
	var enrolled []string // positive entries only: a denouncement enrolls nobody
	for _, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "-") {
			enrolled = append(enrolled, vouchEntryLogins(t, line)...)
		}
	}
	logins := vouchEntryLogins(t, string(raw))
	lower := func(s string) string { return strings.ToLower(s) }
	if !slices.IsSortedFunc(logins, func(a, b string) int { return strings.Compare(lower(a), lower(b)) }) {
		t.Fatalf("VOUCHED.td entries are not sorted case-insensitively: %v", logins)
	}
	for _, want := range []string{"DefinitelyFrenchName", "Dunky13", "SharpMox", "dependabot[bot]", "hikyo-nightly-release[bot]", "posthog-eu[bot]", "valentinhl"} {
		if !slices.Contains(enrolled, want) {
			t.Errorf("%s is not enrolled in VOUCHED.td", want)
		}
	}
}
