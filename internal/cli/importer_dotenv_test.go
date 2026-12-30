package cli_test

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// A strict import server: it declares LOG_LEVEL and DATABASE_URL and rejects any
// other key by name, exactly as the closed schema requires.
func strictImportHandler(t *testing.T) http.Handler {
	t.Helper()
	declared := map[string]bool{"LOG_LEVEL": true, "DATABASE_URL": true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/values/import") {
			http.NotFound(w, r)
			return
		}
		var req apigen.ImportValuesRequest
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			t.Errorf("decode import body: %v", err)
		}
		var imported []string
		for _, e := range req.Entries {
			if !declared[string(e.Key)] {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"error":{"code":"undeclared_key","message":"key ` + string(e.Key) + ` is not declared in this project"}}`))
				return
			}
			imported = append(imported, string(e.Key))
		}
		_ = jsonwire.Encode(w, apigen.ImportValuesResult{Imported: imported})
	})
}

func TestValuesImportFromDotenvStagesDeclaredKeys(t *testing.T) {
	ios, stdout, stderr := definitionsTestIO(t, strictImportHandler(t))
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("LOG_LEVEL=info\nDATABASE_URL=\"postgres://x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code := cli.Run(t.Context(), ios, []string{
		"values", "import", "--from-dotenv", path,
		"--instance", "local", "--org", "org_70", "--project", "prj_70", "--env", "env_70",
	})
	if code != cli.ExitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "LOG_LEVEL") {
		t.Errorf("import table missing the imported key:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "still plaintext on disk") {
		t.Errorf("missing the plaintext-on-disk warning: %s", stderr.String())
	}
}

func TestValuesImportFromDotenvRejectsUndeclaredByName(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, strictImportHandler(t))
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("LOG_LEVEL=info\nTYPOO_KEY=oops\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code := cli.Run(t.Context(), ios, []string{
		"values", "import", "--from-dotenv", path,
		"--instance", "local", "--org", "org_70", "--project", "prj_70", "--env", "env_70",
	})
	if code == cli.ExitOK {
		t.Fatal("an undeclared key was accepted — the closed schema was conceded")
	}
	if !strings.Contains(stderr.String(), "TYPOO_KEY") {
		t.Errorf("the rejection does not name the undeclared key: %s", stderr.String())
	}
}

func TestValuesImportDotenvAndFileAreMutuallyExclusive(t *testing.T) {
	ios, _, _ := testIO(t, nil)
	code := cli.Run(t.Context(), ios, []string{
		"values", "import", "--from-dotenv", "a.env", "--file", "v.json", "--instance", "unknown-ref",
	})
	if code != cli.ExitUsage {
		t.Fatalf("exit %d, want usage", code)
	}
}

func TestValuesImportFromDotenvUndeclaredPrintsTheWayToDeclare(t *testing.T) {
	ios, _, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"bad_request","message":"the request does not satisfy the API contract","detail":"1 key(s) are not declared in this project: TYPOO_KEY; apply the definitions bundle first"}}`))
	}))
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("TYPOO_KEY=topsecret # secretnote\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code := cli.Run(t.Context(), ios, []string{
		"values", "import", "--from-dotenv", path,
		"--instance", "local", "--org", "org_70", "--project", "prj_70", "--env", "env_70",
	})
	out := stderr.String()
	if code != cli.ExitRefused {
		t.Fatalf("exit %d: %s", code, out)
	}
	const target = " --instance local --org org_70 --project prj_70"
	for _, want := range []string{
		"warning: TYPOO_KEY:",
		"declared in this project: TYPOO_KEY",
		"hikyo definitions scaffold --from ",
		" --output-file hikyo-import.json\n",
		"hikyo definitions plan --file hikyo-import.json" + target + "\n",
		"hikyo definitions apply --plan <plan-id> --file hikyo-import.json" + target,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stderr missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "topsecret") || strings.Contains(out, "secretnote") {
		t.Errorf("stderr echoes a value:\n%s", out)
	}
}

// A secret the server returns must never be compared, even when it carries a
// value: "same or different" is a guess oracle.
func TestValuesImportFromDotenvNamesConflictsAndNeverComparesSecrets(t *testing.T) {
	var overwrite []string
	ios, stdout, stderr := definitionsTestIO(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"count":3,"items":[` +
				`{"key_id":"key_1","name":"DB_HOST","classification":"config","set":true,"revealed":true,"value":"old.internal"},` +
				`{"key_id":"key_2","name":"SAME","classification":"config","set":true,"revealed":true,"value":"x"},` +
				`{"key_id":"key_3","name":"TOKEN","classification":"secret","set":true,"revealed":true,"value":"guess"}]}`))
			return
		}
		var req apigen.ImportValuesRequest
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			t.Errorf("decode import body: %v", err)
		}
		if req.Overwrite != nil {
			overwrite = *req.Overwrite
		}
		_ = jsonwire.Encode(w, apigen.ImportValuesResult{Skipped: []string{"DB_HOST", "SAME", "TOKEN"}})
	}))
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("DB_HOST=new.internal\nSAME=\" x \"\nTOKEN=guess\nPORT=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code := cli.Run(t.Context(), ios, []string{
		"values", "import", "--from-dotenv", path, "--overwrite", "PORT",
		"--instance", "local", "--org", "org_70", "--project", "prj_70", "--env", "env_70",
	})
	if code != cli.ExitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if len(overwrite) != 1 || overwrite[0] != "PORT" {
		t.Errorf("overwrite sent = %v, want [PORT]", overwrite)
	}
	for _, want := range []string{
		"1 conflict: DB_HOST differs and kept the current value (use --overwrite DB_HOST)",
		"unchanged (same value when compared): SAME",
		"already set and not compared (secret or unreadable): TOKEN",
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr.String())
		}
	}
	for _, leak := range []string{"old.internal", "new.internal", "guess"} {
		if strings.Contains(stderr.String()+stdout.String(), leak) {
			t.Errorf("output echoes a value %q", leak)
		}
	}
}

// The printed next step writes the bundle itself: a shell redirect saves UTF-16
// in Windows PowerShell 5.1 (#2301).
func TestScaffoldWritesTheBundleItself(t *testing.T) {
	dir := t.TempDir()
	// A checkout made under umask 002 is group-writable.
	if err := os.Chmod(dir, 0o775); err != nil {
		t.Fatal(err)
	}
	env, out := filepath.Join(dir, ".env"), filepath.Join(dir, "bundle.json")
	if err := os.WriteFile(env, []byte("NAME=value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	ios := cli.IO{Stdout: &stdout, Stderr: &stderr, Env: cli.Env{Getenv: func(string) string { return "" }}}
	if code := cli.Run(t.Context(), ios, []string{"definitions", "scaffold", "--from", env, "--output-file", out}); code != cli.ExitOK || stdout.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%s", code, stdout.String(), stderr.String())
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definitions.Parse(raw); err != nil || !strings.Contains(string(raw), "NAME") {
		t.Fatalf("bundle %q: %v", raw, err)
	}
	if code := cli.Run(t.Context(), ios, []string{"definitions", "scaffold", "--from", env, "--output-file", out}); code != cli.ExitRefused {
		t.Fatalf("an existing file was not refused: exit=%d", code)
	}
}
