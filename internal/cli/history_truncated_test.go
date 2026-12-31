package cli_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
)

func TestAccessRequestListSaysWhenLiveRowsAreCut(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[],"live_total":1200}`))
	}))
	args := []string{"access", "request", "list", "--instance", "local", "--org", "org_acme", "--project", "prj_app", "--env", "env_prod"}
	if code := cli.Run(t.Context(), ios, args); code != cli.ExitOK {
		t.Fatalf("exit=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr.String(), "oldest 1000 of 1200 open requests") {
		t.Errorf("stderr %q", stderr)
	}
}

func TestListsSayWhenFinishedHistoryIsCut(t *testing.T) {
	for _, tc := range []struct {
		verb []string
		note string
	}{
		{[]string{"lease", "list"}, "older finished leases are not listed"},
		{[]string{"approval", "request", "list"}, "older finished requests are not listed"},
		{[]string{"access", "request", "list"}, "older finished requests are not listed"},
		{[]string{"dev", "session", "list"}, "older expired and revoked credentials are not listed"},
	} {
		t.Run(strings.Join(tc.verb, "_"), func(t *testing.T) {
			for _, truncated := range []string{"true", "false"} {
				ios, stdout, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"items":[],"count":0,"history_truncated":` + truncated + `}`))
				}))
				args := append([]string{}, tc.verb...)
				args = append(args, "--instance", "local", "-o", "json")
				if tc.verb[0] != "dev" {
					args = append(args, "--org", "org_acme", "--project", "prj_app", "--env", "env_prod")
				}
				if code := cli.Run(t.Context(), ios, args); code != cli.ExitOK {
					t.Fatalf("exit=%d stderr=%s", code, stderr)
				}
				if got := strings.Contains(stderr.String(), tc.note); got != (truncated == "true") {
					t.Errorf("history_truncated=%s: stderr %q", truncated, stderr)
				}
				// `dev session list -o json` prints a bare array, so only the note can say it.
				if tc.verb[0] != "dev" && !strings.Contains(stdout.String(), `"history_truncated": `+truncated) {
					t.Errorf("history_truncated=%s is missing from the JSON: %s", truncated, stdout)
				}
			}
		})
	}
}

func TestCertificateListsFollowEveryPage(t *testing.T) {
	cert := func(serial, created string) string {
		return `{"id":"` + strings.ToLower(serial) + `","serial":"` + serial + `","created_at":"` + created + `"}`
	}
	for _, tc := range []struct {
		verb  []string
		field string
	}{
		{[]string{"cert", "list"}, "certificates"},
		{[]string{"ssh-cert", "list"}, "items"},
	} {
		t.Run(tc.verb[0], func(t *testing.T) {
			ios, stdout, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if got := r.URL.Query().Get("limit"); got != "100" {
					t.Errorf("limit = %q on %s", got, r.URL.RawQuery)
				}
				if r.URL.Query().Get("after") == "" {
					_, _ = w.Write([]byte(`{"` + tc.field + `":[` + cert("SERIAL-ENDED", "2026-01-01T00:00:00Z") + `],"next_after":"5.x"}`))
					return
				}
				_, _ = w.Write([]byte(`{"` + tc.field + `":[` + cert("SERIAL-SECOND", "2026-02-01T00:00:00Z") + `,` + cert("SERIAL-ENDED", "2026-01-01T00:00:00Z") + `],"history_truncated":true}`))
			}))
			args := append(append([]string{}, tc.verb...), "--instance", "local", "--org", "org_acme", "--project", "prj_app", "--env", "env_prod")
			if code := cli.Run(t.Context(), ios, args); code != cli.ExitOK {
				t.Fatalf("exit=%d stderr=%s", code, stderr)
			}
			second, ended := strings.Index(stdout.String(), "SERIAL-SECOND"), strings.Index(stdout.String(), "SERIAL-ENDED")
			if second < 0 || ended < 0 || second > ended || strings.Count(stdout.String(), "SERIAL-ENDED") != 1 {
				t.Errorf("both pages, newest first: %s", stdout)
			}
			if !strings.Contains(stderr.String(), "older ended certificates are not listed") {
				t.Errorf("stderr %q", stderr)
			}
		})
	}
}
