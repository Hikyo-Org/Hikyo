package lint

import (
	"path/filepath"
	"strings"
	"testing"
)

// Each file under banned holds one SQL form that changes synchronous_commit.
func TestSyncCommitForms(t *testing.T) {
	exts := []string{".go", ".sql"}
	root := filepath.Join("testdata", "synccommit", "banned")
	paths, err := osSource{}.WalkFiles(filepath.Join(root, "internal", "store"), exts)
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, path := range paths {
		body, err := osSource{}.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := syncCommitFinding(root, path, body); !ok {
			t.Errorf("%s: not reported", path)
		}
	}
	for _, finding := range checkNoSyncCommitDowngrade(osSource{}, filepath.Join("testdata", "synccommit", "allowed"), exts) {
		t.Errorf("allowed form reported: %s", finding)
	}
}

func TestChangesSyncCommit(t *testing.T) {
	const update = "UPDATE pg_settings SET setting = 'off' WHERE "
	goSource := func(literal string) string { return "package store\n\nconst q = " + literal + "\n" }
	for _, test := range []struct {
		name, path, source string
		want               bool
	}{
		{"set", "a.sql", "SET synchronous_commit = off", true},
		{"set local to", "a.sql", "set LOCAL \"Synchronous_Commit\" TO off", true},
		{"set from current", "a.sql", "ALTER ROLE r SET synchronous_commit FROM CURRENT", true},
		{"nested comment", "a.sql", "SET /* a /* b */ c */ synchronous_commit = off", true},
		{"set custom name", "a.sql", "SET synchronous_commit.custom = off", false},
		{"reset", "a.sql", "RESET synchronous_commit", false},
		{"commented out", "a.sql", "-- SET synchronous_commit = off\n/* SET synchronous_commit = off */", false},
		{"inside a string", "a.sql", "SELECT 'SET synchronous_commit = off'", false},

		{"CR ends a line comment", "a.sql", "-- note\rSET synchronous_commit = off;", true},
		{"LF ends a line comment", "a.sql", "-- note\nSET synchronous_commit = off;", true},
		{"DO dollar body", "a.sql", "DO $$ BEGIN SET LOCAL synchronous_commit = off; END $$;", true},
		{"DO quoted body after language", "a.sql", "DO LANGUAGE plpgsql 'BEGIN PERFORM set_config(''synchronous_commit'', ''off'', true); END';", true},
		{"nested DO", "a.sql", "DO $a$ BEGIN DO $b$ BEGIN SET synchronous_commit = off; END $b$; END $a$;", true},
		{"DO at the depth cap", "a.sql", "DO $a$ DO $b$ DO $c$ DO $d$ SET synchronous_commit = off; $d$ $c$ $b$ $a$", true},
		{"DO past the depth cap", "a.sql", "DO $a$ DO $b$ DO $c$ DO $d$ DO $e$ SET synchronous_commit = off; $e$ $d$ $c$ $b$ $a$", true},
		{"harmless DO body", "a.sql", "DO $$ BEGIN RAISE NOTICE 'SET synchronous_commit = off'; END $$;", false},
		{"other function's setting_name", "a.sql", "SELECT audit_note(setting_name => 'synchronous_commit')", false},
		{"nested call's setting_name", "a.sql", "SELECT set_config('lock_timeout', f(setting_name => 'synchronous_commit'), true)", false},
		{"setting_name after the call", "a.sql", "SELECT set_config('lock_timeout', '1', true), f(setting_name => 'synchronous_commit')", false},

		{"set_config", "a.sql", "SELECT set_config('synchronous_commit', 'off', true)", true},
		{"escape string", "a.sql", "SELECT set_config(E'synchronous_commit', 'off', true)", true},
		{"dollar", "a.sql", "SELECT set_config($$synchronous_commit$$, 'off', true)", true},
		{"tagged dollar", "a.sql", "SELECT set_config($tag$synchronous_commit$tag$, 'off', true)", true},
		{"non-ASCII dollar tag", "a.sql", "SELECT set_config($é$synchronous_commit$é$, 'off', true)", true},
		{"digit-leading tag is no quote", "a.sql", "SELECT set_config($1a$synchronous_commit$1a$, 'off', true)", false},
		{"named argument", "a.sql", "SELECT set_config(new_value => 'off', setting_name := 'synchronous_commit')", true},
		{"dotted name", "a.sql", "SELECT set_config('synchronous_commit.custom', 'off', true)", false},
		{"longer name", "a.sql", "SELECT set_config('synchronous_commit_foo', 'off', true)", false},
		{"other argument", "a.sql", "SELECT set_config(setting, 'synchronous_commit', true)", false},

		{"update", "a.sql", update + "name = 'synchronous_commit';", true},
		{"update dollar", "a.sql", update + "name = $$synchronous_commit$$;", true},
		{"update tagged dollar", "a.sql", update + "name = $tag$synchronous_commit$tag$;", true},
		{"update non-ASCII tag", "a.sql", update + "name = $é$synchronous_commit$é$;", true},
		{"update in list", "a.sql", update + "name IN ('lock_timeout', 'synchronous_commit');", true},
		{"quoted relation", "a.sql", `UPDATE ONLY "pg_catalog" . "pg_settings" SET "setting" = 'off' WHERE name = 'synchronous_commit'`, true},
		{"quoted alias", "a.go", goSource(`"UPDATE pg_settings AS \"current settings\" SET setting='off' WHERE name='synchronous_commit';"`), true},
		{"qualified value", "a.sql", update + "name = $$other.synchronous_commit$$;", false},
		{"dotted value", "a.sql", update + "name = 'synchronous_commit.custom';", false},
		{"read", "a.sql", "SELECT setting FROM pg_settings WHERE name = 'synchronous_commit'", false},
		{"next statement", "a.sql", update + "name = 'lock_timeout'; SELECT 1 WHERE 'synchronous_commit' <> ''", false},

		{"go escapes", "a.go", goSource(`"SET\n\tLOCAL\n\t\"synchronous_commit\"\n\t= off"`), true},
		{"go hex escape", "a.go", goSource(`"SELECT set_config(\x27synchronous\x5fcommit', 'off', true)"`), true},
		{"go raw literal", "a.go", goSource("`SET synchronous_commit = off`"), true},
		{"go CR ends a line comment", "a.go", goSource(`"-- note\rSET synchronous_commit = off;"`), true},
		{"go string then comment", "a.go", goSource(`"UPDATE pg_settings"`) + "\n// synchronous_commit is boot-verified.\n", false},
		{"go comment", "a.go", "package store\n\n// SET synchronous_commit = off\n", false},
	} {
		finding, got := syncCommitFinding(".", test.path, []byte(test.source))
		if got != test.want {
			t.Errorf("%s: reported = %v, want %v", test.name, got, test.want)
		}
		// Only the body that is not read gets the analysis-limit diagnostic.
		if tooDeep := strings.Contains(finding, "analysis depth"); tooDeep != (test.name == "DO past the depth cap") {
			t.Errorf("%s: finding = %q", test.name, finding)
		}
	}
}
