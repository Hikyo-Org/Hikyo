//go:build unix

package upgradegate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"golang.org/x/sys/unix"
)

// Sequential: captureLog replaces the process-wide slog default.
func TestReadSavedRouteIgnoresFilesItCannotTrustToBeItsOwn(t *testing.T) {
	request, claim, verify := signedFreshGate(t, releaseidentity.SQLite)
	request.StateDirectory = t.TempDir()
	if err := os.Chmod(request.StateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	request.InitialOperatorPublicKey, request.Mode, request.AllowMigrations = trustfixture.New(t).PrimaryPublic, Boot, true
	if _, err := run(t.Context(), request, claim, upgrade.Production, verify); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(filepath.Join(request.StateDirectory, "upgrade-route.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(request.StateDirectory, "upgrade-route.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", info.Mode(), err)
	}
	put := func(path string, raw []byte, mode os.FileMode) error {
		if err := os.WriteFile(path, raw, mode); err != nil {
			return err
		}
		return os.Chmod(path, mode)
	}
	for name, tc := range map[string]struct {
		write func(path string) error
		read  bool
	}{
		"good":       {func(path string) error { return put(path, good, 0o600) }, true},
		"group read": {func(path string) error { return put(path, good, 0o640) }, false},
		"too large": {func(path string) error {
			return put(path, append(bytes.Clone(good), bytes.Repeat([]byte(" "), upgradecompat.MaxSavedRouteBytes)...), 0o600)
		}, false},
		"directory":  {func(path string) error { return os.Mkdir(path, 0o600) }, false},
		"named pipe": {func(path string) error { return unix.Mkfifo(path, 0o600) }, false},
		"symbolic link": {func(path string) error {
			return errors.Join(put(path+".real", good, 0o600), os.Symlink(path+".real", path))
		}, false},
		"hard link": {func(path string) error {
			return errors.Join(put(path+".real", good, 0o600), os.Link(path+".real", path))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			log := captureLog(t)
			path := filepath.Join(t.TempDir(), "upgrade-route.json")
			if err := tc.write(path); err != nil {
				t.Fatal(err)
			}
			if saved := ReadSavedRoute(t.Context(), path); (saved != nil) != tc.read || strings.Contains(log.String(), "cannot use") == tc.read {
				t.Errorf("read=%v log=%s", saved != nil, log)
			}
		})
	}
}
