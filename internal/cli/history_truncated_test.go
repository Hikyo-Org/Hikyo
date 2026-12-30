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
