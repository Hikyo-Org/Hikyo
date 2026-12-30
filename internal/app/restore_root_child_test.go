package app

import (
	"encoding/json/v2"
	"io"
	"os"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
)

// TestRestoreRootChild runs one operator command in a binary linked to a signed
// release claim and root; internal/upgradegate drives it.
func TestRestoreRootChild(t *testing.T) {
	path := os.Getenv("HIKYO_RESTORE_ROOT_CHILD")
	if path == "" {
		t.Skip("parent-only fixture")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var child struct {
		Config config.Config
		Args   []string
	}
	if err := json.Unmarshal(raw, &child); err != nil {
		t.Fatal(err)
	}
	run := RunRestore
	if child.Args[0] == "export" {
		run = RunBackup
	}
	if err := run(t.Context(), &child.Config, quietLogger(), child.Args, io.Discard, nil, nil); err != nil {
		t.Fatal(err)
	}
}
