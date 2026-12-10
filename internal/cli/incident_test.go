package cli

import (
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
)

func TestIncidentUsageErrorsComeBeforeAuthentication(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"open without a scope", []string{"open"}, "--scope"},
		{"account scope without an account", []string{"open", "--scope", "account"}, "--account"},
		{"account scope with an org", []string{"open", "--scope", "account", "--account", "usr_one", "--org", "org_one"}, "--account only"},
		{"org scope without an org", []string{"open", "--scope", "org"}, "no org resolved"},
		{"org scope with a project", []string{"open", "--scope", "org", "--org", "org_one", "--project", "prj_one"}, "--org only"},
		{"project scope without a project", []string{"open", "--scope", "project", "--org", "org_one"}, "--project"},
		{"adapter scope without an adapter", []string{"open", "--scope", "adapter", "--org", "org_one", "--project", "prj_one"}, "--adapter"},
		{"show without an id", []string{"show"}, "<incident>"},
		{"items with two ids", []string{"items", "one", "two"}, "<incident>"},
		{"attest without an item", []string{"attest", "inc_one"}, "<item>"},
		{"close with two ids", []string{"close", "one", "two"}, "<incident>"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ios, _, stderr := composeIO(t.TempDir(), t.TempDir(), "", nil)
			code := Run(t.Context(), ios, append([]string{"incident"}, tt.args...))
			if code != ExitUsage || !strings.Contains(stderr.String(), tt.want) {
				t.Fatalf("exit=%d stderr=%q; want a usage error naming %q", code, stderr, tt.want)
			}
		})
	}
}

// The org and project a scope needs resolve as they do for every other verb:
// from --org and --project, HIKYO_ORG and HIKYO_PROJECT, the pin file or a
// context. Only an explicit flag that does not belong to the scope is refused.
func TestIncidentOpenResolvesInheritedScopeDimensions(t *testing.T) {
	t.Parallel()
	env := map[string]string{"HIKYO_INSTANCE": "inst_one", "HIKYO_ORG": "org_env", "HIKYO_PROJECT": "prj_env"}
	for _, args := range [][]string{
		{"--scope", "org"},
		{"--scope", "project"},
		{"--scope", "adapter", "--adapter", "adp_one"},
		{"--scope", "account", "--account", "usr_one"},
	} {
		ios, _, stderr := composeIO(t.TempDir(), t.TempDir(), "", env)
		if code := Run(t.Context(), ios, append([]string{"incident", "open"}, args...)); code == ExitUsage {
			t.Errorf("incident open %v with the org and project inherited: usage error %q", args, stderr)
		}
	}
	resolved := Resolved{Values: map[Dimension]string{DimOrg: "org_env", DimProject: "prj_env"}}
	body, err := incidentOpenBody("adapter", "", "adp_one", resolved)
	if err != nil || body.Org == nil || *body.Org != "org_env" || body.Project == nil || *body.Project != "prj_env" || body.Adapter == nil || *body.Adapter != "adp_one" {
		t.Fatalf("adapter scope body %+v, %v; want the resolved org and project", body, err)
	}
	body, err = incidentOpenBody("org", "", "", resolved)
	if err != nil || body.Org == nil || *body.Org != "org_env" || body.Project != nil {
		t.Fatalf("org scope body %+v, %v; want the resolved org and no project", body, err)
	}
	body, err = incidentOpenBody("account", "usr_one", "", resolved)
	if err != nil || body.Principal == nil || *body.Principal != "usr_one" || body.Org != nil || body.Project != nil {
		t.Fatalf("account scope body %+v, %v; want the account only", body, err)
	}
}

// A refused item and one that has not run yet are different states.
func TestIncidentItemTableSeparatesRefusedFromNotYetRun(t *testing.T) {
	t.Parallel()
	reason, state := "owner_failed", "halted"
	table := incidentItemTable(apigen.IncidentItemList{Items: []apigen.IncidentItem{
		{Id: "itm_a", ObjectKind: "account", ObjectId: "usr_a", Outcome: apigen.IncidentItemOutcomePending, Refused: true, Reason: &reason},
		{Id: "itm_b", ObjectKind: "session", ObjectId: "ses_b", Outcome: apigen.IncidentItemOutcomePending},
		{Id: "itm_c", ObjectKind: "rotation", ObjectId: "rot_c", Outcome: apigen.IncidentItemOutcomeDone, ObjectState: &state},
	}})
	got := []string{table.Rows[0][2], table.Rows[1][2], table.Rows[2][2], table.Rows[2][4]}
	want := []string{"refused", "not yet run", "done", "halted"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("cells = %v, want %v", got, want)
		}
	}
}

// The default table shows which owner function acts on an item and whether it can
// be attested, so an operator does not need -o json to find the attestable items.
func TestIncidentItemTableShowsOwnerAndAttestable(t *testing.T) {
	t.Parallel()
	table := incidentItemTable(apigen.IncidentItemList{Items: []apigen.IncidentItem{
		{Id: "itm_a", OwnerFunction: "adapter_upstream", ObjectKind: "upstream", ObjectId: "up_a", Outcome: apigen.IncidentItemOutcomePending, Attestable: true},
		{Id: "itm_b", OwnerFunction: "session_revocation", ObjectKind: "session", ObjectId: "ses_b", Outcome: apigen.IncidentItemOutcomePending},
	}})
	col := map[string]int{}
	for i, c := range table.Columns {
		col[c] = i
	}
	owner, okOwner := col["OWNER"]
	att, okAtt := col["ATTESTABLE"]
	if !okOwner || !okAtt {
		t.Fatalf("columns = %v, want OWNER and ATTESTABLE", table.Columns)
	}
	got := []string{table.Rows[0][owner], table.Rows[0][att], table.Rows[1][owner], table.Rows[1][att]}
	want := []string{"adapter_upstream", "yes", "session_revocation", "no"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("owner/attestable cells = %v, want %v", got, want)
		}
	}
}

// Resume confirms exactly the items listed, whatever their order.
func TestIncidentResumeRequestCarriesTheDigestOfTheListedItems(t *testing.T) {
	t.Parallel()
	got := incidentResumeRequest("123456", []apigen.IncidentItem{{Id: "iti_b"}, {Id: "iti_a"}})
	if want := api.IncidentItemsDigest([]string{"iti_a", "iti_b"}); got.ItemsDigest != want || got.Proof != "123456" {
		t.Fatalf("request = %+v, want digest %s", got, want)
	}
	if empty := incidentResumeRequest("123456", nil); empty.ItemsDigest == got.ItemsDigest {
		t.Fatal("a different listing produced the same digest")
	}
}

// Refused items are counted under pending by the server; the table shows the work
// that has not run apart from them.
func TestIncidentTableNotYetRunExcludesRefused(t *testing.T) {
	t.Parallel()
	table := incidentTable(apigen.Incident{Id: "inc_a", ScopeKind: "account", ScopeId: "usr_a", Status: "open",
		Counts: apigen.IncidentOutcomeCounts{Pending: 5, Refused: 2}})
	if got := table.Rows[0][3] + "/" + table.Rows[0][4]; got != "3/2" {
		t.Fatalf("not yet run / refused = %s, want 3/2", got)
	}
}
