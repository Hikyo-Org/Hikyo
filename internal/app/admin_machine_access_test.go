package app

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
)

// Every refusal happens before configuration or a datastore is touched, so a nil
// config proves nothing was opened.
func TestAdminMachineAccessRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no principal":         {[]string{"machine-access"}, "--principal ID"},
		"stray arg":            {[]string{"machine-access", "--principal", "usr_a", "extra"}, "unexpected argument"},
		"halt without confirm": {[]string{"machine-access", "--principal", "usr_a", "--halt-rotations"}, "needs both"},
		"confirm without halt": {[]string{"machine-access", "--principal", "usr_a", "--confirm"}, "needs both"},
	} {
		t.Run(name, func(t *testing.T) {
			err := runAdminMachineAccess(t.Context(), nil, nil, tc.args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPrintMachineAccess(t *testing.T) {
	env := domain.Scope{Org: "org_a", Project: "prj_a", Env: "env_a"}
	access := service.MachineAccess{
		ServiceAccounts: []service.HostServiceAccount{{ID: "sa_a", Name: "ci", Scope: domain.Scope{Org: "org_a", Project: "prj_a"},
			Credentials: []service.HostCredential{{ID: "mcr_a", Kind: "hikyo-token"}}}},
		DeveloperCredentials: []service.HostDeveloperCredential{{ID: "devc_a", Scope: env, ExpiresAt: time.Date(2099, 1, 2, 3, 4, 5, 0, time.UTC)}},
		Rotations: []service.HostRotation{
			{ID: "rot_halted", State: "halted", Scope: env, CredentialExpiresAt: "2099-01-01T00:00:00Z"},
			{ID: "rot_held", State: "active", Scope: env, RestoreHeld: true, CredentialExpiresAt: "2099-01-02T00:00:00Z", CredentialExtendUnsettled: true},
			{ID: "rot_heldpaused", State: "paused", Scope: env, RestoreHeld: true},
			{ID: "rot_new", State: "active", Scope: env},
		},
		Halted: 1, Held: 2, Partial: true,
	}
	for _, halt := range []bool{false, true} {
		var out strings.Builder
		printMachineAccess(&out, "usr_a", halt, access)
		want := `machine access of usr_a
service accounts it created: 1
  sa_a "ci" org_a/prj_a
    live credential mcr_a hikyo-token expires never
live developer delegations: 1
  devc_a org_a/prj_a/env_a expires 2099-01-02T03:04:05Z
scheduled rotations under its authority: 4
  rot_halted org_a/prj_a/env_a halted delivered credential expires 2099-01-01T00:00:00Z
  rot_held org_a/prj_a/env_a active delivered credential expires 2099-01-02T00:00:00Z or later (held by a restore: NOT halted, and it can run once the hold is released)
  rot_heldpaused org_a/prj_a/env_a paused (held by a restore: NOT halted)
  rot_new org_a/prj_a/env_a active
PARTIAL: there is more than this lists. A halt covers every rotation, listed or not.
`
		if halt {
			want += `halted 1 rotations; 2 are held by a restore and were NOT halted. Nothing else changed: revoke credentials and sessions separately.
A halted rotation no longer extends the credential it delivered: replace that credential before it expires.
1 listed rotations are not halted: they were created or resumed meanwhile. Run it again.
`
		} else {
			want += "Nothing changed. Add --halt-rotations --confirm to stop the rotations.\n"
		}
		if out.String() != want {
			t.Errorf("halt %v:\n%s\nwant:\n%s", halt, out.String(), want)
		}
	}
}
