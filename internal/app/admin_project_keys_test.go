package app

import (
	"io"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/service"
)

// Every refusal here happens before a datastore is opened: the config is nil.
func TestAdminProjectKeysRefusesUnknownArguments(t *testing.T) {
	for name, args := range map[string][]string{
		"no verb": {}, "unknown verb": {"delete"}, "stray argument": {"clean", "--confirm", "extra"}, "status takes no confirm": {"status", "--confirm"},
	} {
		t.Run(name, func(t *testing.T) {
			err := runAdminProjectKeys(t.Context(), nil, nil, args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), "project-keys") && !strings.Contains(err.Error(), "not defined") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

// Only clean --confirm deletes. Without it, clean says what it would do.
func TestAdminProjectKeysDeletesOnlyWhenConfirmed(t *testing.T) {
	for engine, postgres := range map[string]bool{"sqlite": false, "postgres": true} {
		t.Run(engine, func(t *testing.T) {
			cfg := engineDevConfig(t, postgres)
			auth, closeDB, err := adminAuth(t.Context(), cfg, testLogger())
			if err != nil {
				t.Fatal(err)
			}
			defer closeDB()
			if _, err := auth.Keyring.ForProject(t.Context(), "org_gone", "prj_gone"); err != nil {
				t.Fatal(err)
			}
			for _, step := range []struct {
				args, out, err string
				left           int64
			}{
				{"status", "unused keys: 1", "", 1},
				{"clean", "unused keys: 1", "nothing was deleted: clean would delete the 1 unused keys, and a deleted key only comes back from a backup", 1},
				{"clean --confirm", "deleted 1 unused project keys", "", 0},
				{"clean", "unused keys: 0", "", 0},
			} {
				var out strings.Builder
				err := RunAdmin(t.Context(), cfg, testLogger(), append([]string{"project-keys"}, strings.Fields(step.args)...), &out, nil, nil)
				if (err == nil) != (step.err == "") || err != nil && !strings.Contains(err.Error(), step.err) || !strings.Contains(out.String(), step.out) {
					t.Fatalf("%s: output %q, error %v", step.args, out.String(), err)
				}
				counts, err := (&service.ProjectKeys{DB: auth.DB}).Counts(t.Context())
				if err != nil || counts.Unused != step.left {
					t.Fatalf("after %s: %+v, %v; want %d unused", step.args, counts, err, step.left)
				}
			}
		})
	}
}
