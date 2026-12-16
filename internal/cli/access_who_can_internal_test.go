package cli

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/api/apigen"
)

// A folder name is other people's input and may carry format characters: the
// tables quote them, ordinary folder text and the JSON answer stay as sent.
func TestFolderNamesAreDisplaySafeInTables(t *testing.T) {
	hostile, plain := "d\u202eb", "db/é ü"
	answer := apigen.AccessResolution{Excepted: []apigen.AccessPrincipal{{PrincipalId: "usr_x", Excepts: []apigen.AccessExcept{
		{Rule: "rul_x", Keys: []apigen.RuleKeyItem{{Folder: &hostile}, {Folder: &plain}}},
	}}}}
	table := whoCanTable(answer)
	if got, want := table.Rows[0][3], `rule rul_x except folder:"d\u202eb", folder:db/é ü`; got != want {
		t.Fatalf("who-can VIA = %q, want %q", got, want)
	}
	if got := table.JSON.(apigen.AccessResolution).Excepted[0].Excepts[0].Keys[0].Folder; *got != hostile {
		t.Fatalf("JSON folder = %q, want it unchanged", *got)
	}
	rules := ruleTable(apigen.RuleList{Items: []apigen.Rule{{Where: apigen.RuleWhere{Keys: apigen.RuleKeyAxis{
		Mode: apigen.RuleAxisModeOnly, Items: []apigen.RuleKeyItem{{Folder: &hostile}},
	}}}}})
	if got, want := rules.Rows[0][5], `only folder:"d\u202eb"`; got != want {
		t.Fatalf("rule list KEYS = %q, want %q", got, want)
	}
}

// key_limited does not say a key matches (a rule limited to an empty folder
// answers it too), so the table claims no reach (#1912).
func TestWhoCanKeyLimitClaimsNoReach(t *testing.T) {
	table := whoCanTable(apigen.AccessResolution{Excepted: []apigen.AccessPrincipal{{PrincipalId: "usr_x", Excepts: []apigen.AccessExcept{
		{Rule: "rul_x", KeyLimited: true},
	}}}})
	if got, want := table.Rows[0][3], "rule rul_x limited by a folder or key restriction, check a specific key with --key"; got != want {
		t.Fatalf("who-can VIA = %q, want %q", got, want)
	}
}
