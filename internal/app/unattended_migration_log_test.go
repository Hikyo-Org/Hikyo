//go:build unix

package app

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
)

// The container log must say where the cause is without carrying what a failed
// migration printed: a DSN, a token or a row value.
func TestUnattendedMigrationFailureNamesItsPrivateOutput(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	cfg.Store.Path = filepath.Join(t.TempDir(), "hikyo.db")
	root := bytes.Repeat([]byte{1}, 32)
	cfg.RootKeyFile = filepath.Join(t.TempDir(), "root.key")
	if err := os.WriteFile(cfg.RootKeyFile, []byte(crypto.EncodeRootKey(root)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const cause = "postgres://hikyo:s3cret@db/hikyo token=hky_abc duplicate value row@example.com"
	candidate := filepath.Join(t.TempDir(), "candidate")
	script := "#!/bin/sh\nhead -c 200000 /dev/zero >&2\necho '" + cause + "' >&2\nexit 1\n"
	if err := os.WriteFile(candidate, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	host := &unattendedProcessHost{cfg: cfg, root: root, directory: t.TempDir()}
	_, err := host.Migrate(t.Context(), candidate, hostupgrade.RuntimeEvidence{})
	path := filepath.Join(host.directory, "migration-error.log")
	if err == nil || !strings.Contains(err.Error(), "its error output is in "+path) {
		t.Fatalf("failure does not name the output: %v", err)
	}
	for _, secret := range []string{"s3cret", "hky_abc", "row@example.com"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("failure carries the output: %v", err)
		}
	}
	want := strings.Repeat("\x00", 200000) + cause + "\n"
	info, statErr := os.Stat(path)
	raw, readErr := os.ReadFile(path)
	if statErr != nil || readErr != nil || info.Mode().Perm() != 0o600 || string(raw) != want[len(want)-64<<10:] {
		t.Fatalf("saved output: %v %v %d bytes", statErr, readErr, len(raw))
	}
	if err := os.WriteFile(candidate, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Migrate(t.Context(), candidate, hostupgrade.RuntimeEvidence{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an earlier run's output survived: %v", err)
	}
}
