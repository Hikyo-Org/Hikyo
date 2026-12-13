package app

import (
	"io"
	"strings"
	"testing"
)

// Both refusals happen before configuration or a datastore is touched, so a nil
// config proves nothing was opened.
func TestAdminRevokeSessionsRefusesWithoutConfirmation(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no confirm": {[]string{"revoke-sessions"}, "pass --confirm"},
		"stray arg":  {[]string{"revoke-sessions", "--confirm", "extra"}, "unexpected argument"},
	} {
		t.Run(name, func(t *testing.T) {
			err := runAdminRevokeSessions(t.Context(), nil, nil, tc.args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}
