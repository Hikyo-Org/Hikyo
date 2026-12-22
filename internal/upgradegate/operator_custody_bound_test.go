//go:build linux || darwin

package upgradegate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

func TestOpenOperatorFileRefusesOversizedCustody(t *testing.T) {
	t.Parallel()
	prior := trustfixture.New(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := openOperatorFile(t.Context(), dir, prior.PrimaryPublic, true)
	if err != nil {
		t.Fatal(err)
	}
	file.close()
	path := filepath.Join(dir, operatorCustodyName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Past the bound the refusal must name the bound, not decode a truncation.
	raw = append(raw, bytes.Repeat([]byte(" "), 4<<20+1-len(raw))...)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	file, err = openOperatorFile(t.Context(), dir, prior.PrimaryPublic, false)
	if err == nil {
		file.close()
		t.Fatal("oversized custody accepted")
	}
	if !strings.Contains(err.Error(), "operator custody exceeds bound") {
		t.Fatalf("wrong refusal: %v", err)
	}
}

// Restoring onto a host without the installation's state directory used to end in
// a bare "no such file or directory" (#1791).
func TestMissingInstallationStateNamesTheDirectory(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	public := trustfixture.New(t).PrimaryPublic
	for name, test := range map[string]struct{ directory, want string }{
		"directory absent": {filepath.Join(directory, "absent"), "HIKYO_UPGRADE_STATE_DIR"},
		"custody absent":   {directory, "put back the copy that was kept with the backup"},
	} {
		err := WithInstalledOperator(t.Context(), test.directory, public, func(OperatorCustody) error { return errors.New("admitted without custody") })
		if err == nil || !strings.Contains(err.Error(), test.want) || !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
