package cli_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// Printed next-step commands must work when pasted: they carry the targeting
// flags the failing invocation passed.
func TestValuesSetPublishHintCarriesTargetingFlags(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = jsonwire.Encode(w, apigen.PendingChange{Name: "DEBUG", Operation: "delete", VersionId: "ver_1"})
	}))
	args := []string{"values", "set", "DEBUG", "--clear", "--instance", "local", "--org", "org_70", "--project", "prj_70", "--env", "env_70"}
	if code := cli.Run(t.Context(), ios, args); code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	want := "hikyo values publish --versions ver_1 --instance local --org org_70 --project prj_70 --env env_70"
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("publish hint lacks %q: %s", want, stderr)
	}
}

func TestRevisionListPaginationHintCarriesTargetingFlags(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		before := int64(41)
		_ = jsonwire.Encode(w, apigen.RevisionList{Items: []apigen.Revision{}, NextBefore: &before})
	}))
	args := []string{"revision", "list", "--instance", "local", "--org", "org_70", "--project", "prj_70", "--env", "env_70"}
	if code := cli.Run(t.Context(), ios, args); code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	want := "hikyo revision list --before 41 --instance local --org org_70 --project prj_70 --env env_70"
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("pagination hint lacks %q: %s", want, stderr)
	}
}

func TestDeveloperSessionRefusalNamesTheRevokeCommand(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, http.NotFoundHandler())
	putDeveloperCredential(t, ios, developerID, time.Now().Add(time.Hour))
	ios.TerminalSession, _ = terminalSession(t, "y\n")
	args := []string{"dev", "session", "--instance", "local", "--org", developerOrg, "--project", developerProject, "--env", developerEnv}
	code := cli.Run(t.Context(), ios, args)
	if code != cli.ExitRefused || !strings.Contains(stderr.String(), "hikyo dev session revoke --id "+developerID) {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}
