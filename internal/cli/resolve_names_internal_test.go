package cli

import (
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/compose"
)

func TestMachineTargetRefusesNamesWithIDsRequired(t *testing.T) {
	stateDir := t.TempDir()
	ios, _, _ := composeIO(stateDir, t.TempDir(), "wl_token", nil)
	st := &State{dir: stateDir}
	if err := st.Trust().Put(TrustEntry{Name: "local", Origin: "https://hikyo.example", SPKIPin: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}); err != nil {
		t.Fatal(err)
	}
	cfg := compose.Config{Instance: "https://hikyo.example", Org: "org_1", Project: "shop", Environment: "env_1"}
	flags, err := commonFlagsForOperation("compose render")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, _, err = resolveMachineTarget(t.Context(), st, ios, flags, &cfg, "hikyo-compose.yaml", "compose")
	if err == nil || !strings.Contains(err.Error(), `needs the project ID (prj_...), not the name "shop"`) {
		t.Fatalf("err=%v, want a refusal saying IDs are required", err)
	}
}

func TestCandidatesAreCapped(t *testing.T) {
	var items []namedID
	for i := 0; i < 12; i++ {
		items = append(items, namedID{id: "env_" + string(rune('a'+i)), name: "n" + string(rune('a'+i))})
	}
	got := candidates(items)
	if !strings.Contains(got, "and 2 more") || strings.Count(got, "env_") != maxCandidates {
		t.Fatalf("candidates=%q", got)
	}
}
