package cli_test

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
)

func TestValuesDiscardPostsTheNamedVersions(t *testing.T) {
	server := newNameServer(t)
	code, stderr := runNamed(t, server, "values", "discard", "--versions", "pcv_1,pcv_2",
		"--org", "acme", "--project", "shop", "--env", "development")
	if code != cli.ExitOK {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	server.saw(t, "POST "+nameBase+"/environments/"+nameDevID+"/pending/discard")
	server.saw(t, `"version_ids":["pcv_1","pcv_2"]`)
	if code, _ := runNamed(t, server, "values", "discard", "--org", "acme", "--project", "shop", "--env", "development"); code != cli.ExitUsage {
		t.Fatalf("discard without --versions = %d, want usage", code)
	}
}
