package cli_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/cli"
)

// After the server ends the developer credential (and the human session it rests
// on), `hikyo run` must give the developer renewal hint whether the directory is
// pinned by ID or by name. A name pin resolves through the human session first,
// and that refusal used to surface the generic login hint instead (#1938).
func TestRunAfterTheDeveloperCredentialEndedGivesTheRenewalHintForBothPinForms(t *testing.T) {
	for _, tc := range []struct {
		name, pin string
		scope     string
	}{
		{"ids", `{"org":"` + developerOrg + `","project":"` + developerProject + `","env":"` + developerEnv + `"}`,
			" --org " + developerOrg + " --project " + developerProject + " --env " + developerEnv},
		{"names", `{"org":"acme","project":"shop","env":"development"}`, " --org acme --project shop --env development"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Every credential is refused: the server ended them all.
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"unauthenticated","message":"session ended"}}`))
			}))
			putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
			if err := os.WriteFile(filepath.Join(ios.Workdir, cli.PinFileName), []byte(tc.pin), 0o600); err != nil {
				t.Fatal(err)
			}
			execs := 0
			ios.Exec = func(string, []string, []string) error { execs++; return nil }
			code := cli.Run(t.Context(), ios, []string{"run", "--instance", "local", "--", "true"})
			out := stderr.String()
			const renewal = "`hikyo dev session revoke --id <id> --instance local`, then `hikyo dev session --instance local"
			if code != cli.ExitAuth || execs != 0 || !strings.Contains(out, "this developer credential was rejected") ||
				!strings.Contains(out, renewal+tc.scope+"`") || strings.Contains(out, "hikyo login") {
				t.Fatalf("code=%d execs=%d, want the developer renewal hint with scope%q and no login hint:\n%s", code, execs, tc.scope, out)
			}
		})
	}
}
