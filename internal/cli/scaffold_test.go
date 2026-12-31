package cli_test

import (
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/definitions"
)

// TestDefinitionsScaffoldIsOfflineAndAdditive proves the whole ADR property in
// one test: testIO has NO trust store and NO session, so any client
// construction would refuse — a clean exit is the proof the verb never touched a
// server. The stdout bytes are byte-pinned to a fixture, and every key must be
// secret with the unreviewed marker.
func TestDefinitionsScaffoldIsOfflineAndAdditive(t *testing.T) {
	env := "# a comment\nexport DATABASE_URL=postgres://x\nAPI_KEY=\"s3cr3t\"\nLOG_LEVEL=info\n"
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	ios, stdout, stderr := testIO(t, nil)
	if code := cli.Run(t.Context(), ios, []string{"definitions", "scaffold", "--from", path}); code != cli.ExitOK {
		t.Fatalf("exit %d (a session/client was required?): %s", code, stderr.String())
	}
	golden(t, "definitions-scaffold.json", stdout.Bytes())

	out := stdout.String()
	for _, want := range []string{`"classification": "secret"`, `"description": "TODO: classify"`, `"type": "string"`} {
		if !strings.Contains(out, want) {
			t.Errorf("scaffold bundle missing %q:\n%s", want, out)
		}
	}
	// Additive: no base_revision (omitempty pointer absent).
	if strings.Contains(out, "base_revision") {
		t.Errorf("scaffold bundle is not additive — it carries a base_revision:\n%s", out)
	}
	if !strings.Contains(stderr.String(), "3 keys emitted as secret") {
		t.Errorf("missing the classify-before-apply stderr line: %s", stderr.String())
	}
}

func TestDefinitionsScaffoldNamesCredentialShapedValues(t *testing.T) {
	// Built at run time so the repository holds no token-shaped literal.
	token := "ghp_" + strings.Repeat("a1", 18)
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("GH="+token+"\nAPI_HOST=db\nDATABASE_URL=postgres://app:pw@db:5432/app\nREDIS_URL=redis://:a/b#c@cache:6379\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ios, stdout, stderr := testIO(t, nil)
	if code := cli.Run(t.Context(), ios, []string{"definitions", "scaffold", "--from", path}); code != cli.ExitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "consider config after checking the value: API_HOST (name ends _HOST)") {
		t.Errorf("missing the config hint: %s", stderr.String())
	}
	if strings.Contains(stderr.String(), "DATABASE_URL") || strings.Contains(stderr.String(), "REDIS_URL") {
		t.Errorf("a URL holding a password was called a setting: %s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "keep them secret: GH (github-pat)") || strings.Contains(stderr.String()+stdout.String(), token) {
		t.Errorf("stderr must name the key and rule, never the value: %s", stderr.String())
	}
}

func TestDefinitionsScaffoldRefusesMalformedEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("lowercase=bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ios, _, stderr := testIO(t, nil)
	if code := cli.Run(t.Context(), ios, []string{"definitions", "scaffold", "--from", path}); code != cli.ExitRefused {
		t.Fatalf("exit %d, want refused", code)
	}
	if !strings.Contains(stderr.String(), "line 1: key name") {
		t.Errorf("refusal does not name the bad line: %s", stderr.String())
	}
}

func TestDefinitionsScaffoldAllowsEmptySourceValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("EMPTY=\nBLANK=\"  \"\nSET=x # secretnote\nSWALLOW=\"a\nNEXT=secretnote\n\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ios, stdout, stderr := testIO(t, nil)
	if code := cli.Run(t.Context(), ios, []string{"definitions", "scaffold", "--from", path}); code != cli.ExitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var bundle definitions.Bundle
	if err := json.Unmarshal(stdout.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}
	allow := map[string]bool{}
	for _, k := range bundle.Keys {
		allow[k.Name] = k.Declaration.Rule.AllowEmpty
	}
	if want := map[string]bool{"EMPTY": true, "BLANK": true, "SET": false, "SWALLOW": false}; !maps.Equal(allow, want) {
		t.Errorf("allow_empty = %v, want %v", allow, want)
	}
	if !strings.Contains(stderr.String(), "warning: SET:") || strings.Contains(stderr.String(), "secretnote") {
		t.Errorf("inline # warning must name the key only: %s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "note: SWALLOW: the value spans 3 lines and holds lines that look like assignments") {
		t.Errorf("missing the multi-line note: %s", stderr.String())
	}
}
